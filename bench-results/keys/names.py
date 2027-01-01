#!/usr/bin/env python3
"""Usage: bench-results/keys/names.py OUT [ROUNDS]

On Linux, from a clone of this repository with its history: how long the
operator waits for the answer to a reload of the keys that names the accounts
with orders and no key (D162, "now", the commit checked out), and for that of
d1ed6dd, which reads no symbol ("before"). Each account has one order open on
each symbol, all but the last one have a key, and the file does not change. Two
engines run on copies of one directory and are asked in turns. It takes about a
minute.
"""
import hashlib
import http.client
import json
import os
import pathlib
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time

BEFORE = "d1ed6dd476d0f2f7e85ff982ced48162eb1e36af"
CASES = [(1, 20), (100, 20), (1000, 20), (1, 10000)]  # symbols, accounts
PORT = 18200

out, rounds = pathlib.Path(sys.argv[1]).resolve(), int(sys.argv[2]) if len(sys.argv) > 2 else 40
os.chdir(pathlib.Path(__file__).parent)
tmp = pathlib.Path(tempfile.mkdtemp())


def sh(*args, cwd=None):
    return subprocess.run(args, cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()


def key(account):
    return hashlib.sha256(b"names %d" % account).hexdigest()


def line(holder, account):
    return f"{holder} {hashlib.sha256(bytes.fromhex(key(account))).hexdigest()}\n"


def ask(conn, who, path, body=None):
    conn.request("POST", path, body, {"Authorization": "Bearer " + key(who)})
    answer = conn.getresponse()
    text = answer.read()
    assert answer.status == 200, text
    return json.loads(text)


class Engine:
    def __init__(self, name, home, port, symbols):
        self.port = port
        with open(home / "log", "a") as log:
            self.process = subprocess.Popen(
                [tmp / name, "-keys", home / "keys", "-data", home / "data", "-symbols", ",".join(f"S{i}" for i in range(symbols)),
                 "-addr", f"127.0.0.1:{port}", "-operator-addr", f"127.0.0.1:{port + 1}"], stdout=subprocess.PIPE, stderr=log, text=True)
        while not self.process.stdout.readline().startswith("operator listening"):
            assert self.process.poll() is None, (home / "log").read_text()
        self.operator = http.client.HTTPConnection("127.0.0.1", port + 1)

    def reload(self):
        start = time.perf_counter()
        answer = ask(self.operator, 0, "/v1/operator/reload-keys")
        return 1000 * (time.perf_counter() - start), answer["accounts_without_key"]

    def stop(self):
        self.process.terminate()
        self.process.wait()


def fill(port, symbols, accounts, worker):
    conn = http.client.HTTPConnection("127.0.0.1", port)
    for i in range(worker, symbols * accounts, 4):
        ask(conn, 1 + i // symbols, "/v1/orders", json.dumps({"symbol": f"S{i % symbols}", "side": "buy", "type": "limit", "price": 1, "qty": 1}))


def case(symbols, accounts):
    home = {name: tmp / f"{symbols}-{accounts}-{name}" for name in ("before", "now")}
    lines = line("operator", 0) + "".join(line(a, a) for a in range(1, accounts + 1))
    home["before"].mkdir()
    (home["before"] / "keys").write_text(lines)
    first = Engine("before", home["before"], PORT, symbols)
    workers = [threading.Thread(target=fill, args=(PORT, symbols, accounts, w)) for w in range(4)]
    for w in workers:
        w.start()
    for w in workers:
        w.join()
    first.stop()
    (home["before"] / "keys").write_text(lines[:lines[:-1].rindex("\n") + 1])
    shutil.copytree(home["before"], home["now"])
    engines = {name: Engine(name, home[name], PORT + 2 * i, symbols) for i, name in enumerate(home)}
    took = {name: [] for name in home}
    for r in range(rounds + 1):  # round 0 does not count
        for name in sorted(home, reverse=r % 2 == 1):
            ms, named = engines[name].reload()
            assert named == ([accounts] if name == "now" else []), named
            if r > 0:
                took[name].append(ms)
    for e in engines.values():
        e.stop()
    more = [n - b for n, b in zip(took["now"], took["before"])]
    ratio = [n / b for n, b in zip(took["now"], took["before"])]
    for name in home:
        print(f"{symbols} symbols, {accounts} accounts: {name} {statistics.median(took[name]):.2f} ms ({min(took[name]):.2f} to {max(took[name]):.2f})", file=report)
    print(f"{symbols} symbols, {accounts} accounts: now takes {statistics.median(more):.2f} ms more ({min(more):.2f} to {max(more):.2f}), ratio {statistics.median(ratio):.2f} ({min(ratio):.2f} to {max(ratio):.2f})", file=report, flush=True)


try:
    sh("git", "worktree", "add", "--quiet", "--detach", str(tmp / "src"), BEFORE)
    sh("go", "build", "-o", str(tmp / "before"), "./cmd/engine", cwd=tmp / "src")
    sh("go", "build", "-o", str(tmp / "now"), "../../cmd/engine")
    with open(out, "w") as report:
        print(f"commit: {sh('git', 'rev-parse', 'HEAD')}, {sh('uname', '-srm')}, {os.cpu_count()} logical CPUs, {rounds} rounds in turns, median and range", file=report)
        for c in CASES:
            case(*c)
finally:
    subprocess.run(["git", "worktree", "remove", "--force", str(tmp / "src")], check=False)
    shutil.rmtree(tmp)
