"""Parts B and C of D058 from a slot's directory.

python3 bench-results/level-reuse/summary.py SLOT prints:

Part B, from the runs `scripts/harness.sh perf` wrote to
SLOT/B/runs/matching-engine-{B,L,D,LD}: per build and scenario the median
throughput and how many runs were VALID, exited 0 and had the published
hash; then per scenario the savings of L and D and their interaction in ns
per message over the rounds, and the verdict D058 gives each change. A
run's time per message is t = 1e9 / throughput_msgs_per_s of its result
JSON. Per round and scenario, the saving of L is ((tB - tL) + (tD - tLD)) / 2,
that of D ((tB - tD) + (tL - tLD)) / 2, and the interaction
(tB - tL) - (tD - tLD). A round in which any of the four runs has no
throughput, is not VALID or exited other than 0 gives no saving and counts
against both changes. A change saves time only if its saving is above 0 in
at least 8 rounds of every scenario.

Part C, from the TestProfReplay outputs in SLOT/C/BUILD/SCENARIO/RUN.txt:
per build and scenario the median ns per message of the plain passes and of
the wire passes, from each pass's messages and nanoseconds, and the range
of the collector's cycles and of the objects allocated per pass. It decides
nothing.
"""

import glob
import json
import os
import re
import statistics
import sys

BUILDS = ["B", "L", "D", "LD"]
SCENARIOS = ["static", "normal", "swing-25", "swing-40", "flash-crash"]
NEED = 8
PASS = re.compile(
    r"^pass \d+ wire=(true|false): [0-9.]+ ns/msg, (\d+) msgs in (\d+) ns, gc cycles (\d+), .* (\d+) objects allocated$",
    re.M,
)


def run(out, build, scenario, rnd):
    """The run's throughput in messages/s, or None; whether it was VALID and
    exited 0; whether it had the published hash."""
    txt = os.path.join(out, "runs", f"matching-engine-{build}", scenario, f"{rnd}.txt")
    m = re.search(r"^Harness exit code: (-?[0-9]+)$", open(txt).read(), re.M)
    if not m:
        sys.exit(f"{txt}: no 'Harness exit code' line in the harness output")
    try:
        j = json.load(open(txt[:-4] + ".json"))
    except (OSError, json.JSONDecodeError):
        return None, False, False
    c = j.get("correctness", {})
    ok = j.get("verdict") == "VALID" and int(m.group(1)) == 0
    return j.get("throughput_msgs_per_s") or None, ok, c.get("computed_hash") == c.get("expected_hash")


def fig(x, width, prec):
    if not x:
        return " ".join(f"{'-':>{width}}" for _ in range(3))
    return f"{statistics.median(x):{width}.{prec}f} {min(x):{width}.{prec}f} {max(x):{width}.{prec}f}"


def part_b(out):
    rounds = sorted(
        {int(os.path.basename(f)[:-4]) for f in glob.glob(os.path.join(out, "runs", "matching-engine-B", "*", "*.txt"))}
    )
    runs = {(b, s, r): run(out, b, s, r) for b in BUILDS for s in SCENARIOS for r in rounds}

    print("Part B")
    print(f"{'build':5} {'scenario':12} {'runs':>4} {'median M/s':>10} {'min':>7} {'max':>7}  VALID, exit 0  published hash")
    for b in BUILDS:
        for s in SCENARIOS:
            x = [runs[b, s, r][0] / 1e6 for r in rounds if runs[b, s, r][0]]
            ok = sum(runs[b, s, r][1] for r in rounds)
            hashed = sum(runs[b, s, r][2] for r in rounds)
            print(f"{b:5} {s:12} {len(rounds):4} {fig(x, 7, 3):>26}  {ok:2}/{len(rounds)}          {hashed:2}/{len(rounds)}")

    print()
    print(f"ns per message over {len(rounds)} rounds; a saving above 0 means less time")
    print(f"{'scenario':12} {'figure':12} {'above 0':>8} {'median':>7} {'min':>7} {'max':>7}")
    passed = {"L": True, "D": True}
    for s in SCENARIOS:
        sav = {"L": [], "D": [], "interaction": []}
        for r in rounds:
            if not all(runs[b, s, r][0] and runs[b, s, r][1] for b in BUILDS):
                continue
            t = {b: 1e9 / runs[b, s, r][0] for b in BUILDS}
            sav["L"].append(((t["B"] - t["L"]) + (t["D"] - t["LD"])) / 2)
            sav["D"].append(((t["B"] - t["D"]) + (t["L"] - t["LD"])) / 2)
            sav["interaction"].append((t["B"] - t["L"]) - (t["D"] - t["LD"]))
        for k, x in sav.items():
            above = sum(v > 0 for v in x)
            if k in passed:
                passed[k] &= above >= NEED
            name = f"saving of {k}" if k in passed else k
            print(f"{s:12} {name:12} {above:3}/{len(rounds):<4} {fig(x, 7, 2)}")
    print()
    for k, ok in passed.items():
        verdict = "saves time on this laptop" if ok else f"not settled, above 0 in fewer than {NEED} rounds in some scenario"
        print(f"verdict {k}: {verdict}")


def part_c(out):
    print("Part C")
    print(f"{'build':5} {'scenario':9} {'runs':>4} {'exit 0':>6} {'hash':>4} {'plain ns/msg':>12} {'wire ns/msg':>11}"
          f" {'GC cycles':>9} {'objects per pass':>17}")
    for b in BUILDS:
        for s in ["normal", "swing-25"]:
            files = sorted(glob.glob(os.path.join(out, b, s, "*.txt")))
            if not files:
                continue
            ok = hashed = 0
            plain, wire, gc, objs = [], [], [], []
            for f in files:
                t = open(f).read()
                ok += t.rstrip().endswith("exit 0")
                hashed += " matches, " in t
                for w, msgs, ns, cycles, n in PASS.findall(t):
                    (wire if w == "true" else plain).append(int(ns) / int(msgs))
                    gc.append(int(cycles))
                    objs.append(int(n))
            print(f"{b:5} {s:9} {len(files):4} {ok:6} {hashed:4} {statistics.median(plain):12.2f}"
                  f" {statistics.median(wire):11.2f} {min(gc):>4} to {max(gc):<2} {min(objs):>7} to {max(objs)}")


def main():
    if len(sys.argv) != 2:
        sys.exit("usage: summary.py SLOT")
    part_b(os.path.join(sys.argv[1], "B"))
    print()
    part_c(os.path.join(sys.argv[1], "C"))


main()
