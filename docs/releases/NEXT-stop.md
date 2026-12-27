Orders can wait for a price: stop-limit and stop-market orders.

## Stop orders

An order with a `stop_price` waits, `parked`, until a trade of the symbol is made at that price or beyond, at or above it for a buy and at or below it for a sell. Then it goes on as a new order would.

```json
{ "symbol": "BTC-USD", "side": "sell", "type": "limit", "price": 6390000, "stop_price": 6400000, "qty": 150 }
```

- **A `limit` order with `gtc`** then trades up to its price, and what is left rests. **A `market` order** trades at whatever prices rest, and what is left is canceled.
- **If the last trade has reached the stop price already,** the order is `rejected` with the reason `stop_reached`, and the event has the price of that trade.
- **You are told** when it is triggered, on the channel `orders` of `/v1/stream`.
- **You can amend and cancel it** as any order. The amend names the stop price too, and can change it.
- **Nobody else is told that it is there.** [The API](https://github.com/sHyanorn/matching-engine/blob/main/docs/API.md#stop-orders) says what others can still learn, above all from `/metrics`.

A restart keeps every stop order, and also after a kill none is lost and none is triggered twice. They are placed and amended over REST. An OE1 session can cancel them.

## What clients can meet

A client that sends no stop orders meets none of this in the answers to its requests. If another program with a key of the same account sends some, it can meet all of it. One that stops on a field, a type or a number it does not know must be changed before you upgrade.

- The `status` `parked`, and the field `stop_price` in the status of an order that has one.
- The event `parked`, and `stop_price` in `amended`. `last_price` in `rejected`.
- The event `triggered` on the channel `orders`.
- The reason `stop_reached`, and `400 invalid_stop_price`.
- `409 stop_reached` and `409 amend_mismatch`, the second one status 14 on OE1.
- `GET /v1/orders` can list an order twice if it is triggered between two pages. The later one counts.
- An answer can take longer if the order sets off stop orders of others.

`matching_engine_open_orders` counts the orders in the book and leaves the parked ones out.

The package `book` has `Command.StopPrice`, `EventParked`, `EventTriggered`, `Event.StopPrice`, `Book.Stops` and `Book.LastPrice`. `Restore` takes the parked orders and the last price too. `Validate` has a pointer as its receiver.

## Upgrading

**Copy the data directory first.** This version opens that of any earlier release as it is. Once it has started there, no earlier release can, whatever was sent since. v0.5.0 then ends with `command log version 7, this engine reads 2 to 6`, or with `snapshot version 5, this engine reads 1 to 4` once there is a new snapshot. It applies nothing and changes nothing. To go back, start it on the copy.
