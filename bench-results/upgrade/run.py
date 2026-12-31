#!/usr/bin/env python3
"""run.py NAME=ENGINE...: which version opens the data directory of which.

The engines stand from the oldest version to the newest. Each fills
directories with orders of three accounts on three symbols, which trade with
themselves too: with amends and stop orders if it knows them, and once more
without stop orders. It is stopped or killed. Then every engine starts on a
copy of each directory:

- One that ends must have changed no file. The line has its last words.
- One that starts must give every book, trade, order and list as the first did,
  and the positions that the trades make. For an account that traded before the
  engine told positions, the difference is found once, as docs/API.md says.
  Then it is killed and started again, with more orders before that or
  without, and all of this must hold once more. Each time the first engine
  tries the directory too, and in the end every later one does.

Every line ends with ok, or with what is wrong, and then so does the program.
"""
import atexit
import base64
import json
import os
import pathlib
import random
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

ADDR, OPS = "127.0.0.1:18080", "127.0.0.1:18081"
SYMBOLS, ACCOUNTS = ["AAA", "BBB", "CCC"], ["1", "2", "3"]


class Engine:
    """A version of the engine on a data directory."""

    def __init__(self, name, path, home, data):
        self.name, self.home = name, home
        self.log = open(home / "log", "wb+")
        # Small segments, so that most of the directory is a snapshot.
        self.p = subprocess.Popen([path, f"-data={data}", f"-keys={home}/keys", "-symbols=" + ",".join(SYMBOLS), "-allow-self-trade",
                                   "-segment-size=4000", f"-addr={ADDR}", f"-operator-addr={OPS}"], stdout=self.log, stderr=self.log)
        atexit.register(self.p.kill)  # if this program fails
        while self.p.poll() is None:
            try:
                if self.ask("GET", "/healthz")[0] == 200:
                    return
            except OSError:
                time.sleep(0.02)
        self.log.seek(0)
        self.words = self.log.read().decode().strip().splitlines()[-1].replace(f"{data}/", "")

    def runs(self):
        return self.p.poll() is None

    def end(self, how):
        self.p.send_signal(how)
        self.p.wait()

    def ask(self, method, path, body=None, account="1", addr=ADDR):
        key = (self.home / f"{account}.key").read_text().strip()
        r = urllib.request.Request(f"http://{addr}{path}", method=method, data=None if body is None else json.dumps(body).encode(),
                                   headers={"Authorization": f"Bearer {key}"})
        try:
            with urllib.request.urlopen(r) as a:
                return a.status, json.load(a)
        except urllib.error.HTTPError as e:
            return e.code, json.load(e)

    def positions(self, account):
        """What a stream that begins now says, None before v0.5.0."""
        with socket.create_connection(ADDR.split(":")) as s:
            f = s.makefile("rb")
            key = (self.home / f"{account}.key").read_text().strip()
            s.sendall((f"GET /v1/stream HTTP/1.1\r\nHost: {ADDR}\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"
                       f"Sec-WebSocket-Key: {base64.b64encode(os.urandom(16)).decode()}\r\nAuthorization: Bearer {key}\r\n\r\n").encode())
            while f.readline().strip():
                pass
            data = b'{"op":"subscribe","channels":["orders"]}'
            s.sendall(bytes([0x81, 0x80 | len(data)]) + bytes(4) + data)  # masked with zeros
            while True:
                op, n = f.read(2)
                n = {126: lambda: struct.unpack(">H", f.read(2))[0], 127: lambda: struct.unpack(">Q", f.read(8))[0]}.get(n, lambda: n)()
                data = f.read(n)
                if op == 0x81:
                    m = json.loads(data)
                    return m["positions"] if m["type"] == "subscribed" and "positions" in m else None


