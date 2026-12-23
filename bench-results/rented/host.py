"""What a rented machine gives this run, and how much of it others take (D100).

    python3 -I host.py layout            the CPUs and who gets which, as shell variables
    python3 -I host.py gate DIR SECONDS  is the machine quiet, and does its disk sync?
    python3 -I host.py run RECORD LABEL COMMAND...

The CPUs are those this process may use, at most 8. The share of others is
the time these CPUs were busy, less the CPU time of every process that can be
seen here, divided by the time they had. A container sees the busy time of
the whole machine in /proc/stat, and only its own processes in /proc.

gate prints its figures and exits 1 unless, with nothing of ours running,
others take under 2% of the CPUs in SECONDS and under 2% of a thread that
spins on each, and an fsync of 4 KiB appended to a file in DIR takes over
5 us at the median, as one that reaches a disk does, and under 10 ms, the
engine's own interval, at the 99th percentile.

run runs COMMAND, appends a line of JSON on it to RECORD, and exits as
COMMAND did, or with 75 if COMMAND exited 0 and the run is void: others took
over 10% of the CPUs (HOST_LIMIT, a share of 1), or a CPU quota stopped us.
That share holds the kernel's own work for us too: 3 to 4% of 4 CPUs in a run
at 10,000 requests/s, 6% at 25,000 fsyncs a second. The kernel counts in steps
of 10 ms, so a run is watched for a second at least.
"""

import datetime
import glob
import itertools
import json
import os
import shlex
import subprocess
import sys
import time

CPU_DIR = "/sys/devices/system/cpu"
LIMIT = 8
GATE = 0.02
VOID = float(os.environ.get("HOST_LIMIT", "0.10"))
SYNC_LEAST, SYNC_MOST = 5e-6, 10e-3
TICK = os.sysconf("SC_CLK_TCK")


def read(path, default=""):
    try:
        with open(path) as f:
            return f.read().strip()
    except OSError:
        return default


def cpu_list(text):
    """The CPUs in a kernel list such as 0-3,8."""
    out = set()
    for part in filter(None, text.split(",")):
        first, _, last = part.partition("-")
        out.update(range(int(first), int(last or first) + 1))
    return out


def places(cpus):
    """The L3 cache and the core of each CPU, each by its lowest CPU."""
    out = {}
    for c in cpus:
        cache = min(cpu_list(read(f"{CPU_DIR}/cpu{c}/cache/index3/shared_cpu_list", "0")))
        core = min(cpu_list(read(f"{CPU_DIR}/cpu{c}/topology/thread_siblings_list", str(c))))
        out[c] = (cache, core)
    return out


def split(place):
    """Who gets which of the CPUs in place. The cores with both threads ours
    come first, then the others, each kind one L3 cache after the other. The
    first half is the engine's and the second the load generator's, so no core
    has CPUs of both unless a half is an odd number. The matcher and the drainer
    of the flash1-dev harness get the first two cores that share an L3 cache or,
    if none do, the first two."""
    cores = {}
    for c in sorted(place):
        cores.setdefault(place[c], []).append(c)
    cpus = [c for p in sorted(cores, key=lambda p: (-len(cores[p]), p)) for c in cores[p]][:LIMIT]
    half = len(cpus) // 2
    heads = [c for c in cpus if c == cores[place[c]][0]]  # a CPU of each core
    pairs = list(itertools.combinations(heads, 2))
    near = [p for p in pairs if place[p[0]][0] == place[p[1]][0]]
    matcher, drainer = (near or pairs or [(cpus[0], cpus[-1])])[0]
    return {"cpus": cpus, "engine": cpus[:half], "loadgen": cpus[half:], "matcher": [matcher], "drainer": [drainer], "caches": "one" if near else "two"}


def layout():
    return split(places(os.sched_getaffinity(0)))


def siblings(cpus):
    """The CPUs that share a core with one of cpus and are not ours."""
    out = set()
    for c in cpus:
        out |= cpu_list(read(f"{CPU_DIR}/cpu{c}/topology/thread_siblings_list"))
    return sorted(out - set(cpus))


def idle_and_steal():
    """Per CPU, the seconds it has been idle and those the host took."""
    out = {}
    for line in read("/proc/stat").splitlines():
        name, *ticks = line.split()
        if name.startswith("cpu") and name != "cpu":
            t = [int(x) / TICK for x in ticks]
            out[int(name[3:])] = (t[3] + t[4], t[7])
    return out


def ours():
    """The CPU seconds of every process here, with the children each has
    waited for."""
    total = 0
    for path in glob.glob("/proc/[0-9]*/stat"):
        fields = read(path).rpartition(")")[2].split()
        total += sum(int(x) for x in fields[11:15])
    return total / TICK


def throttled():
    """How often a CPU quota has stopped us (cgroup v2, then v1)."""
    for path in ("/sys/fs/cgroup/cpu.stat", "/sys/fs/cgroup/cpu/cpu.stat"):
        for line in read(path).splitlines():
            if line.startswith("nr_throttled "):
                return int(line.split()[1])
    return 0


def mhz(cpus):
    khz = [int(read(f"{CPU_DIR}/cpu{c}/cpufreq/scaling_cur_freq", "0")) for c in cpus]
    return round(sum(khz) / len(khz) / 1000)


