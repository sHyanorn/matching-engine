#!/usr/bin/env python3
"""steps.py FILE FIRST COMMIT...: the table of steps.sh's FILE from round FIRST on.

Each round gives the median of the three runs of a commit. The ratios are taken
within the round, to the first commit and to the one before. The figure is their
median, with the middle 95% of 10,000 resamples of the rounds, and their range.
"""
import collections
import random
import statistics
import sys

random.seed(1)
runs = collections.defaultdict(lambda: collections.defaultdict(list))  # way, commit: round: ns
for line in open(sys.argv[1]):
    r, commit, way, _, _, ns, *_ = line.split()
    if int(r) >= int(sys.argv[2]):
        runs[way, commit][int(r)].append(float(ns))


def show(base, other):
    ratios = [statistics.median(other[r]) / statistics.median(base[r]) for r in base]
    medians = sorted(statistics.median(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
    return "{:.3f} ({:.3f} to {:.3f}), {:.3f} to {:.3f}".format(statistics.median(ratios), medians[250], medians[9749], min(ratios), max(ratios))


print("| Collector | Commit | Rounds | Median | To the first | To the one before |")
print("|---|---|---|---|---|---|")
for way in ("gc", "nogc"):
    commits = sys.argv[3:]
    for i, c in enumerate(commits):
        rounds = runs[way, c]
        ns = statistics.median(statistics.median(v) for v in rounds.values())
        ratios = f"{show(runs[way, commits[0]], rounds)} | {show(runs[way, commits[i - 1]], rounds)}" if i else " | "
        print(f"| {'on' if way == 'gc' else 'off'} | {c} | {len(rounds)} | {ns / 1000:.2f} µs | {ratios} |")
