"""Records, once a second, how busy each logical processor of this Windows
machine is and at what share of its nominal frequency it runs, so that a
latency run inside WSL2 can be set against where the host ran its load and
how fast (D053). A vCPU of WSL2 runs on whichever processor the host gives
it, so this is the only side that sees the efficiency class. Runs on Windows.

  python scripts/hostcpu.py cores > CORES.txt
  python scripts/hostcpu.py record SECONDS OUT.csv
  python scripts/hostcpu.py runs CORES.txt OUT.csv RUNS

cores prints each logical processor with its core and efficiency class (a
higher class is a faster core), from GetSystemCpuSetInformation. record
samples typeperf's "% Processor Time" (busy) and "% Processor Performance"
(perf) of each processor and of the machine for SECONDS seconds, and writes
them with UTC times and without the machine name that typeperf puts in each
column. RUNS is the runs.txt of scripts/e2e.sh or the runs.jsonl of
bench-results/laptop-matrix; for each run, warmup included, runs prints the
mean busy and perf of the processors of each efficiency class and the
machine's mean busy.
"""

import csv
import ctypes
import json
import os
import re
import statistics
import struct
import subprocess
import sys
from datetime import datetime, timezone

COUNTERS = [r"\Processor Information(*)\% Processor Time", r"\Processor Information(*)\% Processor Performance"]
COLUMN = re.compile(r"Processor Information\(([^)]*)\)\\% Processor (Time|Performance)$")


def cores():
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    size = ctypes.c_ulong()
    kernel32.GetSystemCpuSetInformation(None, 0, ctypes.byref(size), None, 0)
    buf = ctypes.create_string_buffer(size.value)
    if not kernel32.GetSystemCpuSetInformation(buf, size, ctypes.byref(size), None, 0):
        raise ctypes.WinError(ctypes.get_last_error())
    # SYSTEM_CPU_SET_INFORMATION: Size and Type, then the CpuSet member, whose
    # LogicalProcessorIndex, CoreIndex, LastLevelCacheIndex, NumaNodeIndex and
    # EfficiencyClass are the five bytes at offset 14.
    print("processor core efficiency_class")
    off = 0
    while off < size.value:
        (entry,) = struct.unpack_from("<I", buf, off)
        processor, core, _, _, efficiency = struct.unpack_from("<5B", buf, off + 14)
        print(processor, core, efficiency)
        off += entry


def column_name(header):
    m = COLUMN.search(header)
    if m is None:
        raise SystemExit(f"hostcpu: typeperf column {header!r} is not a processor counter")
    instance, kind = m.groups()
    prefix = "busy" if kind == "Time" else "perf"
    if instance == "_Total":
        return f"{prefix}_total"
    if instance.endswith(",_Total"):
        return None  # the group's total, the machine's on a machine with one group
    return f"{prefix}_{instance.split(',')[1]}"


def utc(local):
    t = datetime.strptime(local, "%m/%d/%Y %H:%M:%S.%f").astimezone(timezone.utc)
    return t.strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


def record(seconds, out):
    cmd = ["typeperf", *COUNTERS, "-si", "1", "-sc", str(seconds)]
    with subprocess.Popen(cmd, stdout=subprocess.PIPE, text=True) as p, open(out, "w", newline="") as f:
        w = csv.writer(f)
        keep = width = None
        # Only the header and the samples have a field per counter; typeperf
        # also prints a blank line and two lines as it exits.
        for row in csv.reader(p.stdout):
            if row and row[0].startswith("(PDH-CSV"):
                names = [column_name(h) for h in row[1:]]
                keep = [i for i, n in enumerate(names, 1) if n is not None]
                width = len(row)
                w.writerow(["utc"] + [names[i - 1] for i in keep])
            elif width is not None and len(row) == width:
                w.writerow([utc(row[0])] + [row[i] for i in keep])
            f.flush()
    if p.returncode != 0:
        raise SystemExit(f"hostcpu: typeperf exited with {p.returncode}")


def parse_utc(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00"))


def read_runs(path):
    if path.endswith(".jsonl"):
        for line in open(path):
            r = json.loads(line)
            name = os.path.splitext(os.path.basename(r["report"]))[0] or f'{r["seq"]:02d}-{r["config"]}'
            yield name, parse_utc(r["started"]), parse_utc(r["ended"])
    else:
        for line in open(path):
            name, start, end = line.split()
            yield name, parse_utc(start), parse_utc(end)


def runs(cores_path, csv_path, runs_path):
    lines = open(cores_path).read().split("\n")
    efficiency = {int(p): int(e) for p, _, e in (line.split() for line in lines[1:] if line)}
    classes = sorted(set(efficiency.values()), reverse=True)
    samples = [(parse_utc(r["utc"]), r) for r in csv.DictReader(open(csv_path))]
    print("run samples " + " ".join(f"busy_class{c} perf_class{c}" for c in classes) + " busy_total")
    for name, start, end in read_runs(runs_path):
        rows = [r for t, r in samples if start <= t <= end]
        if not rows:
            print(name, 0)
            continue
        cells = []
        for c in classes:
            procs = [p for p, e in efficiency.items() if e == c]
            for kind in ("busy", "perf"):
                cells.append(statistics.fmean(float(r[f"{kind}_{p}"]) for r in rows for p in procs))
        cells.append(statistics.fmean(float(r["busy_total"]) for r in rows))
        print(name, len(rows), " ".join(f"{v:.1f}" for v in cells))


def main(args):
    if args[:1] == ["cores"] and len(args) == 1:
        cores()
    elif args[:1] == ["record"] and len(args) == 3:
        record(int(args[1]), args[2])
    elif args[:1] == ["runs"] and len(args) == 4:
        runs(*args[1:])
    else:
        raise SystemExit(__doc__)


if __name__ == "__main__":
    main(sys.argv[1:])
