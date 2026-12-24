"""Prints the results of run.sh by the rules of D100.

    python3 -I summary.py OUT

A void run is left out, and with it, at 10,000 requests/s and in the core,
the run of the other version in its round. An invalid run of loadgen counts as slower than any valid one.
In a pair of runs of one round the higher figure is the slower. One version
is called slower than the other only if a two-sided sign test over the pairs
gives p < 0.05: 6 of 6, 7 of 7, 8 of 8, 8 of 9 or 9 of 10. Medians and ranges
are those of the runs left. A version carries a rate if the median p99 of its
runs there is under 5 ms, and its highest rate is the last one it carries
before the first it does not. Fewer than 6 pairs, at 10,000 requests/s or at a
number of symbols, or fewer than 3 runs at a rate give no figure. The versions
are those that env-1.txt names. symbols/ and restart/ have summaries of their
own.
"""

import glob
import json
import math
import os
import re
import statistics
import sys

OLD = NEW = CORE = ""  # set by main
PERCENTILES = ("p50", "p90", "p99", "p99_9", "max")
LEAST_PAIRS, LEAST_RUNS, BOUND = 6, 3, 5000.0  # us
PASS = 1 << 20  # commands of a run of BenchmarkEngineSymbols


def load(out):
    """{label: line} of host.jsonl."""
    path = os.path.join(out, "host.jsonl")
    if not os.path.exists(path):
        return {}
    with open(path) as f:
        return {r["label"]: r for r in map(json.loads, f)}


def e2e(out, host, part):
    """{(round, rate, version): figures} of the runs that are not void."""
    runs = {}
    for label, h in host.items():
        if not label.startswith(part + " ") or h["void"]:
            continue
        _, r, rate, version = label.split()
        base = os.path.join(out, part, r, version, f"rate-{rate}-1")
        run = dict.fromkeys(PERCENTILES, math.inf) | {"valid": False, "cpu_us": math.nan, "h": h}
        if os.path.exists(base + ".json"):
            with open(base + ".json") as f:
                report = json.load(f)
            run["valid"] = report["valid"]
            if report["valid"]:
                run |= {p: report["latency_us"]["trade_push"][p] for p in PERCENTILES}
            requests = report["achieved_rate"] * (report["warmup_s"] + report["duration_s"])
            with open(base + ".metrics.txt") as f:
                cpu = re.search(r"^process_cpu_seconds_total (\S+)", f.read(), re.M)
            if cpu and requests:
                run["cpu_us"] = float(cpu.group(1)) / requests * 1e6
        runs[int(r), int(rate), version] = run
    return runs


def ms(us):
    return "invalid" if math.isinf(us) else f"{us / 1000:.3g}"


def spread(values):
    return f"{ms(statistics.median(values))} ({ms(min(values))} to {ms(max(values))})"


def sign(wins, losses):
    """The two-sided p of a sign test; ties are left out."""
    n = wins + losses
    return min(1.0, 2 * sum(math.comb(n, k) for k in range(max(wins, losses), n + 1)) / 2**n)


def compare(pairs, least=LEAST_PAIRS):
    """What the pairs (older, newer) say of the newer, higher being slower."""
    if len(pairs) < least:
        return f"{len(pairs)} pairs, too few"
    slower = sum(b > a for a, b in pairs)
    faster = sum(b < a for a, b in pairs)
    p = sign(slower, faster)
    ratios = [b / a for a, b in pairs if math.isfinite(a) and math.isfinite(b)]
    ratio = f"{statistics.median(ratios):.3f}" if ratios else "none"
    verdict = "no difference shown" if p >= 0.05 else "slower" if slower > faster else "faster"
    return f"median ratio {ratio}, higher in {slower} of {len(pairs)}, p {p:.3f}: {verdict}"


def latency(runs):
    print(f"== Order to trade push at 10,000 requests/s, ms: median (range) of the runs; {NEW} against {OLD}")
    rounds = sorted({r for r, _, _ in runs})
    both = [r for r in rounds if (r, 10000, OLD) in runs and (r, 10000, NEW) in runs]
    print(f"rounds run {len(rounds)}, pairs without a void run {len(both)}")
    for v in (OLD, NEW):
        rs = [runs[r, 10000, v] for r in both]
        if rs:
            print(f"{v}: valid {sum(r['valid'] for r in rs)} of {len(rs)}; " + "; ".join(f"{p.replace('_', '.')} {spread([r[p] for r in rs])}" for p in PERCENTILES))
            print(f"{v}: engine CPU per request {statistics.median(r['cpu_us'] for r in rs):.0f} us")
    for p in PERCENTILES:
        print(f"{p.replace('_', '.')}: {NEW} " + compare([(runs[r, 10000, OLD][p], runs[r, 10000, NEW][p]) for r in both]))
    print()


