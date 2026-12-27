Orders can be amended, and orders can be sent that only rest.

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

An order with `"tif": "post_only"` rests or is rejected with the reason `would_trade`. It never trades on arrival. An amend that would make it trade gets `409 would_trade` and leaves it as it was.

## What clients can meet

A client that sends neither meets only the first of these. One that stops on a field, a type or a number it does not know must be changed before you upgrade.

- The status of an order has the field `amends`.
- The events `amended` and `dequeued`, 6 and 7 on OE1, in the answer to an amend.
- The reasons `amended` and `would_trade`, 17 and 18 on OE1.
- `409 amend_stale` and `409 would_trade`, status 12 and 13 on OE1.
- `GET /v1/orders` can list an order twice if it is amended between two pages. The later one counts.
- `/metrics` has `matching_engine_amends_total`.

The package `book` has `CommandAmend`, `PostOnly`, `EventAmended`, `EventDequeued`, `Event.Remaining` and `Event.Requeued`. An amend that changes nothing is the first command that has no event.

## Upgrading

**Copy the data directory first.** This version opens that of any earlier release as it is, with its orders and trades. Once it has started there, no earlier release can, whether or not an order was amended. v0.4.0 then ends with `command log version 6, this engine reads 2 to 5`, or with `snapshot version 4, this engine reads 1 to 3` once there is a new snapshot. It applies nothing and changes nothing. To go back, start it on the copy.
