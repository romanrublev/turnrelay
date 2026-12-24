# Controlled two-host UDP trial

On 2026-12-21 UTC, one authorized trial from a macOS arm64 client
to a separate Linux amd64 host recovered the original mKCP stream in
**4.944 seconds**. The client route used an active VPN tunnel. The
measurement includes that route and the SSH control exchange. This is
one observation on a working network. It cannot estimate reliability,
separate VPN overhead or establish direct ISP performance.

| Observation | Result |
| --- | --- |
| 64-byte echo RTTs before restart, ms | 101.67, 50.34, 100.30, 103.14, 96.43 |
| 64 KiB echo rate before / after, Mbit/s | 5.00 / 3.43 |
| Worker restarts before / after | 0 / 1 |
| Accepted streams before / after | 1 / 1 |
| Checked echo bytes | 131,520 |
| TURN allocations created / deleted / left | 2 / 2 / 0 |

The test used TurnRelay lab revision `51f2003`, Go 1.27.2, Core v1.0.1,
Pion TURN v5.1.4 and Xray-core `900fb489636b`. The client used the race
detector. The remote Go test ran unprivileged under a timeout with a
private temporary directory. We verified removal of the temporary files,
process exit and release of the UDP port. The trial introduced no
additional delay or loss. See the [separate Docker trials](NODES.md)
for controlled impairment. The echo rate divides one payload by the
round trip. It does not measure link capacity.

## Topology

The client connects to one authorized Linux host by direct IPv4 SSH.
SSH carries a generated trial configuration, the public certificate pin,
barrier messages and counts. All application data goes over UDP to the
specified port on that host. Pion TURN relays to an SRTP exit on the same
host's loopback interface. Only the client-to-TURN leg crosses the WAN.

The trial binds the server address seen by SSH and accepts UDP from the
SSH client's IP only. TURN and mux passwords are independent and fresh
each run. Allocation sockets enforce the exact loopback exit IP **and
port** for reads and writes. TCP relay is disabled. Neither the original
Docker credentials nor a production relay are used.

## Rehearse locally

From this directory with Go 1.27 and a C compiler, run

```sh
go test -mod=readonly -race -v -count=3 -run '^TestWAN(Loopback|PeerScope)$' .
```

This uses a subprocess in place of SSH. No public socket is opened.
The remote test is skipped by default.

## Run on a dedicated test host

Use a verified SSH host key, a non-root account, one approved unused UDP
port above 1023, and a public IPv4 endpoint on that host. SSH and UDP
must have the same client egress IP and reach the same server interface.
The public IP must be assigned directly to the server. The controller
checks the bound IP and port before sending UDP. Server NAT is unsupported.
Use a direct SSH alias without jump hosts or a proxy.
Check the planned route separately
before labelling the results WAN. The program cannot infer geography or
exclude hairpin NAT. Do not change firewall rules or stop existing services.

Set `HOST` to the SSH alias, `ENDPOINT` to the public IPv4:port, and
`ARCH` to the Linux host's Go architecture (amd64 or arm64). Use the
same checkout for both ends. This example assumes executable /tmp.
For a non-default key configure the same SSH alias for all three commands
or pass `-i` to SSH and SCP and `-wan-identity` to the test client.
It stages one temporary test binary. Keep raw logs private.

```bash
(
  set -eu
  : "${HOST:?}" "${ENDPOINT:?}" "${ARCH:?}"
  opts=(-4 -oBatchMode=yes -oStrictHostKeyChecking=yes -oForwardAgent=no -oClearAllForwardings=yes)
  tmp=$(mktemp -d)
  remote=
  cleanup() {
    rm -f "$tmp/wan.test"
    rmdir "$tmp"
    if [[ $remote =~ ^/tmp/turnrelay\.[a-zA-Z0-9]+$ ]]; then
      ssh "${opts[@]}" -- "$HOST" "rm -f '$remote/wan.test' && rmdir '$remote'"
    fi
  }
  trap cleanup EXIT
  CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" go test -mod=readonly -trimpath -c -o "$tmp/wan.test" .
  remote=$(ssh "${opts[@]}" -- "$HOST" 'mktemp -d /tmp/turnrelay.XXXXXXXX')
  [[ $remote =~ ^/tmp/turnrelay\.[a-zA-Z0-9]+$ ]]
  scp "${opts[@]}" -- "$tmp/wan.test" "$HOST:$remote/wan.test"
  go test -mod=readonly -race -count=1 -timeout=110s -v -run '^TestWAN$' . \
    -args -wan-host="$HOST" -wan-endpoint="$ENDPOINT" -wan-binary="$remote/wan.test"
)
```

If SSH disconnects, verify removal of that specific temporary directory.
The remote test has a 90-second timeout. A remote cleanup error or a
nonzero test exit invalidates a pass even if the client printed a sample.

## Interpret the result

- A trial opens one mKCP stream with one worker, checks a 64-byte echo,
  five more RTT samples and a random 64 KiB echo. The server verifies
  one accept and one live allocation before restarting only Pion TURN.
- The timer starts before the SSH restart request. It includes the
  control round trip, startup, detection, reconnect and the first fresh
  64-byte marker echo within 18 seconds. Another 64 KiB echo must pass.
  A successful run verifies 131,520 bytes of echoed payload in total.
- Require a higher worker restart count, one accept, one live allocation
  after recovery, at least two created in total and zero remaining within
  four seconds after closing the client. The exit and its five-second
  allocation idle timeout stay in place across the TURN restart.
- Record the revision, operating systems, route description, raw trial
  count, failures including timeouts and cleanup errors, RTT samples and
  recovery times. Keep local rehearsals separate. Report the full range
  for small samples. No claim follows about surviving exit restarts,
  client IP changes, long outages or multiple public relay services.

## Account rotation

[The rotation trial](ROTATION.md) uses two ephemeral accounts on the
same endpoint. Rehearse locally with `make xray-mkcp-providers` from the
repository root. This includes `TestWANDynamicLoopback` and needs no SSH.

For an authorized dedicated host, use the same host checks, staging and
cleanup as above. Before building either end, prepare the local module
below in a private temporary directory. Run the existing **Run on a
dedicated test host** subshell from that directory, changing only
`-run '^TestWAN$'` to `-run '^TestWANDynamic$'`. Verify the port is free
immediately before starting and after cleanup. Remove the local staging
files when finished.

```sh
# Start in experiments/xray-finalmask.
core=$(cd ../.. && pwd)
lab=$(mktemp -d)
cp go.mod go.sum ./*.go "$lab/"
cp testdata/providers/wan_test.go "$lab/dynamic_wan_test.go"
cd "$lab"
export GOWORK=off
go mod edit -replace="github.com/romanrublev/turnrelay=$core"
go test -mod=readonly -race -count=1 -run '^TestWANDynamicLoopback$' .
```

Both binaries must include the extra test file. The ordinary fixture
rejects a dynamic request. The rotation check requires a single stream,
one worker restart, one allocation per account and both allocations
released. It does not restart the remote relay or run a bandwidth test.
