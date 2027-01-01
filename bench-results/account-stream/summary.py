#!/usr/bin/env python3
"""summary.py DIR: the medians and ratios of the runs of run.sh in DIR (D134).

A ratio is that of a run to the run of f0b6a6c in the same round, or to that
of BEFORE with as many streams if there is one.
"""
import json
import pathlib
import re
import statistics
import sys

root = pathlib.Path(sys.argv[1])
LINES = {"none": 0.98, "1000": 0.90, "before-same": None}  # the last is the old engine once more
STREAMS = {"none": "0", "1000": "1,000", "before-same": "0, before again"}


def figures(part, case):
    """The figures of each round, by round."""
    runs = {}
    for f in root.glob(f"{part}-{case}-*"):
        m = re.fullmatch(rf"{part}-{case}-(\d+)\.(txt|json)", f.name)
        if not m:
            continue
        if part == "full":
            runs[int(m[1])] = (float(re.search(r"([\d.]+) cmds/s", f.read_text())[1]),)
        elif part == "rate":
            runs[int(m[1])] = (json.loads(f.read_text())["achieved_rate"],)
        else:
            push = json.loads(f.read_text())["latency_us"]["trade_push"]
            runs[int(m[1])] = (push["p50"], push["p99"])
    return runs


NAMES = {"full": ["Commands/s without HTTP"], "rate": ["Requests/s"], "latency": ["p50 of order to trade push, µs", "p99 of order to trade push, µs"]}
print("| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |")
print("|---|---|---|---|---|---|---|---|---|")
for part, names in NAMES.items():
    for i, name in enumerate(names):
        for case, line in LINES.items():
            before, now = figures(part, f"before-{case}") or figures(part, "before"), figures(part, case)
            rounds = sorted(before.keys() & now.keys())
            if not rounds:
                continue
            ratios = [now[r][i] / before[r][i] for r in rounds]
            mid = statistics.median(ratios)
            verdict = f"{line:.2f}: {'held' if mid >= line else 'FAILED'}" if line and part != "latency" else "none"
            a, b = (statistics.median(x[r][i] for r in rounds) for x in (before, now))
            print(f"| {name} | {STREAMS[case]} | {a:,.0f} | {b:,.0f} | {mid:.3f} | {min(ratios):.3f} | {max(ratios):.3f} | {len(rounds)} | {verdict} |")
for case in ("full", "rate", "latency"):
    told = [int(m[1]) for f in root.glob(f"{case}-1000-*.streams.txt") if (m := re.search(r"messages (\d+)", f.read_text()))]
    odd = [f.name for f in root.glob(f"{case}-1000-*.streams.txt") if not re.fullmatch(r"messages \d+\s*", f.read_text())]
    if told:
        print(f"\n{case}: {min(told):,} to {max(told):,} messages in a run over the 1,000 streams" + (f"; look at {', '.join(odd)}" if odd else ""))
