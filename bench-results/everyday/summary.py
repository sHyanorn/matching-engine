#!/usr/bin/env python3
"""summary.py DIR: compare old and new in DIR, the files run.sh writes.

The two runs of a round follow each other within seconds, so the median of
their ratios is steadier than the ratio of the medians on a shared machine.
The interval is the middle 95% of that median over 10,000 resamples of the
rounds.
"""
import collections
import pathlib
import random
import re
import statistics
import sys

random.seed(1)
root = pathlib.Path(sys.argv[1])
print("| Benchmark | CPUs | ns/op before | ns/op now | Median ratio | 95% | Rounds |")
print("|---|---|---|---|---|---|---|")
for old in sorted(root.glob("old-cpu*.txt")):
    cpus = re.search(r"cpu(\d+)", old.name).group(1)
    runs = []
    for f in (old, root / old.name.replace("old", "new")):
        by = collections.defaultdict(list)
        for m in re.finditer(r"^(Benchmark\S+?)(?:-\d+)?\s+\d+\s+([\d.]+) ns/op", f.read_text(), re.M):
            by[m.group(1)].append(float(m.group(2)))
        runs.append(by)
    for name, a in runs[0].items():
        b = runs[1][name]
        ratios = [y / x for x, y in zip(a, b, strict=True)]
        medians = sorted(statistics.median(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
        lo, mid, hi = medians[250], statistics.median(ratios), medians[9749]
        pct = "{:+.1f}%".format
        print(f"| `{name}` | {cpus} | {statistics.median(a):.0f} | {statistics.median(b):.0f} | {pct(100 * (mid - 1))} | {pct(100 * (lo - 1))} to {pct(100 * (hi - 1))} | {len(a)} |")
