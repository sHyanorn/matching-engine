"""Summarises the runs of D069 from the files run.sh wrote.

    python3 bench-results/symbols/summary.py DIR

DIR is the out of run.sh. For throughput it prints, per level,
distribution and symbol count, the median commands per second with the
range of the runs, and, from DIR/benchstat.txt (benchstat.sh), the change
from the next lower count with its p-value; a change is claimed only at
p < 0.05. Then the engine's other figures per pass, memory and idle CPU,
as medians with ranges.
"""

import os
import re
import statistics
import sys

COUNTS = [1, 10, 100, 1000, 3000, 10000]
LINE = re.compile(r"^Benchmark(\w+)/(\S+?)(?:-\d+)?\s+\d+\s+(.*)$")


def runs(path):
    """{(name, keys): [{unit: value}]} from the benchmark lines in path."""
    out = {}
    if not os.path.exists(path):
        return out
    for line in open(path):
        m = LINE.match(line)
        if not m:
            continue
        keys = tuple(tuple(p.split("=", 1)) for p in m.group(2).split("/"))
        fields = m.group(3).split()
        values = {fields[i + 1]: float(fields[i]) for i in range(0, len(fields) - 1, 2)}
        out.setdefault((m.group(1), keys), []).append(values)
    return out


def count_of(keys):
    return int(dict(keys)["S"])


def fmt(v):
    if abs(v) >= 1000 or v == int(v):
        return f"{v:,.0f}"
    if abs(v) >= 10:
        return f"{v:.1f}"
    return f"{v:.3g}"


def stat(rs, unit):
    vs = [r[unit] for r in rs if unit in r]
    if not vs:
        return "-"
    if len(vs) == 1:
        return fmt(vs[0])
    return f"{fmt(statistics.median(vs))} ({fmt(min(vs))} to {fmt(max(vs))})"


def benchstat(path):
    """{(level, dist, count): (change, p)} for cmds/s, from benchstat.txt."""
    out = {}
    if not os.path.exists(path):
        return out
    level = high = None
    unit = None
    for line in open(path):
        line = line.rstrip("\n")
        m = re.match(r"^== (\w+) (\d+) (\d+)$", line)
        if m:
            level, high, unit = m.group(1), int(m.group(3)), None
            continue
        cells = line.split(",")
        if len(cells) == 7 and cells[0] == "":
            unit = cells[1]
            continue
        if unit == "cmds/s" and len(cells) == 7 and cells[0] in ("uniform", "zipf"):
            out[(level, cells[0], high)] = (cells[5], cells[6].split()[0].removeprefix("p="))
    return out


def main(d):
    lines = []
    p = lines.append
    exits = {}
    total = 0
    if os.path.exists(os.path.join(d, "runs.txt")):
        for line in open(os.path.join(d, "runs.txt")):
            total += 1
            exits[line.split()[-1]] = exits.get(line.split()[-1], 0) + 1
    p(f"runs: {total}, exits: " + ", ".join(f"{k}: {v}" for k, v in sorted(exits.items())))
    for name in ("not-run.txt", "interrupted.txt"):
        f = os.path.join(d, name)
        if os.path.exists(f):
            p(f"{name}: {open(f).read().strip()}")
    p("")
    stats = benchstat(os.path.join(d, "benchstat.txt"))
    p("Throughput, commands per second: median (range), and the change from the next lower count")
    p("with its p-value (benchstat); claimed: p < 0.05.")
    p(f"{'level':<7} {'dist':<8} {'symbols':>7} {'runs':>4}  {'commands/s':<38} {'change':>8} {'p':>6}  claimed")
    engine = {}
    for level, bench in (("book", "Symbols"), ("engine", "EngineSymbols")):
        for dist in ("uniform", "zipf"):
            rs = runs(os.path.join(d, level, dist + ".txt"))
            for n in COUNTS:
                r = rs.get((bench, (("S", str(n)), ("dist", dist))), [])
                if not r:
                    continue
                change, pv = stats.get((level, dist, n), ("", ""))
                claimed = ""
                if pv:
                    claimed = "yes" if float(pv) < 0.05 else "no"
                p(f"{level:<7} {dist:<8} {n:>7} {len(r):>4}  {stat(r, 'cmds/s'):<38} {change:>8} {pv:>6}  {claimed}")
                if level == "engine":
                    engine[(dist, n)] = r
    p("")
    p("Engine, per pass: median (range)")
    units = ("cpu-s", "gcs", "threads", "fsyncs", "busy", "start-s", "close-s", "replay-s")
    for (dist, n), r in engine.items():
        p(f"{dist:<8} {n:>6}: " + "; ".join(f"{u} {stat(r, u)}" for u in units))
    p("")
    p("Memory: median (range) over the runs")
    for level, bench in (("book", "SymbolsMemory"), ("engine", "EngineSymbolsMemory")):
        rs = runs(os.path.join(d, "memory", level + ".txt"))
        for shape in ("resting", "empty"):
            for n in COUNTS:
                r = rs.get((bench, (("S", str(n)), ("shape", shape))), [])
                if not r:
                    continue
                us = ["heap-MiB", "B/order", "stack-MiB", "rss-MiB"] + (["threads"] if level == "engine" else [])
                us = [u for u in us if any(u in x for x in r)]
                p(f"{level:<7} {shape:<8} {n:>6} runs {len(r)}: " + "; ".join(f"{u} {stat(r, u)}" for u in us))
    p("")
    r = runs(os.path.join(d, "memory", "idle.txt")).get(("EngineIdle", (("S", "10000"),)), [])
    if r:
        p(f"Idle at 10,000 symbols, runs {len(r)}: " + "; ".join(f"{u} {stat(r, u)}" for u in ("cpu-s", "cores", "fsyncs")))
    print("\n".join(lines))


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    main(sys.argv[1])
