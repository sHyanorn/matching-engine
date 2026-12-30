# TLS in the engine or in a proxy

What an order costs when keys and orders do not cross the network in clear, through TLS of the engine itself and through Caddy, nginx, HAProxy and stunnel before it.

`run.sh OUT` starts all of them on one machine and times them in turns. `ways/main.go` says what is timed. `engine.diff` is the TLS that the engine was given for this, 49 lines on commit 04e989d.
