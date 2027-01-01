#!/usr/bin/env python3
"""many.py FILE: the table of what BenchmarkTriggers printed to FILE."""
import collections
import pathlib
import re
import statistics
import sys

print("| Stop orders that one trade reaches | They | Runs | The symbol is held up for | Range |")
print("|---|---|---|---|---|")
many = collections.defaultdict(list)
for m in re.finditer(r"^BenchmarkTriggers/stops=(\d+)/trade=(\w+)\S*\s+1\s+(\d+) ns/op", pathlib.Path(sys.argv[1]).read_text(), re.M):
    many[int(m[1]), m[2]].append(int(m[3]) / 1e6)
for (n, trades), ms in many.items():
    print(f"| {n:,} | {'trade, one order each' if trades == 'true' else 'rest'} | {len(ms)} | {statistics.median(ms):.0f} ms | {min(ms):.0f} to {max(ms):.0f} ms |")
