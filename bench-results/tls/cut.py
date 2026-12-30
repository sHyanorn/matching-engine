"""How long after a cut the engine ended the connections of accounts 1 and 2.

Usage: cut.py TIME < LOG, with the engine's log. proxy.sh uses it. Account 1
is connected to the engine and account 2 through nginx.
"""
import json
import sys
from datetime import datetime

def when(s):
    return datetime.fromisoformat(s[:26].rstrip("Z")).timestamp()

cut = when(sys.argv[1])
said = []
for line in sys.stdin:
    e = json.loads(line)
    if when(e["time"]) < cut:
        continue
    after = f"{when(e['time']) - cut:.1f} s"
    if e["msg"].startswith("an account's stream broke"):
        said.append(f"{'without' if e['account'] == 1 else 'with'} nginx: {e['canceled']} orders canceled after {after}")
    if e["msg"] == "oe connection closed":
        said.append(f"an OE1 connection closed after {after} ({e['reason']})")
print("; ".join(sorted(said)))
