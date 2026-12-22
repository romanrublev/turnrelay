"""Validate the local TURN transport matrix and print its Markdown table."""

import json
import statistics
import sys

from summarize import percentile, positive

PATHS = {
    ("udp", "udp", "udp"): 1,
    ("tcp", "tcp", "tcp"): 1,
    ("tls", "tls", "tls"): 1,
    ("mixed", "udp", "tcp"): 1,
    ("mixed", "tcp", "tls"): 2,
}


def load(lines, trials):
    groups = {path: {} for path in PATHS}
    for line in lines:
        row = json.loads(line)
        path = row["arm"], row["from"], row["to"]
        trial = row["trial"]
        if path not in groups or type(trial) is not int or not 1 <= trial <= trials:
            raise ValueError(f"unexpected sample {path} {trial}")
        if trial in groups[path]:
            raise ValueError(f"duplicate sample {path} {trial}")
        if row.get("error") or type(row["restarts"]) is not int or row["restarts"] != PATHS[path]:
            raise ValueError(f"unexpected recovery {path} {trial}")
        rtt = row["rtt_ms"]
        if (not isinstance(rtt, list) or len(rtt) != 16 or not all(map(positive, rtt))
                or not positive(row["mbps"]) or not positive(row["recovery_ms"])):
            raise ValueError(f"invalid measurements {path} {trial}")
        groups[path][trial] = row
    if trials < 1 or any(len(group) != trials for group in groups.values()):
        raise ValueError(f"expected {trials} complete trials")
    return groups


def report(groups):
    print("| Before → after | RTT p50 / p95 (ms) | Median Mbit/s | Median recovery (ms) |")
    print("| --- | ---: | ---: | ---: |")
    for (_, before, after), group in groups.items():
        rows = group.values()
        rtt = [ms for row in rows for ms in row["rtt_ms"]]
        rate = statistics.median(row["mbps"] for row in rows)
        recovery = statistics.median(row["recovery_ms"] for row in rows)
        latency = f"{percentile(rtt, .50):.2f} / {percentile(rtt, .95):.2f}"
        print(f"| {before.upper()} → {after.upper()} | {latency} | {rate:.2f} | {recovery:.1f} |")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: python3 -B summarize_transports.py TRIALS < results.jsonl")
    try:
        report(load(sys.stdin, int(sys.argv[1])))
    except (ValueError, KeyError, TypeError) as err:
        sys.exit(f"invalid transport matrix: {err}")