def sweep(runs):
    print("== By rate, 30 s a run: p50, p99 and p99.9 in ms, median (range) of the runs that are not void")
    for v in (OLD, NEW):
        highest, going = None, True
        for rate in sorted({rate for _, rate, _ in runs}):
            rs = [run for (_, at, w), run in sorted(runs.items()) if at == rate and w == v]
            if len(rs) < LEAST_RUNS:
                print(f"{v} {rate:>6}/s: {len(rs)} runs, too few")
                going = False
                continue
            carried = statistics.median(r["p99"] for r in rs) < BOUND
            going = going and carried
            highest = rate if going else highest
            busy = [statistics.median(r["h"][k] or 0 for r in rs) for k in ("engine_cpus_busy", "loadgen_cpus_busy")]
            print(f"{v} {rate:>6}/s: valid {sum(r['valid'] for r in rs)} of {len(rs)}; " + "; ".join(f"{p.replace('_', '.')} {spread([r[p] for r in rs])}" for p in ("p50", "p99", "p99_9")) + f"; CPUs busy: engine {busy[0]:.2f}, loadgen {busy[1]:.2f}" + ("; p99 under 5 ms" if carried else ""))
        print(f"{v}: highest rate with a median p99 under 5 ms: {highest or 'none of those run'}")
    print()


def core(out, host):
    """The benchmarks of the core, a run of each version a round."""
    line = re.compile(r"^(Benchmark\S+?)(?:-\d+)?\s+\d+\s+([\d.]+) ns/op")
    times = {}
    for label, h in host.items():
        if not label.startswith("core ") or h["void"]:
            continue
        r = label.split()[1]
        for v in (CORE, NEW):
            path = os.path.join(out, "core", r, v + ".txt")
            for m in filter(None, map(line.match, open(path) if os.path.exists(path) else [])):
                times.setdefault(m.group(1), {}).setdefault(r, {})[v] = float(m.group(2))
    if not times:
        return
    print(f"== The matching core, ns per command: medians; {NEW} against {CORE}")
    for name, rounds in times.items():
        both = [t for t in rounds.values() if len(t) == 2]
        if both:
            a, b = (statistics.median(t[v] for t in both) for v in (CORE, NEW))
            print(f"{name}: {a:.1f} to {b:.1f} ({1e3 / a:.2f}M to {1e3 / b:.2f}M commands/s); " + compare([(t[CORE], t[NEW]) for t in both]))
    print()


def symbols(out, host):
    """The engine without HTTP by number of symbols, a run of each version a
    round. The k-th line of a case is that of its k-th run that exited 0."""
    times = {}
    for part, v in (("engine-old", OLD), ("engine", NEW)):
        for dist in ("uniform", "zipf"):
            path = os.path.join(out, "symbols", part, dist + ".txt")
            lines = {}
            for name, ns in re.findall(r"^(Benchmark\S+?)(?:-\d+)?\s+1\s+([\d.]+) ns/op", open(path).read() if os.path.exists(path) else "", re.M):
                lines.setdefault(name, []).append(float(ns))
            for name, ns in lines.items():
                good = [label.split()[-1] for label, h in host.items() if label.startswith(f"symbols {part} {name} round ") and h["exit"] == 0 and not h["void"]]
                if len(good) != len(ns):
                    print(f"{path}: {len(ns)} lines of {name} for {len(good)} good runs; left out")
                    continue
                for r, t in zip(good, ns):
                    times.setdefault(name, {}).setdefault(r, {})[v] = t
    if not any(OLD in t for rounds in times.values() for t in rounds.values()):
        return
    print(f"== The engine without HTTP, commands/s: median (range) of the runs in pairs; {NEW} against {OLD} by the time of a run")
    for name, rounds in sorted(times.items(), key=lambda t: (t[0].partition("/dist=")[2], int(re.search(r"/S=(\d+)", t[0]).group(1)))):
        both = [t for t in rounds.values() if len(t) == 2]
        rate = {v: [PASS / t[v] * 1e9 for t in both] for v in (OLD, NEW)}
        if both:
            print(f"{name.partition('/')[2]}: " + "; ".join(f"{v} {statistics.median(x):,.0f} ({min(x):,.0f} to {max(x):,.0f})" for v, x in rate.items()) + "; " + compare([(t[OLD], t[NEW]) for t in both]))
    print()


def machine(host):
    print("== The machine during the runs, by part: runs, void, share of others (median, most), MHz (least to most), load average (least to most)")
    parts = {}
    for label, h in host.items():
        parts.setdefault(label.split()[0], []).append(h)
    for part, hs in parts.items():
        others, mhz, load = ([h[k] for h in hs] for k in ("others", "mhz", "load"))
        print(f"{part}: {len(hs)}, {sum(h['void'] for h in hs)}, {statistics.median(others):.2%}, {max(others):.2%}, {min(mhz)} to {max(mhz)}, {min(load)} to {max(load)}")


def main(out):
    global OLD, NEW, CORE
    with open(os.path.join(out, "env-1.txt")) as f:
        NEW, OLD, CORE = (re.findall(r"(\S+) is [0-9a-f]{40}\b", f.readline()) + [""])[:3]
    host = load(out)
    symbols(out, host)
    latency(e2e(out, host, "latency"))
    sweep(e2e(out, host, "sweep"))
    core(out, host)
    for path in glob.glob(os.path.join(out, "restart", "summary.txt")) + glob.glob(os.path.join(out, "harness", "summary.txt")):
        with open(path) as f:
            print(f"== {os.path.relpath(path, out)}\n{f.read()}")
    machine(host)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    main(sys.argv[1])
