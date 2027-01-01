#!/usr/bin/env python3
"""orders.py FILE: the ratios to before of a run of orders.sh.

Each is the median over the rounds, with the middle 95% of 10,000 resamples of
the rounds and its range.
"""
import collections
import random
import re
import statistics
import sys

random.seed(1)
took = collections.defaultdict(dict)
for m in re.finditer(r"^round (\d+) (\w+) (\w+) p50 (\S+) p99 \S+ cpu (\S+)", open(sys.argv[1]).read(), re.M):
    took[m[2], m[3]][int(m[1])] = {"p50": float(m[4]), "CPU": float(m[5])}
for way in ("http", "oe"):
    for what in ("p50", "CPU"):
        for case in ("now", "same"):
            before, now = took[way, "before"], took[way, case]
            ratios = [now[r][what] / before[r][what] for r in sorted(before)]
            medians = sorted(statistics.median(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
            print(f"{way} {what} {case}: {statistics.median(ratios):.3f} (95%: {medians[250]:.3f} to {medians[9749]:.3f}), {min(ratios):.3f} to {max(ratios):.3f}, {len(ratios)} rounds")
