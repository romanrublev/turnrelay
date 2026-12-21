"""Read JSON Lines from make xray-compare and print a Markdown table."""

import json
import math
import statistics
import sys

ARMS = ("direct", "standard", "default", "explicit", "auto")


def percentile(samples, q):
    """Nearest rank, for q between 0 and 1 inclusive of 1."""
    return sorted(samples)[math.ceil(len(samples) * q) - 1]


def positive(x):
    return type(x) in (float, int) and math.isfinite(x) and x > 0


def load(lines, expected):
    by_arm = {arm: {} for arm in ARMS}
    for line in lines:
        row = json.loads(line)
        arm, trial = row["arm"], row["trial"]
        if arm not in by_arm or type(trial) is not int or trial not in range(1, expected + 1):
            raise ValueError(f"unexpected sample {arm} {trial}")
        if trial in by_arm[arm]:
            raise ValueError(f"duplicate sample {arm} {trial}")
        outcomes = ("n/a",) if arm == "direct" else ("ok", "timeout")
        if row.get("error") or row["recovery"] not in outcomes:
            raise ValueError(f"{arm} {trial} failed, inspect the raw results")
        rtt = row["rtt_ms"]
        if len(rtt) != 16 or not all(map(positive, rtt)) or not positive(row["mbps"]):
            raise ValueError(f"invalid measurements for {arm} {trial}")
        if row["recovery"] == "ok":
            ms = row["recovery_ms"]
            if not positive(ms) or ms > 10000:
                raise ValueError(f"invalid reply time for {arm} {trial}")
        elif "recovery_ms" in row:
            raise ValueError(f"unexpected reply time for {arm} {trial}")
        by_arm[arm][trial] = row
    if expected < 1 or any(len(group) != expected for group in by_arm.values()):
        raise ValueError(f"expected {expected} complete trials")
    return by_arm


def report(rows):
    print("| Path | RTT p50 / p95 / p99 (ms) | Median Mbit/s | Recovered in 10 s | Recovery p50 / p95 (ms) |")
    print("| --- | ---: | ---: | ---: | ---: |")
    for arm, group in rows.items():
        samples = group.values()
        rtt = [ms for row in samples for ms in row["rtt_ms"]]
        rate = statistics.median(row["mbps"] for row in samples)
        times = [row["recovery_ms"] for row in samples if row["recovery"] == "ok"]
        count = "—" if arm == "direct" else f"{len(times)}/{len(samples)}"
        latency = " / ".join(f"{percentile(rtt, p):.2f}" for p in (0.50, 0.95, 0.99))
        delay = " / ".join(f"{percentile(times, p):.1f}" for p in (0.50, 0.95)) if times else "—"
        print(f"| `{arm}` | {latency} | {rate:.2f} | {count} | {delay} |")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: python3 summarize.py TRIALS < results.jsonl")
    try:
        report(load(sys.stdin, int(sys.argv[1])))
    except (ValueError, KeyError, TypeError) as err:
        sys.exit(f"invalid comparison: {err}")
