#!/usr/bin/env python3
"""summary.py DIR: the tables of README.md from DIR, the files run.sh writes.

The cases of a round follow each other within seconds, so a ratio is taken
within each round, of the medians of the round's three runs of a benchmark. The interval is the middle 95% of the median ratio over
10,000 resamples of the rounds.
"""
import collections
import json
import pathlib
import random
import re
import statistics
import sys

random.seed(1)
root = pathlib.Path(sys.argv[1])


def compare(base, other):
    ratios = [y / x for x, y in zip(base, other, strict=True)]
    medians = sorted(statistics.median(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
    return medians[250], statistics.median(ratios), medians[9749], min(ratios), max(ratios)


def show(c):
    lo, mid, hi, least, most = (f"{100 * (v - 1):+.1f}%" for v in c)
    return f"{mid} ({lo} to {hi}) | {least} to {most}"


def judge(after, same):
    if after[0] <= 1 <= after[2] or same[0] <= after[1] <= same[2]:
        return "no difference shows"
    return "slower" if after[1] > 1 else "faster"


runs = collections.defaultdict(lambda: collections.defaultdict(dict))  # measure, case, round
passes = collections.defaultdict(list)
for name in ("core", "engine", "engine1", "amend"):
    if not (root / f"{name}.txt").exists():
        continue  # the first two runs had no engine1
    for m in re.finditer(r"^(\d+) (\w+) Benchmark(\S+?)(?:-\d+)?\s+\d+\s+([\d.]+) ns/op", (root / f"{name}.txt").read_text(), re.M):
        passes[m[3] + (", one CPU" if name == "engine1" else ""), m[2], int(m[1])].append(float(m[4]))
for (name, case, r), values in passes.items():
    runs[name, "ns"][case][r] = statistics.median(values)
void = set()
for f in root.glob("load-*.json"):
    _, r, case = f.stem.split("-")
    report = json.loads(f.read_text())
    if not report["valid"]:
        void.add(int(r))
    for p in ("p50", "p90", "p99", "p99_9"):
        runs[f"order to trade push, {p.replace('_', '.')}", "µs"][case][int(r)] = report["latency_us"]["trade_push"][p]

print("| Measure | Rounds | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |")
print("|---|---|---|---|---|---|---|---|---|")
for (name, unit), cases in runs.items():
    if "before" not in cases:
        continue
    rounds = sorted(r for r in cases["before"] if unit == "ns" or r not in void)
    a, b, s = ([cases[c][r] for r in rounds] for c in ("before", "after", "same"))
    ab, same = compare(a, b), compare(a, s)
    print(f"| {name} | {len(rounds)} | {statistics.median(a):.3g} {unit} | {statistics.median(b):.3g} {unit} | {show(ab)} | {show(same)} | {judge(ab, same)} |")

print("\n| Open orders | Change | Median | To a cancel and an order (95%) | Its range |")
print("|---|---|---|---|---|")
for (name, _), cases in runs.items():
    if not name.startswith("Amend/"):
        continue
    _, opened, way = name.split("/")
    base = runs[f"Amend/{opened}/cancel+order", "ns"]["after"]
    a, b = [base[r] for r in sorted(base)], [cases["after"][r] for r in sorted(base)]
    ratio = "" if way == "cancel+order" else show(compare(a, b))
    print(f"| {opened[5:]} | {way} | {statistics.median(b):.0f} ns | {ratio or ' | '} |")
print(f"\nVoid rounds of the load test: {sorted(void) or 'none'}")

print("\n| The core in one program | Links | Before | After | After to before (95%) | Its range | Same to before (95%) | Its range | Verdict |")
print("|---|---|---|---|---|---|---|---|---|")
links = collections.defaultdict(list)
for line in (root / "links.txt").read_text().splitlines():
    f = line.split()
    links[f[2]].append([float(f[i]) for i in (4, 6, 10, 12)])
for sd, rows in links.items():
    before, after, ab, same = zip(*rows)
    c = []
    for ratios in (ab, same):
        means = sorted(statistics.mean(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
        c.append((means[250], statistics.mean(ratios), means[9749], min(ratios), max(ratios)))
    print(f"| {sd} | {len(rows)} | {statistics.median(before):.1f} ns | {statistics.median(after):.1f} ns | {show(c[0])} | {show(c[1])} | {judge(*c)} |")
