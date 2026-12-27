#!/usr/bin/env python3
"""tail.py DIR: the table of the reports that tail.sh leaves in DIR.

The ratios are taken within a round. The figure is their median, with the
middle 95% of 10,000 resamples of the rounds, and their range.
"""
import json
import pathlib
import random
import statistics
import sys

random.seed(1)
reports = {}
void = set()
for f in pathlib.Path(sys.argv[1]).glob("*-*.json"):
    r, case = f.stem.split("-")
    report = json.loads(f.read_text())
    reports[int(r), case] = report["latency_us"]["trade_push"]
    if not report["valid"]:
        void.add(int(r))
rounds = sorted({r for r, _ in reports} - void)


def show(p, a, b):
    ratios = [reports[r, a][p] / reports[r, b][p] for r in rounds]
    medians = sorted(statistics.median(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
    return "{:.2f} ({:.2f} to {:.2f}), {:.2f} to {:.2f}".format(statistics.median(ratios), medians[250], medians[9749], min(ratios), max(ratios))


print(f"| Order to trade push, {len(rounds)} rounds | None | Parked | Resting | Parked to none | Resting to none | Parked to resting |")
print("|---|---|---|---|---|---|---|")
for p in ("p50", "p90", "p99", "p99_9", "max"):
    ms = [statistics.median(reports[r, c][p] for r in rounds) / 1000 for c in ("none", "parked", "resting")]
    print(f"| {p.replace('_', '.')} | {' | '.join(f'{v:.2f} ms' for v in ms)} | {show(p, 'parked', 'none')} | {show(p, 'resting', 'none')} | {show(p, 'parked', 'resting')} |")
print(f"\nVoid rounds: {sorted(void) or 'none'}")
