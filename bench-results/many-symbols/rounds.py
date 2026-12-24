#!/usr/bin/env python3
"""rounds.py RAW FIRST LAST VARIANT...: rounds FIRST to LAST of every case, each
run a process of its own, one after another. A variant is probe (v0.3.0) or
round-N, round-Nw. Within a case the variants take turns, and the order shifts
by one each round. In place of the cases of the README, CASES=threshold runs
200, 300 and 500 symbols, and CASES=short 1 and 1,000 with fewer commands.
ONLY=1,100 runs those of these symbols. WRITER=1 has dd rewrite a file of 2 GB
in DIR during every run, as fast as it can."""
import json, os, signal, subprocess, sys, time
BIN, DIR = os.environ["BIN"], os.environ["DIR"]  # the test binaries, and a directory on the disk
raw, first, last, variants = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4:]
PACED = "-probe-rate 20000 -probe-cmds 100000"
CASES = [(1, ""), (1, PACED), (100, ""), (100, PACED), (100, PACED + " -probe-zipf"),
         (1000, ""), (1000, PACED), (1000, PACED + " -probe-zipf"),
         (9950, "-probe-cmds 262144"), (9950, PACED), (9950, PACED + " -probe-zipf")]
if os.environ.get("CASES") == "threshold":  # of D110
    CASES = [(n, f) for n in (200, 300, 500) for f in ("", PACED, PACED + " -probe-zipf")]
if os.environ.get("CASES") == "short":
    CASES = [(1, ""), (1, PACED), (1000, "-probe-cmds 262144"), (1000, PACED)]
only = os.environ.get("ONLY")
DD = "while :; do dd if=/dev/zero of=%s/other bs=1M count=2048 conv=notrunc status=none; done" % DIR
for rnd in range(first, last + 1):
    for n, flags in CASES:
        if only and str(n) not in only.split(","):
            continue
        k = rnd % len(variants)
        for v in variants[k:] + variants[:k]:
            b, _, shards = v.partition("-")
            if n == 1 and shards.endswith("w"):
                continue  # one log at a time is never written ahead
            os.sync()
            env = dict(os.environ, SHARDS=shards, TMPDIR=DIR)
            writer = None
            if os.environ.get("WRITER"):
                writer = subprocess.Popen(["bash", "-c", DD], start_new_session=True)
                time.sleep(2)
            p = subprocess.run([BIN + "/" + b, "-test.run", "^TestProbe$", "-test.timeout", "280s", "-probe-label", "ext4",
                                "-probe-symbols", str(n)] + flags.split(), env=env, capture_output=True, text=True)
            if writer:
                os.killpg(writer.pid, signal.SIGKILL)
                writer.wait()
                os.remove(DIR + "/other")
            line = next((l[6:] for l in p.stdout.splitlines() if l.startswith("PROBE ")), None)
            r = json.loads(line) if line else {"failed": p.returncode, "out": (p.stdout + p.stderr)[-1500:], "symbols": n, "flags": flags}
            r.update(bin=v, round=rnd)
            with open(raw, "a") as f:
                f.write(json.dumps(r) + "\n")
print("done")
