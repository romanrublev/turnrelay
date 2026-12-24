"""Run a private two-container mKCP lab. All output on stdout is JSONL."""

import argparse
import ipaddress
import json
import os
from pathlib import Path
import platform
import signal
import shutil
import subprocess
import sys
import tempfile
import time
import uuid

HERE = Path(__file__).resolve().parent
IMAGE = "debian:bookworm-slim"


def local_engine():
    # An explicit context wins over DOCKER_HOST. Resolve once and pin every
    # action, including cleanup, even if the user's current context changes.
    context = os.getenv("DOCKER_CONTEXT")
    endpoint = os.getenv("DOCKER_HOST")
    if context or not endpoint:
        cmd = ["docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"]
        if context:
            cmd += ["--", context]
        endpoint = subprocess.check_output(cmd, text=True, timeout=15).strip()
    if not endpoint.startswith("unix:///"):
        raise ValueError("use a local Docker Engine with a Unix socket")
    env = os.environ.copy()
    for key in ("DOCKER_CONTEXT", "DOCKER_HOST"):
        env.pop(key, None)

    def invoke(*args, timeout=30):
        return subprocess.check_output(["docker", "--host", endpoint, *args], env=env,
                                       text=True, timeout=timeout).strip()
    return invoke


def build(path, docker, dynamic=False):
    machine = docker("info", "--format", "{{.Architecture}}")
    arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[machine]
    images = docker("image", "ls", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")
    matches = [line.split()[1] for line in images.splitlines() if line.startswith(IMAGE + " ")]
    if len(matches) != 1 or not matches[0].startswith("sha256:"):
        raise ValueError(f"expected a unique local {IMAGE} image")
    image = matches[0]
    env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0", GOWORK="off")
    source = HERE
    if dynamic:
        source = path.parent / "dynamic"
        source.mkdir()
        for item in [*HERE.glob("*.go"), HERE / "go.mod", HERE / "go.sum",
                     HERE / "testdata/providers/provider_nodes_test.go"]:
            shutil.copyfile(item, source / item.name)
        subprocess.run(["go", "mod", "edit", f"-replace=github.com/romanrublev/turnrelay={HERE.parents[1]}"],
                       cwd=source, check=True, env=env)
    subprocess.run(["go", "test", "-mod=readonly", "-c", "-o", str(path), "."],
                   cwd=source, check=True, env=env)
    path.chmod(0o755)
    print(f"linux/{arch} {image} host={platform.system()}", file=sys.stderr)
    return image


def wait_for(file, container, seconds, docker):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if file.exists():
            return
        if docker("inspect", "-f", "{{.State.Running}}", container) != "true":
            break
        time.sleep(0.1)
    raise RuntimeError(f"node did not create {file.name}")


def run(args, folder):
    binary = folder / "nodes.test"
    docker = local_engine()
    dynamic = args.fault == "rotation"
    image = build(binary, docker, dynamic)
    shared = folder / "state"
    shared.mkdir()
    containers = {}
    network = "turnrelay-" + uuid.uuid4().hex
    failed = True
    try:
        docker("network", "create", "--internal", network)
        subnet = ipaddress.ip_network(docker("network", "inspect", network, "--format",
                                            "{{(index .IPAM.Config 0).Subnet}}"))
        if subnet.version != 4 or not subnet.is_private or subnet.is_loopback:
            raise ValueError(f"expected a private IPv4 bridge, got {subnet}")
        addresses = {role: str(subnet[i]) for i, role in enumerate(("server", "client"), 2)}
        print(f"isolated nodes {addresses}", file=sys.stderr)
        seconds = 90 * args.trials + 60

        def start(role):
            opts = {"ROLE": role, "TRIALS": args.trials, "MODE": args.mode, "FAULT": args.fault,
                    "DELAY_MS": args.delay_ms, "DROP_EVERY": args.drop_every,
                    "EXIT": addresses["server"], "TURN": addresses["server"]}
            env = [part for key, value in opts.items() for part in ("-e", f"NODE_{key}={value}")]
            command = ["-test.run=^TestNodes$"]
            entrypoint = "/nodes.test"
            if dynamic:
                command = ["-test.run=^TestDynamicNodes$"]
            elif role == "server":
                # Separate processes keep the exit alive when TURN restarts.
                entrypoint = "/bin/sh"
                command = ["-c", """
                    NODE_ROLE=exit /nodes.test '-test.run=^TestNodes$' "$@" &
                    exit_pid=$!
                    NODE_ROLE=relay /nodes.test '-test.run=^TestNodeRelay$' "$@" || {
                        touch /lab/stop
                        wait "$exit_pid"
                        exit 1
                    }
                    wait "$exit_pid"
                """, "server"]
            containers[role] = f"{network}-{role}"
            docker(
                "create", "--name", containers[role], "--pull=never", "--network", network, "--ip", addresses[role],
                "--user", f"{os.getuid()}:{os.getgid()}", "--read-only", "--cap-drop", "ALL",
                "--security-opt", "no-new-privileges", "--pids-limit", "128",
                "-v", f"{binary}:/nodes.test:ro", "-v", f"{shared}:/lab", *env,
                "--entrypoint", entrypoint, image, *command, "-test.v",
                f"-test.timeout={seconds}s")
            docker("start", containers[role])

        start("server")
        wait_for(shared / "pin", containers["server"], 15, docker)
        wait_for(shared / "ready", containers["server"], 15, docker)
        start("client")
        status = docker("wait", containers["client"], timeout=seconds + 15)
        (shared / "stop").touch()
        other = docker("wait", containers["server"], timeout=15)
        for n in range(1, args.trials + 1):
            row = {role: json.loads((shared / f"{role}-{n}.json").read_text())
                   for role in ("client", "relay")}
            if any(part["trial"] != n for part in row.values()):
                raise ValueError("mismatched trial numbers")
            print(json.dumps(row, separators=(",", ":"), allow_nan=False), flush=True)
        if [status, other] != ["0", "0"]:
            raise RuntimeError(f"node exit codes (client, server): {status}, {other}")
        failed = False
    finally:
        # Keep cleanup bounded and independent for both containers and bridge.
        errors = []
        def cleanup(*cmd):
            try:
                return docker(*cmd, timeout=15)
            except (subprocess.SubprocessError, OSError, KeyboardInterrupt) as exc:
                errors.append(str(exc))
                return ""

        try:
            (shared / "stop").touch(exist_ok=True)
        except OSError as exc:
            errors.append(str(exc))
        logs = {}
        for role, container in reversed(list(containers.items())):
            if failed or args.verbose:
                logs[role] = cleanup("logs", "--tail", "100", container)
            cleanup("rm", "-f", container)
        cleanup("network", "rm", network)
        for role, output in logs.items():
            print(f"--- {role} ---", output, sep="\n", file=sys.stderr)
        if errors:
            print("cleanup diagnostics:", *errors, sep="\n", file=sys.stderr)
            if not failed:
                raise RuntimeError(f"check Docker resources for {network}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--trials", type=int, default=1)
    parser.add_argument("--delay-ms", type=int, default=30)
    parser.add_argument("--drop-every", type=int, default=50)
    parser.add_argument("--mode", choices=["path", "legacy", "single"], default="path")
    parser.add_argument("--fault", choices=["restart", "pause", "none", "keepalive", "rotation"], default="restart")
    parser.add_argument("--verbose", action="store_true")
    args = parser.parse_args()
    if (args.mode == "single" and args.fault != "rotation") or (args.mode == "legacy" and args.fault == "rotation"):
        parser.error("rotation supports path and single, other faults support path and legacy")
    if not 1 <= args.trials <= 100 or not 0 <= args.delay_ms <= 500:
        parser.error("use 1–100 trials and 0–500 ms per direction")
    if args.drop_every != 0 and not 5 <= args.drop_every <= 10000:
        parser.error("use 0 for no loss or a drop interval in 5–10000")
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    with tempfile.TemporaryDirectory(prefix="turnrelay-") as directory:
        run(args, Path(directory).resolve())


if __name__ == "__main__":
    main()
