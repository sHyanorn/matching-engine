#!/usr/bin/env python3
"""run.py ENGINE STATE...: what open orders take in the memory of the program.

Starts ENGINE with its defaults and one symbol, sends orders on 2,000 prices
that rest, or with the STATE parked as many stop orders on 2,000 stop prices,
and then IOC orders that trade nothing until the next snapshot is written. STATE
is open or parked, one after the other in each round. For each number of orders
it prints
  heap  the bytes in use after a collection, less those of an empty engine
  rest  the resident memory once the engine has given back what it can
  peak  the most that it was from then to the end of the snapshot
"""
import pathlib
import re
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request

ADDR, PPROF, CONNS, BATCH = ("127.0.0.1", 18080), 18081, 8, 100


def heap():
    with urllib.request.urlopen(f"http://127.0.0.1:{PPROF}/debug/pprof/heap?gc=1&debug=1") as r:
        return int(re.search(rb"# HeapAlloc = (\d+)", r.read())[1])


def memory(pid, field):
    return int(re.search(rf"{field}:\s+(\d+) kB", pathlib.Path(f"/proc/{pid}/status").read_text())[1]) * 1024


def send(key, orders, state):
    """Sends the bodies of orders over CONNS connections, BATCH at a time."""

    def one(i):
        with socket.create_connection(ADDR) as s:
            for at in range(i * BATCH, len(orders), CONNS * BATCH):
                part = orders[at : at + BATCH]
                s.sendall(b"".join(b"POST /v1/orders HTTP/1.1\r\nHost: e\r\nAuthorization: Bearer %b\r\nContent-Length: %d\r\n\r\n%b" % (key, len(b), b) for b in part))
                got = b""
                while got.count(b'"status":"' + state) < len(part):
                    data = s.recv(1 << 20)
                    if not data or b'"error"' in data:
                        raise SystemExit(f"the engine answered {data[:300]}")
                    got += data
                done[i] += len(part)

    done = [0] * CONNS
    threads = [threading.Thread(target=one, args=(i,)) for i in range(CONNS)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    if sum(done) != len(orders):
        raise SystemExit("not every order was answered")


def rest(first, n, named, parked):
    for i in range(first, first + n):
        side, price = (b"buy", 10_000 - i // 2 % 1000) if i % 2 else (b"sell", 10_001 + i // 2 % 1000)
        name = b',"client_id":"order-%010d"' % i if named else b""
        if parked:  # a buy waits above, and a sell below
            name += b',"stop_price":%d' % (20_000 - price)
        yield b'{"symbol":"ACME","side":"%b","type":"limit","price":%d,"qty":10%b}' % (side, price, name)


def measure(engine, state, count, named):
    with tempfile.TemporaryDirectory() as tmp:
        d = pathlib.Path(tmp)
        subprocess.run([engine, "keygen", f"-keys={d}/keys", "1", f"{d}/key"], check=True, stdout=subprocess.DEVNULL)
        key = (d / "key").read_bytes().strip()
        with open(d / "log", "wb") as log:
            p = subprocess.Popen([engine, f"-data={d}/data", f"-keys={d}/keys", "-symbols=ACME", f"-addr={ADDR[0]}:{ADDR[1]}", f"-pprof=127.0.0.1:{PPROF}",
                                  *(["-max-stops=10000000"] if state == "parked" else [])], stdout=log, stderr=log)
        try:
            while True:
                try:
                    socket.create_connection(ADDR).close()
                    break
                except ConnectionRefusedError:
                    time.sleep(0.1)
            snaps = lambda: {f.name for f in (d / "data").glob("*.snap")}
            empty = heap()
            for first in range(0, count, 200_000):
                send(key, list(rest(first, min(200_000, count - first), named, state == "parked")), state.encode())
            while len(list((d / "data").glob("*.seg"))) > 1:  # until the snapshots of the full ones are there
                time.sleep(0.1)
            held, old = heap() - empty, snaps()
            at_rest, last = memory(p.pid, "VmRSS"), 0
            while at_rest != last:
                time.sleep(10)
                at_rest, last = memory(p.pid, "VmRSS"), at_rest
            pathlib.Path(f"/proc/{p.pid}/clear_refs").write_text("5")  # the peak begins anew
            ioc = [b'{"symbol":"ACME","side":"buy","type":"limit","tif":"ioc","price":1,"qty":1}'] * 20_000
            while snaps() == old:
                send(key, ioc, b"canceled")
            peak = memory(p.pid, "VmHWM")
            size = max(f.stat().st_size for f in (d / "data").glob("*.snap"))
            print(f"{state} {count} client_id {'yes' if named else 'no'} heap_per_order {held / count:.0f} heap_MB {held / 1e6:.0f} "
                  f"rest_MB {at_rest / 1e6:.0f} peak_MB {peak / 1e6:.0f} peak/heap {peak / held:.2f} peak/rest {peak / at_rest:.2f} snapshot_MB {size / 1e6:.0f}", flush=True)
        finally:
            p.send_signal(signal.SIGTERM)
            p.wait()


for _ in range(3):
    for count in (1_000_000, 4_000_000):
        for named in (False, True):
            for state in sys.argv[2:]:
                measure(sys.argv[1], state, count, named)
