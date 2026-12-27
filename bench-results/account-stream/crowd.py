#!/usr/bin/env python3
"""crowd.py DIR: the runs of crowd.sh in DIR, with the lines of D134."""
import pathlib
import statistics
import sys

runs = {}
for line in (pathlib.Path(sys.argv[1]) / "crowd.txt").read_text().splitlines():
    engine, part, _, r, *rest = line.split()
    if part == "many":  # what comes before "with" is without the 996
        rest = rest[rest.index("with") + 1 :]
    runs.setdefault(part, {}).setdefault(engine, {})[int(r)] = {k: float(v) for k, v in zip(rest[::2], rest[1::2])}

if many := runs.get("many"):
    print("| Engine | Round | Orders/s | p50, ms | p99, ms | Memory, MB | Readers closed | Refused | Lines |")
    print("|---|---|---|---|---|---|---|---|---|")
    for engine, rounds in many.items():
        for r, f in rounds.items():
            held = f["peak_MB"] <= 700 and f["p99_us"] <= 100_000 and f["readers_closed"] == 0
            print(f"| {engine} | {r} | {f['orders/s']:,.0f} | {f['p50_us'] / 1000:,.1f} | {f['p99_us'] / 1000:,.1f} | {f['peak_MB']:,.0f} | {f['readers_closed']:.0f} | {f['refused']:.0f} | {'held' if held else 'FAILED'} |")
    print()
if live := runs.get("live"):
    print("| At 10,000 orders/s | Old, µs | Now, µs | Median ratio | Smallest | Largest | Rounds |")
    print("|---|---|---|---|---|---|---|")
    for k in ("p50_us", "p99_us"):
        old, now = ([live[e][r][k] for r in sorted(live[e])] for e in ("old", "now"))
        ratios = [b / a for a, b in zip(old, now)]
        print(f"| {k[:3]} | {statistics.median(old):,.0f} | {statistics.median(now):,.0f} | {statistics.median(ratios):.3f} | {min(ratios):.3f} | {max(ratios):.3f} | {len(ratios)} |")
    print()
for engine, rounds in runs.get("far", {}).items():
    print(f"{engine}: {rounds[1]['events']:,.0f} events over a round trip of 200 ms in {rounds[1]['took_s']} s, closed {rounds[1]['closed']:.0f} times")
