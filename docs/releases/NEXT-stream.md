## An account's own fills on one stream

- **The channel `orders` of `/v1/stream`** tells an account every fill of its orders and the end of each, on every symbol. The handshake takes your key. A client that comes back with its places gets exactly what it missed, also after a restart of the engine, or is told that something is lost and how to get whole again ([how](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#your-own-orders-and-fills), with a client to start from).
- **Cancel on disconnect.** On request the engine cancels all open orders of an account when its stream breaks. If the engine itself stops, the next start does it before it takes an order ([what counts as a break](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#cancel-on-disconnect)).

### What behaves differently

- **A key in the handshake of `/v1/stream` must be one the engine has.** Before, the header was not looked at. Without the header everything is as it was.
- **A restart cancels the orders of accounts whose streams asked for it,** also a restart for an upgrade.
- **`matching_engine_ws_disconnects_total`** has a new `reason`, `no_pong`: a client of the channel `orders` that answered no ping for 10 s.
- **Speed:** with no stream open, the load test answers as many requests as before (0.999 times). With 1,000 open, one of them that of the account that trades, it answers 0.870 times as many at full load. That is below the 0.90 set as the limit before the measurement. The load generator and the client of the streams took their CPU time from the same 4 CPUs as the engine ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/account-stream/README.md)).
- **Memory:** a finished order takes 157 bytes in place of 141 and a trade 88 in place of 72. With the most that are held, that is 0.5 GB more.
- **The data directory** opens as it is. Once this version has taken a snapshot, v0.4.0 and earlier refuse it. The numbers of an account's events begin after the last snapshot that the earlier version took. The new file `disconnect` belongs to it once an account has asked for cancel on disconnect.
