#!/usr/bin/env python3
"""summary.py RAW...: the median of each case over its runs, with the smallest
and the largest of its commands a second, as Markdown."""
import json, statistics, sys

VARIANT = {"own": "own", "shared": "one log", "syncfs": "syncfs"}


def key(r):
    v = VARIANT[r["log"]]
    b = r["bin"]
    if b == "final":
        v = "the code of D110"
    kind, _, n = b.partition("-")
    if kind in ("shards", "beat"):
        logs = {"own": n + " logs", "shared": "one log"}[r["log"]]
        v = n + " goroutines, " + logs + (" on a beat" if kind == "beat" else "")
    if kind == "round":
        v = "in rounds, %s fsyncs at once" % n.rstrip("w") + (", written ahead" if n.endswith("w") else "")
    if b == "delay":
        v += ", delayed"
    if r["places"]:
        v += ", %d places" % r["places"]
    if r["procs"] != 4:
        v += ", GOMAXPROCS %d" % r["procs"]
    load = "every batch" if r["sync"] == "-1ns" else "%g/s" % r["rate"] if r["rate"] else "one at a time" if r["window"] == 1 else "saturated"
    return (load + (", Zipf" if r["zipf"] else ""), r["label"], r["symbols"], v)


def num(x):
    return "{:,.0f}".format(x) if x >= 100 else "%.3g" % x


rows, failed = {}, 0
for f in sys.argv[1:]:
    for line in open(f):
        r = json.loads(line)
        if "failed" in r:
            failed += 1
            continue
        rows.setdefault(key(r), []).append(r)
cols = [("commands per fsync", "cmds_fsync", 1), ("fsyncs/s", "fsyncs_s", 1), ("fsync p50, ms", "fsync_p50_us", 1e3), ("fsyncs running", None, 1),
        ("write mean, ms", "write_mean_us", 1e3), ("answer p50, ms", "ans_p50_us", 1e3), ("answer p99, ms", "ans_p99_us", 1e3),
        ("off disk p50, ms", "lag_p50_us", 1e3), ("off disk p99, ms", "lag_p99_us", 1e3), ("off disk most, ms", "lag_max_us", 1e3),
        ("CPUs", "cpus", 1), ("CPU per command, µs", "cpu", 1), ("open files", "open_files", 1), ("threads", "threads", 1)]
last = None
for k in sorted(rows, key=lambda k: (k[0], ["ext4", "nojournal", "tmpfs"].index(k[1]) if k[1] in ("ext4", "nojournal", "tmpfs") else 9, k[2], k[3])):
    if k[:2] != last:
        last = k[:2]
        print("\n### %s, %s\n" % last)
        print("| symbols | log | runs | commands/s | least to most | " + " | ".join(c[0] for c in cols) + " |")
        print("|" + "---|" * (len(cols) + 5))
    rs = rows[k]
    med = lambda f: statistics.median(f(r) for r in rs)
    out = []
    for name, field, div in cols:
        if name == "fsyncs running":
            out.append(num(med(lambda r: r["fsync_sum_s"] / r["s"])))
        elif field == "cpu":
            out.append(num(med(lambda r: (r["cpu_user_s"] + r["cpu_sys_s"]) / r["cmds"] * 1e6)))
        else:
            out.append(num(med(lambda r: r[field] / div)))
    c = [r["cmds_s"] for r in rs]
    print("| %s | %s | %d | %s | %s to %s | %s |" % (num(k[2]) if k[2] > 99 else k[2], k[3], len(rs), num(statistics.median(c)), num(min(c)), num(max(c)), " | ".join(out)))
if failed:
    print("\n%d runs failed." % failed)
