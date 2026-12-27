#!/usr/bin/env python3
"""cause.py FILE: the medians of the runs of cause.sh, and their ratios to
the run without a stream in the same round."""
import statistics
import sys

runs = {}
for line in open(sys.argv[1]):
    case, r, _, rate, _, engine, _, streams, _, loadgen = line.split()
    runs.setdefault(case, {})[r] = tuple(map(float, (rate, engine, streams, loadgen)))
print("| Streams | Requests/s | Median ratio | Smallest | Largest | CPU s: engine | their client | loadgen |")
print("|---|---|---|---|---|---|---|---|")
for case in ("none", "idle", "one", "all", "each"):
    of = runs[case]
    ratios = [of[r][0] / runs["none"][r][0] for r in of]
    rate, *cpu = (statistics.median(x[i] for x in of.values()) for i in range(4))
    print(f"| {case} | {rate:,.0f} | {statistics.median(ratios):.3f} | {min(ratios):.3f} | {max(ratios):.3f} | " + " | ".join(f"{c:.2f}" for c in cpu) + " |")
