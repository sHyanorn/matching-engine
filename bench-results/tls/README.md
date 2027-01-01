# TLS in the engine or in a proxy

What an order costs when keys and orders do not cross the network in clear, through TLS of the engine itself and through Caddy, nginx, HAProxy and stunnel before it.

## What an order costs

`run.sh OUT` starts the proxies on one machine and times them in turns. `ways/main.go` says what is timed. The engine's own TLS was a prototype of 49 lines, which is not kept: commit 0130fed has it, with the script as it was for the run below.

Ten rounds in turns on 2026-12-30 on a cloud VM with 4 vCPUs (`out/ways.txt`, `out/env.txt`). Median of an order on one connection, the ratio to the way in clear within one round with its range, and the CPU time of all server processes for an order with 16 connections:

| Way | HTTP | Ratio | CPU | OE1 | Ratio | CPU |
|---|---|---|---|---|---|---|
| In clear | 137 µs | 1 | 36 µs | 58 µs | 1 | 16 µs |
| TLS of the engine | 140 µs | 1.05 (0.97 to 1.10) | 42 µs | 62 µs | 1.08 (0.99 to 1.14) | 19 µs |
| nginx 1.30.9 | 215 µs | 1.59 (1.45 to 1.68) | 68 µs | 115 µs | 1.99 (1.84 to 2.15) | 41 µs |
| HAProxy 3.2.31 | 220 µs | 1.60 (1.50 to 1.74) | 92 µs | 117 µs | 2.04 (1.94 to 2.11) | 46 µs |
| stunnel 5.72 | 197 µs | 1.43 (1.38 to 1.53) | 110 µs | 113 µs | 1.99 (1.83 to 2.09) | 74 µs |
| Caddy 2.11.9 | 409 µs | 2.98 (2.87 to 3.23) | 206 µs | none in its image | | |

In this run each program is on the network of the machine itself, and nginx has the short [`nginx.conf`](nginx.conf) beside this file.

## What the files of docs/tls add

`proxy.sh OUT cost`: the same orders with the compose file and the `nginx.conf` of `docs/tls`, ten rounds in turns on 2026-12-31 (`out/cost.txt`), on a cloud VM with 4 vCPUs (Intel Xeon at 2.10 GHz). The client runs on the machine itself, and the engine and nginx in containers with a network of their own. Median of an order on one connection, and the ratio to the way without nginx in the same round with its range:

| Way | HTTP | Ratio | OE1 | Ratio |
|---|---|---|---|---|
| To the engine | 150 µs | 1 | 61 µs | 1 |
| To nginx at its address in that network | 262 µs | 1.68 (1.40 to 2.05) | 126 µs | 2.10 (1.96 to 2.24) |
| To nginx at `localhost` | 328 µs | 2.23 (1.91 to 2.37) | 189 µs | 3.12 (2.97 to 3.61) |

A second reader measured 110 and 63 µs more at the address, and 203 and 129 µs more at `localhost`, with another program.

## What nginx does to connections

`proxy.sh OUT PART` starts the files of [`docs/tls`](../../docs/tls) and watches what `hold/main.go` keeps open through them: a stream of the channel `orders` that asks for `cancel_on_disconnect`, a stream of the trades of a symbol that has none, and a session of OE1.

**Quiet connections** (`out/idle.txt`): after 16 minutes without an order all three are open. With the timeouts that nginx has by itself the stream of trades ends after 60.0 s. The other two stay there too, as the engine pings the one and both sides of the other send heartbeats.

**A client whose packets vanish**, as after a power cut (`out/cut.txt`): five rounds, in each of them one client with nginx and one without are cut off within half a second. Seconds from the first cut:

| | Without nginx | With nginx |
|---|---|---|
| Its orders are canceled | 10.5 to 14.6 | 11.0 to 14.8 |
| Its OE1 connection is closed | 14.2 to 14.8 | 14.4 to 15.0 |

The engine finds out by a ping that is not answered and by the silence of the client. Both pass through nginx, so it takes as long. The client with nginx is cut off second, and that is about the difference.

**A client that vanishes with a quiet stream of trades** (`out/gone.txt`): the engine sends such a stream no pings. Without nginx it counts it for 152 s more, until TCP gives up. With nginx it is 61 s, as `so_keepalive` in `nginx.conf` says.

**nginx is reloaded, restarted or killed** (`out/events.txt`):

| What happens | Streams and OE1 connections | Orders of an account that asked for cancel on disconnect | New requests |
|---|---|---|---|
| `nginx -s reload`, also with a new certificate | Stay open | Stay | Go on: the first look after 0.3 s is answered |
| `docker compose restart nginx` | End | Are canceled | Fail for 11 s: nginx waits 10 s for the streams to end by themselves |
| nginx is killed or crashes | End | Are canceled | Fail for 1.5 s, until Docker has started it again |
| `docker compose restart engine` | End | Are canceled, as without nginx | Fail until the engine has loaded its books |
| A new container of the engine, also with another address | End | Are canceled | Fail until then too. nginx finds the new address |

**The engine is stopped for 3 s and started** (`out/gap.txt`): nginx refuses requests for 0.1 to 1.2 s longer than the engine, 15 times. A second reader had up to 1.6 s in 9 more. It asks for the address of the engine each second (`valid=1s`). With 5 s, as the file had it first, it was 2.8 to 4.8 s in 7 of 15 times (`out/gap5.txt`).

**Many clients** (`out/many.txt`): 2,000 streams through nginx at once, all from one address. None is refused and none ends.