class Window:
    """What happened on the machine since it was made."""

    def __init__(self, lay):
        self.lay = lay
        self.at, self.idle, self.ours, self.throttled = time.monotonic(), idle_and_steal(), ours(), throttled()

    def close(self):
        took = time.monotonic() - self.at
        idle, own = idle_and_steal(), ours() - self.ours

        def busy(cpus):
            """CPUs' worth of busy time, None for none of them."""
            return round(len(cpus) - sum(idle[c][0] - self.idle[c][0] for c in cpus) / took, 3) if cpus else None

        cpus = self.lay["cpus"]
        return {
            "seconds": round(took, 1),
            "others": round((busy(cpus) - own / took) / len(cpus), 4),
            "engine_cpus_busy": busy(self.lay["engine"]),
            "loadgen_cpus_busy": busy(self.lay["loadgen"]),
            "sibling_cpus_busy": busy([c for c in siblings(cpus) if c in idle]),
            "steal": round(sum(idle[c][1] - self.idle[c][1] for c in cpus) / took / len(cpus), 4),
            "throttled": throttled() - self.throttled,
            "mhz": mhz(cpus),
            "load": float(read("/proc/loadavg", "0").split()[0]),
        }


SPIN = """
import os, sys, time
os.sched_setaffinity(0, {int(sys.argv[1])})
end = time.perf_counter() + float(sys.argv[2])
last, lost, turns = time.perf_counter(), 0.0, 0
while last < end:
    now = time.perf_counter()
    if now - last > 50e-6:
        lost += now - last
    last, turns = now, turns + 1
print(lost / float(sys.argv[2]), turns / float(sys.argv[2]) / 1e6)
"""


def spin(cpus, seconds):
    """A thread spins on every CPU at once: per CPU, the share of the time it
    was held up for over 50 us, and its turns in millions a second."""
    runs = [subprocess.Popen([sys.executable, "-I", "-c", SPIN, str(c), str(seconds)], stdout=subprocess.PIPE, text=True) for c in cpus]
    return [tuple(float(x) for x in r.communicate()[0].split()) for r in runs]


def fsyncs(directory, count=1000):
    path = os.path.join(directory, "fsync-probe")
    took = []
    with open(path, "wb", buffering=0) as f:
        for _ in range(count):
            f.write(bytes(4096))
            start = time.perf_counter()
            os.fsync(f.fileno())
            took.append(time.perf_counter() - start)
    os.remove(path)
    took.sort()
    return took[count // 2 - 1], took[count * 99 // 100 - 1], took[-1]


def gate(directory, seconds):
    lay = layout()
    window = Window(lay)
    time.sleep(seconds)
    w = window.close()
    held = spin(lay["cpus"], 3)
    p50, p99, most = fsyncs(directory)
    print(f"others over {w['seconds']} s: {w['others']:.2%} of {len(lay['cpus'])} CPUs; on the other threads of our cores: {w['sibling_cpus_busy']} CPUs busy")
    print("spinning thread held up, by CPU: " + ", ".join(f"{c}: {lost:.2%}" for c, (lost, _) in zip(lay["cpus"], held)))
    print("turns of it in millions a second: " + ", ".join(f"{turns:.2f}" for _, turns in held))
    print(f"fsync of 4 KiB: p50 {p50 * 1e6:.0f} us, p99 {p99 * 1e6:.0f} us, most {most * 1e6:.0f} us")
    print(f"load average of the whole machine {w['load']}, MHz {w['mhz']}, steal {w['steal']:.2%}")
    failed = []
    if w["others"] >= GATE:
        failed.append(f"others take {GATE:.0%} of the CPUs or more")
    if sum(lost for lost, _ in held) / len(held) >= GATE:
        failed.append(f"a spinning thread is held up {GATE:.0%} of the time or more")
    if p50 <= SYNC_LEAST:
        failed.append("an fsync does not reach a disk")
    if p99 >= SYNC_MOST:
        failed.append("an fsync takes as long as the engine's interval of 10 ms, or longer")
    print("gate: " + ("fail: " + "; ".join(failed) if failed else "pass"), flush=True)
    return 1 if failed else 0


def run(record, label, command):
    window = Window(layout())
    start = datetime.datetime.now(datetime.timezone.utc)
    code = subprocess.call(command)
    seconds = time.monotonic() - window.at
    time.sleep(max(0, 1 - seconds))
    w = window.close() | {"seconds": round(seconds, 1)}
    void = w["others"] > VOID or w["throttled"] > 0
    with open(record, "a") as f:
        f.write(json.dumps({"label": label, "start": start.isoformat(timespec="seconds"), "exit": code, "void": void} | w) + "\n")
    return code or (75 if void else 0)


def main(args):
    if args == ["layout"]:
        lay = layout()
        for name in ("cpus", "engine", "loadgen", "matcher", "drainer"):
            print(f"{name}={shlex.quote(','.join(map(str, lay[name])))}")
        print("caches=" + lay["caches"])
        print("place=" + shlex.quote(" ".join(f"{c}:L3-{cache}:core-{core}" for c, (cache, core) in places(lay["cpus"]).items())))
        print("outside=" + shlex.quote(",".join(map(str, siblings(lay["cpus"])))))
        return 0
    if args[:1] == ["gate"] and len(args) == 3:
        return gate(args[1], float(args[2]))
    if args[:1] == ["run"] and len(args) > 3:
        return run(args[1], args[2], args[3:])
    raise SystemExit(__doc__)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
