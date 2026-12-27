Orders can be amended, orders can be sent that only rest, and an account gets its own fills on one stream.

## Amend an order

`PATCH /v1/orders/{id}`, or the frame `Amend` on OE1, gives an open order another price, another quantity or both, in one step. The order keeps its ID and what it has traded. With less quantity at the same price it keeps its place in the queue too.

```json
{ "price": 6500100, "qty": 120, "amend": 1 }
```

- **`qty` is the whole order,** what has traded included. If that much has traded already, the order ends.
- **A price that reaches the other side trades at once,** as a new order would.
- **`amend` counts the amends of the order,** from 1. If an answer is lost, send the same amend again: it is done once, also after a restart.

[The API](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#patch-v1ordersid) has the rules and the errors.

## Post-only orders

An order with `"tif": "post_only"` rests or is rejected with the reason `would_trade`. It never trades on arrival. An amend that would make it trade gets `409 would_trade`, uses its number up and leaves the order as it was.

## Your own fills on one stream

The channel `orders` of `/v1/stream` tells an account every fill of its orders and the end of each, on every symbol. The handshake takes your key. A client that comes back with its places gets exactly what it missed, also after a restart of the engine, or is told that something is lost and how to get whole again. One that reads slowly falls behind and is not closed, as long as it gets through 16 messages in 10 s. No message has over 32,768 bytes, and an account can have 16 of these streams. [The API](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#your-own-orders-and-fills) has a client to start from.

**Read your open orders once after any break.** If the machine of the engine crashes, an open order that had no fill yet can be lost, and nothing on the stream says so.

**Cancel on disconnect.** On request the engine cancels all open orders of an account when its stream breaks. An order that you place after the break stays. If the engine itself stops, the next start does it before it takes an order ([what counts as a break](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#cancel-on-disconnect)).

## Fixed

- **The operator's cancel of an account on every symbol** also canceled orders that were placed after the request, on a symbol that it had not come to yet. Now they stay, as the API said.
- **Sending again after `halted` or `busy`.** The API did not say that an earlier copy without an answer can still arrive and be done. [It does now](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#what-an-answer-says): send again with the same `client_id`.
- **On Windows** an order could be refused if the engine reserved new order IDs just as `engine backup` read the file of them. The engine tries again now for about 100 ms.

## What clients can meet

A client that uses none of this meets only the first two of these. One that stops on a field, a type or a number it does not know must be changed before you upgrade.

- The status of an order has the field `amends`.
- A key in the handshake of `/v1/stream` must be one the engine has. Until now the header was not looked at. Without the header everything is as it was.
- The events `amended` and `dequeued`, 6 and 7 on OE1, in the answer to an amend.
- The reasons `amended` and `would_trade`, 17 and 18 on OE1.
- `409 amend_stale` and `409 would_trade`, status 12 and 13 on OE1.
- `GET /v1/orders` can list an order twice if it is amended between two pages. The later one counts.

`/metrics` has `matching_engine_amends_total`, and `matching_engine_ws_disconnects_total` has the new `reason` `no_pong`, for a client of the channel `orders` that answered no ping for 10 s.

The package `book` has `CommandAmend`, `PostOnly`, `EventAmended`, `EventDequeued`, `Event.Remaining` and `Event.Requeued`. An amend that changes nothing is the first command that has no event.

## Speed

- **With many keys, over HTTP,** the engine answers more. It finds a key in 0.09 µs, however many it has, where v0.4.0 took 9.8 µs with 1,000 keys and 98 µs with 10,000 ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/keys/README.md)). At full load with 1,000 keys it answers 1.367 times as many requests as v0.4.0. With one key the lookup takes as long as before. The engine used to compare the hash of a key with each configured one in constant time, and now looks it up ([why that is safe](https://github.com/sHyanorn/matching-engine/blob/main/docs/DECISIONS.md), D142).
- **The streams of accounts** cost nothing that shows while none is open. With 1,000 open, one of them that of the account that trades, the engine answers 0.862 times as many requests at full load, both measured with the key lookup of v0.4.0. That is below the 0.90 set as the limit before the measurement. With the new lookup it is 1.201 times as many as v0.4.0. The load generator and the client of the streams took their CPU time from the same 4 CPUs as the engine ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/account-stream/README.md)).
- **One command after the other, without HTTP,** takes 4.0 to 6.0% longer. That is above the 2% set as the limit before the measurement ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/amend/README.md)).

## Upgrading

**Copy the data directory first.** This version opens that of any earlier release as it is, with its orders and trades. Once it has started there, no earlier release can, whatever was sent since. v0.4.0 then ends with `command log version 6, this engine reads 2 to 5`, or with `snapshot version 4, this engine reads 1 to 3` once there is a new snapshot. It applies nothing and changes nothing. To go back, start it on the copy.

- **Memory:** a finished order takes 157 bytes in place of 141, and a trade 88 in place of 72. With the most that are held, that is 0.5 GB more.
- **The events of an account** are counted from the last snapshot that the earlier version took.
- **From now on a restart cancels the orders of accounts whose streams asked for it,** also a restart for an upgrade. The new file `disconnect` in the data directory names them.
