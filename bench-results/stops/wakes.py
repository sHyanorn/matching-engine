#!/usr/bin/env python3
"""Usage: bench-results/stops/wakes.py ROUNDS OUT CASE...

From a clone of this repository with its history: runs the benchmark of
steps.sh, an order that rests and a cancel with 100,000 others open, and counts
how often a thread went to sleep. A CASE is a commit, or COMMIT:N for that
commit with N more steps of a loop in each command, in the goroutine of the
symbol. In each round each case is linked with another layout and with other
global variables, as in steps.sh, and runs once on four CPUs and once on one.
OUT gets a line for each round and case. The table is printed at the end: the
time of an operation, how often a thread slept for it, and the medians of the
ratios and of the differences to the first case within a round.
"""
import os
import pathlib
import random
import re
import statistics
import subprocess
import sys
import tempfile
import time

OPS = 300_000


def link(tree, case, r):
    rng = random.Random(f"{r} {case}")
    size = lambda i: rng.randint(1, 8 << i // 4 * 3)
    kinds = ("[%d]byte", "[%d]*byte", "= [%d]byte{1}", "= [%d]*byte{new(byte)}")
    pads = "".join(f"var pad{i} {kinds[i % 4] % size(i)}\n" for i in range(12))
    names = ", ".join(f"&pad{i}" for i in range(12))
    (tree / "internal/engine/pads_test.go").write_text(f"package engine\n\n{pads}\nvar pads = []any{{{names}}}\n\nfunc init() {{ clear(pads[:0]) }}\n")
    subprocess.run(["go", "test", "-c", f"-ldflags=-randlayout={r}", "-o", f"{tree}.test", "./internal/engine"], cwd=tree, check=True)


def run(binary, cpus, ops):
    p = subprocess.Popen([binary, "-test.run", "^$", "-test.bench", "^BenchmarkRestAndCancel$/^open=100000$", "-test.benchtime", f"{ops}x", "-test.cpu", str(cpus)], stdout=subprocess.PIPE, text=True)
    out = p.stdout.read()
    _, status, usage = os.wait4(p.pid, 0)
    assert status == 0, out
    return float(re.search(r"([\d.]+) ns/op", out)[1]), usage.ru_nvcsw


rounds, out, cases = int(sys.argv[1]), open(sys.argv[2], "w"), sys.argv[3:]
rows = {c: [] for c in cases}
with tempfile.TemporaryDirectory() as tmp:
    trees = {}
    for i, case in enumerate(cases):
        commit, _, steps = case.partition(":")
        trees[case] = tree = pathlib.Path(tmp, str(i))
        tree.mkdir()
        archive = subprocess.run(["git", "archive", commit], check=True, capture_output=True).stdout
        subprocess.run(["tar", "-x", "-C", tree], input=archive, check=True)
        if steps:
            market = tree / "internal/engine/market.go"
            head = "func (m *market) apply(rec logRecord, n *name) (OrderStatus, error) {\n"
            source = market.read_text()
            assert source.count(head) == 1
            market.write_text(source.replace(head, f"var delayed int\n\n{head}\tfor range {steps} {{\n\t\tdelayed++\n\t}}\n"))
    for r in range(1, rounds + 1):
        for case in cases:
            link(trees[case], case, r)
        time.sleep(3)  # the disk still writes what was linked
        for i in range(len(cases)):
            case = cases[(i + r) % len(cases)]
            binary = f"{trees[case]}.test"
            four, slept = run(binary, 4, OPS)
            _, before = run(binary, 4, 1)  # the orders that are open, which the time leaves out
            one, _ = run(binary, 1, OPS)
            rows[case].append((four, (slept - before) / OPS, one))
            print(r, case, four, f"{rows[case][-1][1]:.4f}", one, file=out, flush=True)

print("| Case | Four CPUs | Sleeps | One CPU | More on one CPU | More on four CPUs | Time, ratio | Sleeps, ratio |")
print("|---|---|---|---|---|---|---|---|")
for case, got in rows.items():
    med = [statistics.median(g[k] for g in got) for k in range(3)]
    more = [statistics.median(g[k] - b[k] for g, b in zip(got, rows[cases[0]])) for k in (2, 0)]
    ratio = [statistics.median(g[k] / b[k] for g, b in zip(got, rows[cases[0]])) for k in (0, 1)]
    print(f"| {case} | {med[0] / 1000:.2f} µs | {med[1]:.2f} | {med[2] / 1000:.2f} µs | {more[0]:.0f} ns | {more[1]:.0f} ns | {ratio[0]:.3f} | {ratio[1]:.3f} |")