def trade(e, r, n, amends, stops, sent):
    """Sends n random requests. sent has the account of each order by its ID."""
    for _ in range(n):
        a, symbol, k = r.choice(ACCOUNTS), r.choice(SYMBOLS), r.random()
        if k < 0.7 or not sent:
            side = r.choice(["buy", "sell"])
            o = {"symbol": symbol, "side": side, "type": "limit", "price": r.randint(97, 103), "qty": r.randint(1, 9)}
            if r.random() < 0.5:
                o["client_id"] = f"c-{r.getrandbits(48):x}"
            if amends and r.random() < 0.1:
                o["tif"] = "post_only"
            elif stops and r.random() < 0.4:
                o["stop_price"] = r.randint(100, 104) if side == "buy" else r.randint(96, 100)
                if r.random() < 0.4:
                    o["type"] = "market"
                    del o["price"]
            code, got = e.ask("POST", "/v1/orders", o, a)
            assert code == 200, got
            sent[got["order"]["order_id"]] = a
            continue
        i = r.choice(list(sent)[-60:])
        if k < 0.85:
            e.ask("DELETE", f"/v1/orders/{i}", account=sent[i])
        elif amends:
            _, o = e.ask("GET", f"/v1/orders/{i}", account=sent[i])
            change = {"price": r.randint(97, 103), "qty": r.randint(1, 12), "amend": o["amends"] + 1}
            if o["status"] == "parked":
                change["stop_price"] = o["stop_price"]
                if o["type"] == "market":
                    del change["price"]
            e.ask("PATCH", f"/v1/orders/{i}", change, sent[i])


def look(e, sent):
    """All that the engine says."""
    said = {"orders": {i: e.ask("GET", f"/v1/orders/{i}", account=a) for i, a in sent.items()}}
    for a in ACCOUNTS:
        said["open", a] = [o["order_id"] for o in e.ask("GET", "/v1/orders?limit=1000", account=a)[1]["orders"]]
    for s in SYMBOLS:
        said["book", s] = e.ask("GET", f"/v1/books/{s}?depth=1000")
        said["trades", s] = []
        while page := e.ask("GET", f"/v1/operator/trades/{s}?after={len(said['trades', s])}&limit=1000", account="operator", addr=OPS)[1]["trades"]:
            said["trades", s] += page
    return said


def differ(was, now):
    """The first thing that now says otherwise, without fields that the older of the two versions did not have."""
    for what in was:
        old, new = was[what], now[what]
        if what == "orders":
            for i in old:
                a, b = old[i][1], new[i][1]
                if old[i][0] != new[i][0] or any(a[k] != b[k] for k in a.keys() & b.keys()):
                    return f"order {i} was {a} and is {b}"
        elif old != new:
            return f"{what} was {old} and is {new}"[:300]
    return None


def made(said):
    """The position of each account on each symbol by the trades."""
    p = {(a, s): 0 for a in ACCOUNTS for s in SYMBOLS}
    for s in SYMBOLS:
        for t in said["trades", s]:
            qty = t["qty"] if t["taker_side"] == "buy" else -t["qty"]
            p[str(t["taker_account"]), s] += qty
            p[str(t["maker_account"]), s] -= qty
    return p


def told(e):
    by = {a: e.positions(a) for a in ACCOUNTS}
    if None in by.values():
        return None
    return {(a, s): by[a].get(s, 0) for a in ACCOUNTS for s in SYMBOLS}


def files(d):
    return {f.name: f.read_bytes() for f in d.iterdir() if f.name != "LOCK"}


def snapshot_versions(d):
    return sorted({struct.unpack("<H", f.read_bytes()[8:10])[0] for f in d.glob("*.snap")})


def ends(what, e, data, was):
    """Writes the line of an engine that did not start."""
    print(f"{what}: refused, {'ok' if files(data) == was else 'BUT IT CHANGED A FILE'}: {e.words}", flush=True)
    return files(data) == was


