# TLS in the engine or in a proxy

What an order costs when keys and orders do not cross the network in clear, through TLS of the engine itself and through Caddy, nginx, HAProxy and stunnel before it.

`run.sh OUT` starts all of them on one machine and times them in turns. `ways/main.go` says what is timed. `engine.diff` is the TLS that the engine was given for this, 49 lines on commit 04e989d.

Ten rounds in turns on a cloud VM with 4 vCPUs (`out/`). Median of an order on one connection, the ratio to the way in clear within one round with its range, and the CPU time of all server processes for an order with 16 connections:

| Way | HTTP | Ratio | CPU | OE1 | Ratio | CPU |
|---|---|---|---|---|---|---|
| In clear | 137 µs | 1 | 36 µs | 58 µs | 1 | 16 µs |
| TLS of the engine | 140 µs | 1.05 (0.97 to 1.10) | 42 µs | 62 µs | 1.08 (0.99 to 1.14) | 19 µs |
| nginx 1.30.9 | 215 µs | 1.59 (1.45 to 1.68) | 68 µs | 115 µs | 1.99 (1.84 to 2.15) | 41 µs |
| HAProxy 3.2.31 | 220 µs | 1.60 (1.50 to 1.74) | 92 µs | 117 µs | 2.04 (1.94 to 2.11) | 46 µs |
| stunnel 5.72 | 197 µs | 1.43 (1.38 to 1.53) | 110 µs | 113 µs | 1.99 (1.83 to 2.09) | 74 µs |
| Caddy 2.11.9 | 409 µs | 2.98 (2.87 to 3.23) | 206 µs | none in its image | | |
