"""How long after a cut the engine ended the connections of accounts 1 and 2.

Usage: cut.py TIME NGINX < LOG, with the address of nginx and the engine's log. proxy.sh uses it. Account 1
is connected to the engine and account 2 through nginx.
"""
import json
import sys
from datetime import datetime

def when(s):
    return datetime.fromisoformat(s[:26].rstrip("Z")).timestamp()

cut, nginx = when(sys.argv[1]), sys.argv[2]
said = []
for line in sys.stdin:
    if not line.startswith("{"):
        continue  # what it says on stdout
    e = json.loads(line)
    if when(e["time"]) < cut:
        continue
    after = f"{when(e['time']) - cut:.1f} s"
    if e["msg"].startswith("an account's stream broke"):
        said.append(f"{'without' if e['account'] == 1 else 'with'} nginx: {e['canceled']} orders canceled after {after}")
    if e["msg"] == "oe connection closed":
        way = "with" if e["remote"].startswith(nginx + ":") else "without"
        said.append(f"{way} nginx: OE1 closed after {after}")
print("; ".join(sorted(said)))