def try_one(engines, first, stops, seed, home):
    """One directory of engine first, and every engine on it."""
    r, names, fine = random.Random(seed), list(engines), True
    amends = names.index(first) >= 1
    data, sent = home / "first", {}
    e = Engine(first, engines[first], home, data)
    trade(e, r, 600, amends, stops, sent)
    was = look(e, sent)
    parked = sum(o["status"] == "parked" for _, o in was["orders"].values())
    now = told(e)
    if now is not None and now != made(was):
        raise SystemExit(f"{first} tells {now}, and its trades make {made(was)}")
    how = r.choice([signal.SIGTERM, signal.SIGKILL])
    e.end(how)
    title = f"{first} {'with' if stops else 'without'} stops ({sum(len(was['trades', s]) for s in SYMBOLS)} trades, {parked} parked, snapshots {snapshot_versions(data)}, {how.name})"
    for second in names:
        copy = home / second
        shutil.copytree(data, copy)
        e = Engine(second, engines[second], home, copy)
        if not e.runs():
            fine &= ends(f"{title} -> {second}", e, copy, files(data))
            continue
        wrong, now = differ(was, look(e, sent)), told(e)
        before = {}  # what each account traded before the engine counted
        if now is not None:
            before = {k: v - now[k] for k, v in made(was).items()}
            if any(before.values()) and names.index(first) >= 1:
                wrong = wrong or f"it tells {now}, and the trades make {made(was)}"
        more, newer = dict(sent), names.index(second) >= 2
        for n in 0, 300, 300:
            trade(e, r, n, now is not None, newer, more)
            then = look(e, more)
            e.end(signal.SIGKILL)
            if second != first:  # the first engine on what the second has written
                title2, here = f"  back to {first} after {second}, snapshots {snapshot_versions(copy)}", files(copy)
                old = Engine(first, engines[first], home, copy)
                if old.runs():
                    back = differ(then, look(old, more))
                    if now is not None and told(old) != {k: v - before[k] for k, v in made(then).items()}:
                        back = back or f"it tells {told(old)}, and the trades make {made(then)}"
                    print(f"{title2}: opened, {'WRONG: ' + back if back else 'ok'}", flush=True)
                    fine &= not back
                    old.end(signal.SIGTERM)
                else:
                    fine &= ends(title2, old, copy, here)
            e = Engine(second, engines[second], home, copy)
            wrong = wrong or differ(then, look(e, more))
            if now is not None and told(e) != {k: v - before[k] for k, v in made(then).items()}:
                wrong = wrong or f"after a restart it tells {told(e)}, and the trades make {made(then)} with the difference {before}"
        e.end(signal.SIGTERM)
        for third in names[names.index(second) + 1:]:
            shutil.copytree(copy, home / "then")
            e = Engine(third, engines[third], home, home / "then")
            wrong = wrong or differ(then, look(e, more))
            if now is not None and told(e) != {k: v - before[k] for k, v in made(then).items()}:
                wrong = wrong or f"{third} after it tells {told(e)}, and the trades make {made(then)} with the difference {before}"
            e.end(signal.SIGTERM)
            shutil.rmtree(home / "then")
        fine &= not wrong
        print(f"{title} -> {second}: opened, {'WRONG: ' + wrong if wrong else 'ok'}; snapshots {snapshot_versions(copy)} at the end"
              + (f"; traded before it counted: {sum(v != 0 for v in before.values())} of 9 positions" if any(before.values()) else ""), flush=True)
    return fine


def main():
    engines, fine = dict(a.split("=", 1) for a in sys.argv[1:]), True
    for seed in range(1, 4):
        for i, first in enumerate(engines):
            for stops in [False, True] if i >= 2 else [False]:
                with tempfile.TemporaryDirectory() as tmp:
                    home = pathlib.Path(tmp)
                    for a in [*ACCOUNTS, "operator"]:
                        subprocess.run([engines[first], "keygen", f"-keys={home}/keys", a, f"{home}/{a}.key"], check=True, stdout=subprocess.DEVNULL)
                    fine &= try_one(engines, first, stops, seed * 100 + 10 * i + stops, home)
    print("all ok" if fine else "NOT ALL OK")
    sys.exit(not fine)


main()
