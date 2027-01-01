#!/usr/bin/env python3
"""summary.py DIR: the tables of README.md from DIR, which run.sh, core.sh and
cause.sh fill as README.md says.

The ratios are taken within a round, of the medians of its three runs of a
benchmark, and within a turn of a link. The figure is the median over the
rounds, and the mean over the links. Its interval is the middle 95% of 10,000
resamples of the rounds or links.
"""
import collections
import json
import pathlib
import random
import re
import statistics
import sys

LINE = 1.02
random.seed(1)
root = pathlib.Path(sys.argv[1])


def show(ratios, figure):
    means = sorted(figure(random.choices(ratios, k=len(ratios))) for _ in range(10_000))
    return "{:.3f} ({:.3f} to {:.3f}), {:.3f} to {:.3f}".format(figure(ratios), means[250], means[9749], min(ratios), max(ratios))


def row(name, unit, base, ratios, figure):
    held = " and ".join(c for c in ("after", "parked") if figure(ratios[c]) > LINE)
    verdict = "none" if name.endswith("one CPU") else held + " over it" if held else "held"
    print(f"| {name} | {len(ratios['same'])} | {base:.3g} {unit} | {' | '.join(show(ratios[c], figure) for c in ('same', 'after', 'parked'))} | {verdict} |")


print("| Load | Rounds | Before | Same to before | After to before | Parked to before | The line, 1.02 |")
print("|---|---|---|---|---|---|---|")
links = collections.defaultdict(list)
for line in (root / "core.txt").read_text().splitlines():
    f = line.split()
    links[f[2]].append(dict(zip(f[3::2], map(float, f[4::2]))))
for sd, runs in links.items():
    row(f"core, {sd}", "ns", statistics.median(r["before"] for r in runs), {c: [r[c + "/before"] for r in runs] for c in ("same", "after", "parked")}, statistics.mean)

passes = collections.defaultdict(list)
for name in ("engine", "engine1"):
    for m in re.finditer(r"^(\d+) (\w+) Benchmark(\S+?)(?:-\d+)?\s+\d+\s+([\d.]+) ns/op", (root / f"{name}.txt").read_text(), re.M):
        passes[m[3] + (", one CPU" if name == "engine1" else ""), m[2], int(m[1])].append(float(m[4]) / 1000)
void = set()
tail = collections.defaultdict(dict)
for f in root.glob("load-*.json"):
    _, r, case = f.stem.split("-")
    report = json.loads(f.read_text())
    if not report["valid"]:
        void.add(int(r))
    passes["load test, p50 from an order to the push of its trade", case, int(r)].append(report["latency_us"]["trade_push"]["p50"])
    for p in ("p99", "p99_9"):
        tail[p, case][int(r)] = report["latency_us"]["trade_push"][p] / 1000
loads = collections.defaultdict(lambda: collections.defaultdict(dict))
for (name, case, r), values in passes.items():
    if not (name.startswith("load") and r in void):
        loads[name][case][r] = statistics.median(values)
for name, cases in loads.items():
    before = cases["before"]
    row(name, "µs", statistics.median(before.values()), {c: [cases[c][r] / before[r] for r in sorted(before)] for c in ("same", "after", "parked")}, statistics.median)
print(f"\nVoid rounds of the load test: {sorted(void) or 'none'}")

if (root / "cause.txt").exists():
    print("\n| The cause: benchmark | CPUs | After to before | Wide to before | Narrow to after | Parked to after | Resting to before |")
    print("|---|---|---|---|---|---|---|")
    runs = collections.defaultdict(dict)
    for line in (root / "cause.txt").read_text().splitlines():
        f = line.split()
        runs[re.sub(r"^Benchmark|-\d+$", "", f[3]), f[2]].setdefault(f[1], {})[f[0]] = float(f[5])
    for (name, way), cases in runs.items():
        cells = [show([cases[a][r] / cases[b][r] for r in cases[b]], statistics.median) for a, b in (("after", "before"), ("wide", "before"), ("narrow", "after"), ("parked", "after"), ("resting", "before"))]
        print(f"| {name} | {dict(four='4', one='1', nogc='1, no collector')[way]} | {' | '.join(cells)} |")

print("\n| From an order to the push of its trade, without a line | Before | Parked | Same to before | After to before | Parked to before | Rounds in which parked was slower |")
print("|---|---|---|---|---|---|---|")
for p in ("p99", "p99_9"):
    rounds = sorted(tail[p, "before"].keys() - void)
    ratios = {c: [tail[p, c][r] / tail[p, "before"][r] for r in rounds] for c in ("same", "after", "parked")}
    medians = [f"{statistics.median(tail[p, c][r] for r in rounds):.2f} ms" for c in ("before", "parked")]
    print(f"| {p.replace('_', '.')} | {' | '.join(medians)} | {' | '.join(show(ratios[c], statistics.median) for c in ratios)} | {sum(x > 1 for x in ratios['parked'])} of {len(rounds)} |")
