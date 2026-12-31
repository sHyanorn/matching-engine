"""Put pauses into an engine where a key is looked at and then acted on.

Usage: delays.py TREE, a checkout of the repository. attack.sh uses it. Each
place then stops one time in eight, for up to 5 ms, so that a reload falls
between the two far more often than it does by itself.
"""
import os
import sys

tree = sys.argv[1]
os.mkdir(f"{tree}/internal/pause")
with open(f"{tree}/internal/pause/pause.go", "w") as f:
    f.write("""package pause

import (
	"math/rand/v2"
	"time"
)

func Here() {
	if rand.N(8) == 0 {
		time.Sleep(rand.N(5 * time.Millisecond))
	}
}
""")
places = {
    "internal/auth/auth.go": [
        # after a key is looked up, and on both sides of its use
        "\treturn p, ok\n",
        "func (p *Pass) Use() bool {\n",
        "\treturn true\n}\n\n// Done ends",
    ],
    # before a message of a stream, its subscription and the cancels of its end
    "internal/api/ws.go": ["\t\tswitch m.Op {\n"],
    "internal/api/orders_stream.go": ["\tf, err := st.srv.eng.Follow("],
    "internal/engine/disconnect.go": ["func (g *guard) broke(a Account) {\n"],
    # before a Login takes a session
    "internal/oe/server.go": ["\tss.attach.Lock()"],
}
for path, anchors in places.items():
    with open(f"{tree}/{path}") as f:
        text = f.read()
    for a in anchors:
        assert text.count(a) == 1, (path, a)
        text = text.replace(a, a + "\tpause.Here()\n" if a.startswith("func") else "\tpause.Here()\n" + a)
    text = text.replace("import (\n", 'import (\n\t"github.com/sHyanorn/matching-engine/internal/pause"\n', 1)
    with open(f"{tree}/{path}", "w") as f:
        f.write(text)
