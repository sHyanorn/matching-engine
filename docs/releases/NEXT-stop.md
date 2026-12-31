Orders can wait for a price: stop-limit and stop-market orders.

## Stop orders

An order with a `stop_price` waits, `parked`, until a trade of the symbol is made at that price or beyond, at or above it for a buy and at or below it for a sell. Then it goes on as a new order would.

```json
{ "symbol": "BTC-USD", "side": "sell", "type": "limit", "price": 6390000, "stop_price": 6400000, "qty": 150 }
```

- **A `limit` order with `gtc`** then trades up to its price, and what is left rests. **A `market` order** trades at whatever prices rest, and what is left is canceled.
- **If the last trade has reached the stop price already,** the order is `rejected` with the reason `stop_reached`, and the event has the price of that trade.
- **You are told** when it is triggered, on the channel `orders` of `/v1/stream`. From then on the status of the order has `"triggered": true`.
- **You can amend and cancel it** as any order. The amend names the stop price too, and can change it.
- **A `stop_price` of 0 or `null` is refused** with `400 invalid_stop_price`, in an order and in an amend. Leave the field out of an order that has none.
- **An account can have 500 of them** parked on each symbol. `-max-stops` sets another number.
- **Nobody else is told that it is there.** [The API](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#stop-orders) says what others can still learn, above all from `/metrics`.

A restart keeps every stop order, and also after a kill none is lost and none is triggered twice. They are placed and amended over REST. An OE1 session can cancel them.

## What clients can meet

**If you come from v0.4.0, read [the notes of v0.5.0](https://github.com/sHyanorn/matching-engine/releases/tag/v0.5.0) too.** What they say of clients and of upgrading holds for you. Every order status has the field `amends` since then.

A client that sends no stop orders meets only the last two of these in the answers to its requests. If another program with a key of the same account sends some, it can meet all of it. One that stops on a field, a type or a number it does not know must be changed before you upgrade.

- The `status` `parked`, and the fields `stop_price` and `triggered` in the status of an order that has a stop price.
- The event `parked`, and `stop_price` in `amended`. `last_price` in `rejected`.
- The event `triggered` on the channel `orders`.
- The reason `stop_reached`, and `400 invalid_stop_price`.
- `409 stop_reached`, `409 too_many_stops` and `409 amend_mismatch`, the last one status 14 on OE1.
- `GET /v1/orders` can list an order twice if it is triggered between two pages. The later one counts.
- An answer can take longer if the order sets off stop orders of others.
- An order can trade with a stop order that it sets off, after it has come to rest and before it is answered. The answer's status has that trade, and its `events` have not. An order for 5 can be `filled` with a `filled_qty` of 5, while its events hold trades of 2 and end with `rested`. On OE1 `order_state` is filled after the same events. The channel `orders` tells you of every fill.

**Did you build on the example client of v0.5.0?** If you send stop orders with it, change two lines as [the example](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#an-example-client) has them now. An order that is answered with `parked` is open. And `409 too_many_stops` for an order that you send again says nothing of the first copy, which can still arrive, as with `halted`.

`matching_engine_open_orders` counts the orders in the book and leaves the parked ones out.

The package `book` has `Command.StopPrice`, `EventParked`, `EventTriggered`, `Event.StopPrice`, `Book.Stops` and `Book.LastPrice`. `Restore` takes the parked orders and the last price too.

## Speed

- **Over HTTP** no difference shows without stop orders. With 100,000 of them parked the median stays as it is and the slowest trades are told later, in one of 100 and in one of 1,000. The run beside v0.5.0 had p99 at 2.4 ms in place of 1.9 (1.26 times) and p99.9 at 7.5 ms in place of 3.8 (1.98 times). An earlier one on a faster machine had p99 at 1.55 ms in place of 1.49 and p99.9 at 5.5 in place of 2.4. There 100,000 orders in the book did the same: Go's garbage collector goes through all of them.
- **One trade that reaches many stop orders holds up its symbol:** 5 to 10 ms for 10,000 of them, 94 to 159 ms for 100,000, and 1.3 to 2.1 s for 1,000,000, which take 2,000 accounts at 500 each. That is inside the engine. Over HTTP on a slower machine 1,000,000 took 1.9 to 3.7 s.
- **One command after the other, without HTTP,** takes up to 2.9% longer than in v0.5.0, in the worst of three benchmarks. That is above the 2% set as the limit before the measurement. Where the variables of a program lie in memory can hide or make a part of such a loss. With them moved in each round the same benchmark takes 1.6% longer (95%: 0.5% less to 5.8% more), and 4.7% (3.2 to 7.1%) without the garbage collector. An earlier build had 6.9%, and 9.8% with them moved. With 100,000 stop orders parked it takes 4 to 21% longer, about as with as many other open orders ([figures](https://github.com/sHyanorn/matching-engine/blob/main/bench-results/stops/README.md)).

## Upgrading

**Copy the data directory first.** This version opens that of any earlier release as it is. Once it has started there, no earlier release can, whatever was sent since. v0.5.0 then ends with `command log version 7, this engine reads 2 to 6`, or with `snapshot version 5, this engine reads 1 to 4` once there is a new snapshot. It applies nothing and changes nothing. To go back, start it on the copy.

- **The position** that v0.5.0 tells an account goes on as it is.
- **Memory:** a parked order takes 315 bytes, as an open one does. Each symbol also holds its last triggers, as many as finished orders, with 32 bytes each.
