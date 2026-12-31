# API

The [README](../README.md) shows a first order, and the [reference](REFERENCE.md) covers flags, files, crashes and upgrades.

All requests and responses are JSON. Prices are whole ticks and quantities whole lots, each from 1 to 1,000,000,000 ([D012](DECISIONS.md)). A number with a fraction is refused. The operator can set [narrower limits](REFERENCE.md#limits-on-price-and-quantity) for a symbol. You choose what a tick and a lot are worth. With a lot of one satoshi the largest order is 10 BTC, so take a larger lot if you need larger orders.

`POST`, `PATCH` and `DELETE` answer with the order inside `order`. `GET` answers with the order itself:

| Request | Answer | The filled quantity is at |
|---|---|---|
| `POST /v1/orders` | `{"order": {"order_id": 65536, "filled_qty": 40, ...}, "events": [...]}` | `order.filled_qty` |
| `PATCH /v1/orders/65536` | `{"order": {"order_id": 65536, "filled_qty": 40, ...}, "events": [...]}` | `order.filled_qty` |
| `DELETE /v1/orders/65536` | `{"order": {"order_id": 65536, "filled_qty": 40, ...}, "events": [...]}` | `order.filled_qty` |
| `GET /v1/orders/65536` | `{"order_id": 65536, "filled_qty": 40, ...}` | `filled_qty` |

The engine assigns order IDs, and each is unique across symbols. The low 16 bits of an ID hold its symbol's index, or the low 8 bits in a data directory made by v0.1.0, which keeps that layout and serves at most 256 symbols ([D070](DECISIONS.md)).

## Keys

`POST /v1/orders`, `GET /v1/orders`, and `PATCH`, `DELETE` and `GET /v1/orders/{id}` need a key, sent as `Authorization: Bearer KEY` with the key in 64 hex digits ([D060](DECISIONS.md)). A key belongs to one account, and an order to the account whose key placed it: only that account can amend it, cancel it or look it up ([D061](DECISIONS.md)). A missing, malformed or unknown key gets `401 unauthorized` with `WWW-Authenticate: Bearer` before anything else of the request is read, and the server closes the connection. The channel [`orders`](#your-own-orders-and-fills) of the stream needs one too. The book, the trades, the other channels, the page, `/healthz` and `/metrics` need none.

The engine takes the keys it accepts from `-keys FILE`, one `ACCOUNT SHA256` line per key, and does not start without it. A line with the word `operator` in place of the account is a key of [the operator's](#the-operator). `engine keygen -keys FILE ACCOUNT KEYFILE` writes a new key to KEYFILE, readable by its owner only, and adds its line to FILE; run again, it changes nothing, and it does not put back a key whose line was taken out of FILE ([a leaked key](REFERENCE.md#a-leaked-key)). Use only keys that `keygen` has made. One that you make up can be guessed, and the engine cannot tell. loadgen reads its key from `-key-file`. An account may have several keys. The engine reads FILE when it starts and whenever [the operator asks it to](#post-v1operatorreload-keys): a key that is added then works at once, and one that is removed gets `401` from then on. The engine has no TLS, so a key crosses the network in clear unless [nginx](REFERENCE.md#tls) stands before it.

## Errors

Every error has the same shape:

```json
{ "error": { "code": "invalid_qty",
             "message": "engine: invalid command: invalid_qty: the quantity is 1 to 1000000000 lots" } }
```

**Through [nginx](REFERENCE.md#tls)** you can also get `502 Bad Gateway` with a page of HTML, if the engine stops while your request is on its way. It says nothing about the request: the order, the amend or the cancel can have been done. Take it as no answer, and [send the same request again](#sending-an-order-again).

| Status | Codes | Meaning |
|---|---|---|
| 400 | `bad_request`, `invalid_order_id`, `invalid_client_id`, `invalid_depth`, `invalid_after`, `invalid_limit`, `invalid_wait`, `invalid_account`, and every validation reason (`invalid_side`, `invalid_type`, `invalid_tif`, `market_gtc`, `invalid_price`, `invalid_stop_price`, `invalid_qty`) | The request is malformed or invalid; nothing was applied |
| 401 | `unauthorized` (with `WWW-Authenticate: Bearer`) | The route needs a key the engine has; nothing was read or applied |
| 404 | `unknown_symbol`, `unknown_order`, `unknown_trade`, `not_found` | No such symbol, order, trade or route |
| 405 | `method_not_allowed` | The route does not take this method; see `Allow` |
| 409 | `order_finished`, `client_id_reused`, `amend_stale`, `amend_mismatch`, `would_trade`, `stop_reached`, `too_many_stops`, `halted`, `keys_refused` | `order_finished`: the caller's own order is filled, canceled or rejected. `client_id_reused`: the `client_id` names another order; nothing was applied. `halted`: [the symbol is halted](#post-v1operatorhalt-and-post-v1operatorresume) and takes no new orders and no amends; nothing was applied. `too_many_stops`: the account has [the most stop orders](#stop-orders) that it can have parked on the symbol; nothing was applied. The other four: [the amend](#patch-v1ordersid) is not the next of its order, does not fit it, would make a `post_only` order trade, or names a stop price that is reached; nothing was applied. `keys_refused`: [the keys file](#post-v1operatorreload-keys) has a line that is wrong. Before you send again after `halted`, read [what an answer says](#what-an-answer-says) |
| 410 | `trades_dropped`, with `oldest_trade_id` in the error | Some of the trades asked for are no longer held. One command can make more than are held |
| 413 | `body_too_large` | The request body is over 4 KB |
| 500 | `log_failed`, `internal` | `log_failed`: the command log failed, and the symbol accepts no more commands. `internal`: an unexpected error; nothing was applied |
| 503 | `busy` (with `Retry-After: 1`), `shutting_down` | Try again later, [with the same request](#what-an-answer-says); nothing was applied |

Where the system limits open files, the engine holds only as many network connections, over REST, the operator's port, WebSocket, OE1 and pprof together, as its symbols leave room for, and at least 32 ([D072](DECISIONS.md)). It closes any more as it accepts them, before it reads or writes a byte. The client's connect succeeds, and then its request ends in a connection reset or an end of stream, with no status, no WebSocket handshake and no `LoginRejected`. Nothing was applied, and a new connection is served once another has closed.

A `log_failed` reply to `POST`, `PATCH` or `DELETE` that also holds `order` means the command took effect, but its log record may not be durable. `events` says what it did. With an empty `events` the order was placed or amended before, when you sent the same request, and `order` is its status now ([D123](DECISIONS.md)).

Without `order` it has not taken effect. Linux can fail a write and keep it all the same, so the engine reads its log back to see ([D122](DECISIONS.md)). If that fails too, the log can hold the command, and it takes effect with the restart; until then its `client_id` stays taken, and gets `409 client_id_reused` on another symbol. So send an order again with its `client_id`, and it is placed only once; without a `client_id` there can be two. An amend is done only once too. A cancel does no harm when it is sent again: it gets `409 order_finished` if the order is canceled already.

## Orders

### `POST /v1/orders`

```json
{ "symbol": "BTC-USD", "side": "buy", "type": "limit", "tif": "gtc",
  "price": 6500000, "qty": 150, "client_id": "c-001" }
```

- `side`: `buy` or `sell`. `type`: `limit` or `market`.
- `tif`: `gtc`, `ioc`, `fok` or `post_only`; optional, defaulting to `gtc` for limit orders and `ioc` for market orders. A `post_only` order is a `gtc` order that never trades on arrival ([D127](DECISIONS.md)): it rests, or it is rejected. A market order takes `ioc` or `fok`.
- `price`: 1 to 1,000,000,000 for limit orders, omitted or 0 for market orders.
- `stop_price`: 1 to 1,000,000,000 for a [stop order](#stop-orders), omitted for any other. A 0 or `null` gets `400 invalid_stop_price`, so a price that your program failed to compute does not trade at once ([D160](DECISIONS.md)).
- `qty`: 1 to 1,000,000,000.
- `client_id`: optional, at most 64 bytes, echoed back in order status. It makes a retry safe (see below).
- The body is one JSON object. Field names are case-sensitive; unknown and repeated fields are rejected.

`200 OK` once the order has been matched, with the order's status and the events it produced. The status is that after all that the order set off. If it rests and a [stop order](#stop-orders) that it triggered trades with it at once, `filled_qty` has that trade and `events` has not:

```json
{ "order": { ... order status ... }, "events": [ ... events ... ] }
```

A FOK order that cannot fill in full also returns `200`, with `"status": "rejected"` and `"reason": "fok_unfillable"`, and so does a `post_only` order that would trade, with `"reason": "would_trade"`. An order that stops [at one of its own account](#orders-of-one-account) returns `200` too. Look at `status`, not only at the 200.

#### Sending an order again

Give each order a `client_id` of its own. If a request times out or the connection breaks, send the same request again. Within an account a `client_id` names one order, also across restarts, while the order is open and for 24 hours after it has ended ([D063](DECISIONS.md), [D079](DECISIONS.md)). A retry in that time places nothing:

- It gets `200` with the order's current status and no events.
- It gets `409 order_finished` if the order has finished and its status has been forgotten (see [`GET /v1/orders/{id}`](#get-v1ordersid)). The error names the order's ID.
- It gets `409 client_id_reused` if the symbol, side, type, tif, price, stop price or qty differs from those the order was placed with. An amend does not change that, so send the first request again as it was.
- It gets `500 log_failed` with the order's current status and no events if the symbol's log has failed since.

**A retry after that time places a new order.** `-client-id-retention` sets another time, and 0 keeps every `client_id` for ever. The time is that of the engine's command log, so a server clock that jumps ahead ends it early.

##### What an answer says

**An answer speaks only for the request that it answers.** If you sent a request twice and had no answer to the first one, that one can still be on its way when the second gets `409 halted` or `503 busy`. It can arrive later, and is then done. So:

- **A new order:** if you still want one, send it with the same `client_id`, also if its price or quantity is another now. Then only one is placed. A copy that comes later gets the status of that order if it asks for the same, and otherwise `409 client_id_reused`. If you want none, place one with the same `client_id` that cannot trade, `post_only` and far from the market, and cancel it.
- **An amend:** send the one that you want now with the same number, or cancel the order. A copy that comes later gets `409 amend_stale` or `409 order_finished`.

#### Orders of one account

An account does not trade with itself ([D095](DECISIONS.md)). A new order trades with the orders ahead in price and time as usual. When the next one is an order of the same account, whichever key placed it, what is left of the new order is canceled:

```json
{ "order": { "status": "canceled", "reason": "self_trade", "qty": 5, "filled_qty": 2, ... },
  "events": [ { "type": "accepted", ... }, { "type": "trade", "qty": 2, ... },
              { "type": "canceled", "qty": 3, "reason": "self_trade", ... } ] }
```

The resting order stays as it is. A FOK order that would reach one of its own account before it is filled is `rejected` with the same reason and trades nothing. An order that does not reach one rests as always, so an account can have orders on both sides. A `post_only` order that would reach one is rejected with `would_trade`. To move a price across your own order, amend or cancel that one first.

An engine started with `-allow-self-trade` lets such orders trade, for a load test or to try the engine with one key. `make run` and `docker compose up` start it so.

#### Stop orders

An order with a `stop_price` waits until the price gets there ([D135](DECISIONS.md)):

```json
{ "symbol": "BTC-USD", "side": "sell", "type": "limit", "price": 6390000, "stop_price": 6400000, "qty": 150 }
```

It is `parked` when the answer comes: it trades with nobody and is not in the book. The first trade of the symbol at its stop price or beyond **triggers** it, at or above it for a buy, at or below it for a sell. It then goes on as a new order would:

| Order | Once triggered |
|---|---|
| `limit` with `gtc` | Trades up to its `price`, and what is left rests |
| `market` with `ioc` | Trades at whatever prices rest, and what is left is canceled |

A `market` order with `gtc` or `post_only` gets `400 market_gtc`, as without a stop price. Any other `type` and `tif` with one gets `400 invalid_tif`.

- **If the last trade has reached the stop price already,** the order is not taken: `200` with `"status": "rejected"` and `"reason": "stop_reached"`. The event has the price of that trade in `last_price`. Before the first trade of a symbol no price is reached.
- **You are told of it** on [the stream `orders`](#your-own-orders-and-fills), with the event `triggered`. From then on [the status of the order](#order-status) has `"triggered": true`.
- **A stop price is no promise of a price.** Others can trade first, and a market order takes what is there.
- **A stop order can leave you without protection.** If too little rests on the other side, a stop-market order trades a part or nothing, and the rest is canceled. A stop-limit order rests at its price while the market goes on without it. Look at `filled_qty` once it is triggered.
- **If your stream asked for [cancel on disconnect](#cancel-on-disconnect), you lose your stop orders too when it breaks,** also when the engine or nginx is restarted. Your position stays, and nothing protects it until you place them again.
- **When a trade reaches several,** the order that made it is matched to its end first. Then they go one by one, a buy and a sell in turns: the buy with the lowest stop price first, the sell with the highest, and at one stop price the one that came first. Those that their own trades reach join them. No other order comes in between.
- **In a halt** a new one gets `409 halted`, as any new order does. Those that are parked stay and can be canceled. As nothing trades, none is triggered.
- **At one of its own account's orders** a triggered order stops [as a new one would](#orders-of-one-account).
- **You can have 500 parked** on each symbol, or the number that the operator set ([D143](DECISIONS.md)). One more gets `409 too_many_stops`, and its `client_id` stays free. There is room again once a cancel is answered or one is triggered. Close to that number, orders that you send at the same time can count although they are rejected with `stop_reached` or make room. Then you get `too_many_stops` with fewer parked than the message says: send the order again. An amend takes no room.
- `DELETE`, the operator's cancel and [cancel on disconnect](#cancel-on-disconnect) take parked orders out as they do open ones.

**What others can learn.** Nobody is told that your order is parked. The book, the trades, the stream and the answers to other accounts do not show it. Who triggers it gets an answer that ends before it and does not name it. This remains ([D138](DECISIONS.md)):

- Once it is triggered its trades are public as any are. They hold its order ID, and an old ID says that the order had waited.
- The `seq` of the book counts one event for each cancel and amend of a parked order, and no price level changes with it. Refused orders and amends do the same.
- `/metrics` counts it among the orders, the amends and the cancels of its symbol, while the book stays as it is. `matching_engine_data_dir_bytes` grows by 8 bytes more than for the same order without a stop price. `matching_engine_client_ids` counts its `client_id` for as long as it is parked, also after the time that a name is held for an ended order. The operator can [close `/metrics`](#operations).
- An answer takes longer if the order sets off many stop orders.
- Somebody with two accounts can trade with themselves between the best bid and the best ask, one price after the other. Each trade is a real one, and where it sets off orders of others they find them. A stop price close to the market is found first.

### `PATCH /v1/orders/{id}`

Gives an open order another price, another quantity or both, in one step ([D125](DECISIONS.md)). The order keeps its ID and what it has traded.

```json
{ "price": 6500100, "qty": 120, "amend": 1 }
```

- `price` and `qty`: required, in the ranges of a new order. `qty` is the whole order, what has traded included: with 40 filled, 120 leaves 80 open.
- `amend`: required, the number of this amend. The first is 1, and each is one more than `amends` in the status of the order.

`200 OK` with the order's status and the events:

| You ask for | The order |
|---|---|
| Less quantity at the same price | Keeps its place in the queue |
| More quantity, or another price | Goes to the back of the queue at its price. If the price reaches the other side it trades at once, as a new order would, and stops [at one of its own account](#orders-of-one-account) |
| No more than has traded | Ends, whatever the price: `canceled` with the reason `amended` |
| The price and quantity it has | Stays as it is, and `events` is empty |

**An amend of a [parked order](#stop-orders)** names its stop price too, and can change it ([D136](DECISIONS.md)): `{ "price": 6390000, "stop_price": 6395000, "qty": 150, "amend": 1 }`. For a stop-market order leave out `price`, and for an order that is not parked `stop_price`. A `stop_price` of 0 or `null` gets `400 invalid_stop_price` here too. With less quantity and nothing else changed the order keeps its place among those with its stop price.

A refused amend changes nothing. Three get their number used up. The same amend sent again gets the same answer, whatever the prices are by then, and the message says which number is the next:

- `409 would_trade`: the order is `post_only`, and the price would make it trade.
- `409 stop_reached`: the last trade has reached the new stop price. The message says what it was at.
- `409 amend_mismatch`: the amend has a stop price and the order is not parked, also if its `qty` is no more than has traded, or the other way round, or `price` does not fit the type of a parked order. So an amend that was sent for a parked order does not move it after it was triggered. Read the order's status once, and send the amend that fits it with the next number.

After the others the number is still the next:

- `409 amend_stale`: the number is not the next. The message says which one is.
- `400 invalid_price`, `400 invalid_stop_price`, `400 invalid_qty` and `409 halted`: as for a new order.
- `409 order_finished` and `404 unknown_order`: as for a cancel.

#### Sending an amend again

If no answer comes, send the same request again, also after a restart of the engine. It is done once ([D126](DECISIONS.md)):

```
PATCH /v1/orders/65536 {"price": 6500100, "qty": 120, "amend": 1}   no answer
PATCH /v1/orders/65536 {"price": 6500100, "qty": 120, "amend": 1}   200
```

- If the first one arrived, the second gets the order's status now, with `"amends": 1` and `"events": []`. What traded in between is in `filled_qty`.
- If it did not, the second one is done or refused now, and its events are in the answer.
- If the order has ended without this amend, it gets `409 order_finished`.

A copy that comes late, after your next amend, gets `409 amend_stale` and does nothing. After `halted` or `busy` a copy that comes late [can still be done](#what-an-answer-says). If you have lost count, read `amends` from `GET /v1/orders/{id}` and go on with the number after it.

### `GET /v1/orders?symbol=BTC-USD&limit=100`

`200 OK` with the caller's own open orders, the parked ones too, each in the shape of `GET /v1/orders/{id}`:

```json
{ "orders": [ { ... order status ... } ], "next": "BTC-USD:1042" }
```

- `symbol`: optional; without it the list covers every symbol, in the server's order.
- `limit`: 1 to 1000 orders in one answer, default 100.
- `after`: where to go on. Pass back the `next` you were given, unchanged, with the same `symbol`; do not compose one yourself. The last page has no `next`, and it may be empty.

Within a symbol the orders stand in the order they came to rest or were parked. An order that stays open while you read the pages is in them exactly once, also if the engine restarts in between. One that goes to the back of a queue meanwhile, by an amend or as it is triggered, can come a second time: the later one counts. Each symbol's part of a page is exact for one moment, and the whole list is not one moment: an order that is placed or finishes while you read may be in it or not.

A page of 100 holds up the matching of its symbol for about 4 µs and a page of 1,000 for about 40 µs, measured with 100,000 open orders of one account ([D077](DECISIONS.md)). A list over all symbols asks each symbol in turn, which took 22 ms with 9,900 symbols, so name the symbol if you have thousands.

### `DELETE /v1/orders/{id}`

`200 OK` with the order's final status (`"status": "canceled"`) and the events. Only the account that placed an order can cancel it. `409 order_finished` if it is the caller's own order and has ended. `404 unknown_order`, with the same body, for any other order: one placed by another account, resting or not, one never issued, or one whose status has been forgotten. A cancel answered 404 or 409 changes nothing: it makes no event and the book's `seq` stays ([D061](DECISIONS.md)).

### `GET /v1/orders/{id}`

`200 OK` with the order status. Open and parked orders are always found; each symbol remembers its most recently finished orders, 100,000 of them up to 256 symbols and 25,600,000 divided by the number of symbols above that ([D067](DECISIONS.md)). Another account's order gets `404 unknown_order`, the answer for an order that does not exist.

### Order status

```json
{ "order_id": 2305, "symbol": "BTC-USD", "client_id": "c-001",
  "side": "buy", "type": "limit", "tif": "gtc", "price": 6500000,
  "qty": 150, "filled_qty": 40, "remaining_qty": 110, "amends": 0,
  "status": "open", "reason": "", "ts": 1730000000000000000 }
```

- `price`, `qty`, `stop_price`: as the last amend left them, if there is one. `stop_price` is there for an order that was placed with one, also after it was triggered, and left out for any other. An amend to no more than has traded ends the order and leaves both as they were.
- `triggered`: `true` once a trade has reached the stop price, also after the order has ended ([D161](DECISIONS.md)). Left out before that and for any other order. The prices it traded at are those of [the trades](#get-v1tradessymbolafter117) with its ID.
- `amends`: the number of the last amend that was done or [used up its number](#patch-v1ordersid), 0 before the first. The next amend has the number after it.
- `status`: `open` (resting, possibly partly filled), `parked` (a [stop order](#stop-orders) that waits for its price), `filled`, `canceled` (by the user or the operator, by an amend to no more than has traded, the unfilled part of an IOC or market order, or what was left of an order that reached one of its own account) or `rejected`.
- `reason`: why it was canceled or rejected (`user_cancel`, `operator_cancel`, `amended`, `ioc_remainder`, `self_trade`, `fok_unfillable`, `would_trade`, `stop_reached`), otherwise empty.
- `remaining_qty`: what is still resting or parked; 0 once the order has finished.
- `ts`: when the order was placed, in Unix nanoseconds, set by the engine. An amend does not change it.

### Events

The events of one command, in order, as defined in `book/doc.go`:

```json
{ "seq": 7, "ts": 1730000000000000000, "type": "trade", "order_id": 2305,
  "maker_id": 1281, "trade_id": 118, "side": "buy", "price": 6500000, "qty": 40,
  "level_side": "sell", "level_qty": 0, "level_orders": 0 }
```

`type` is `accepted`, `rejected`, `trade`, `rested`, `canceled`, `amended`, `dequeued` or `parked`. Fields a type does not use are omitted. `trade_id` numbers the symbol's trades (see [Trades](#get-v1tradessymbolafter117)). An event that changed a price level carries `level_side`, `level_qty` and `level_orders`, the level's total quantity and order count after the event at `price`; the three are always present together, even when 0.

`amended` begins the events of an amend, unless it ends the order, which is `canceled`:

```json
{ "seq": 12, "ts": 1730000000000000000, "type": "amended", "order_id": 2305, "side": "buy",
  "price": 6500100, "qty": 120, "remaining_qty": 80, "requeued": true }
```

`price` and `qty` are the new ones, and `remaining_qty` is what is open of it before the trades that may follow. With `"requeued": false` the order kept its place, and the event has the level. With `true` a `dequeued` follows, for the level it left and the quantity it had there, then its trades, and then `rested`, `canceled` with `self_trade`, or nothing if it filled. The amend of a parked order is this one event with its `stop_price` and without a level: with `false` the order kept its place among those with its stop price, and with `true` it went behind them.

`parked` ends the events of a stop order, with `stop_price`, `qty` and the `price` of a limit order. What happens to it later comes on [the stream `orders`](#your-own-orders-and-fills).

## Market data

### `GET /v1/books/{symbol}?depth=20`

`depth` is 1 to 1000, default 20.

```json
{ "symbol": "BTC-USD", "seq": 42,
  "bids": [ { "price": 6499900, "qty": 300, "orders": 2 } ],
  "asks": [ { "price": 6500100, "qty": 150, "orders": 1 } ] }
```

`seq` is the book's last event sequence number reflected in the snapshot. While the symbol is halted the answer also has `"halted": true`.

### `GET /v1/trades/{symbol}?after=117`

Each symbol numbers its trades from 1. The next trade is always one higher, also after a restart, so a jump in `trade_id` means that you missed something. The same number stands in the answer to an order, on the stream and here.

```json
{ "symbol": "BTC-USD", "last_trade_id": 118,
  "trades": [ { "trade_id": 118, "book_seq": 7, "price": 6500000, "qty": 40, "taker_side": "buy",
                "taker_order_id": 2305, "maker_order_id": 1281, "ts": 1730000000000000000 } ] }
```

- `after`: the answer begins with the trade after this one; 0 begins with the first. Without `after` you get the newest trades.
- `limit`: 1 to 1000 trades in one answer, default 100. They stand oldest first.
- `last_trade_id`: the symbol's last trade, 0 if there is none.

The engine holds the last 100,000 trades of each symbol, and above 64 symbols 6,400,000 divided by the number of symbols. `-trades` sets another number ([D091](DECISIONS.md)). If you ask for older ones you get `410 trades_dropped`, and `oldest_trade_id` in the error names the oldest one held. An answer never has a gap. An `after` above the last trade gets `404 unknown_trade`.

### WebSocket `/v1/stream`

Client messages:

```json
{ "op": "subscribe", "channels": ["trades:BTC-USD", "book:BTC-USD"] }
{ "op": "unsubscribe", "channels": ["book:BTC-USD"] }
```

Data messages (`book_snapshot`, `book_delta`, `trade`) carry the `channel`, a `seq` that counts the subscription's data messages from 1 with no gaps (subscribing again starts a new count), and `book_seq`, the book event sequence number they reflect. `subscribed`, `unsubscribed`, `halted`, `resumed` and `error` carry no `seq`; a `subscribed` acknowledgement comes before the channel's first data message.

- `book_snapshot`: the first message of a `book:` channel, with every level in `bids` and `asks`, and the symbol's `last_trade_id`.
- `book_delta`: the levels one command changed, each with its new total quantity and order count (0 removes the level): `"changes": [ { "side": "sell", "price": 6500100, "qty": 0, "orders": 0 } ]`.
- `trade`: one execution, with `trade_id`, `price`, `qty`, `taker_side`, `taker_order_id`, `maker_order_id` and `ts`.
- `subscribed` and `unsubscribed`: acknowledge a channel. For a `trades:` channel `subscribed` carries `last_trade_id`, the symbol's last trade at that moment, 0 if there is none. The channel's first trade is the one after it. While the symbol is halted `subscribed` also has `"halted": true`.
- `halted` and `resumed`: the operator has halted the channel's symbol or let it trade again, after the event `book_seq`.
- `error`: a bad message, with `code` and `message`; the connection stays open. A client message over 4 KB gets no `error`: the connection is closed with code 1009 and counted as `client` in `matching_engine_ws_disconnects_total`.

A snapshot followed by its deltas reproduces the book's levels, order counts included. A client that falls behind (1024 updates behind on a channel, over 1 MB of unsent messages apart from the largest, or over 10 s spent writing one message) is disconnected with close code 1008 and reason `slow consumer`; it reconnects and subscribes again for a fresh snapshot. On shutdown connections are closed with code 1001.

### Reconnecting without missing or doubling a trade

Keep the last trade you handled, all of it. A crash of the server's machine can lose the newest trades, whose numbers are then given out again, and so can [a disk that fails](REFERENCE.md#after-a-failed-disk).

1. Subscribe to `trades:SYMBOL` before you send your first order, and again after every connect. Queue the trades that arrive. `subscribed` gives `last_trade_id`.
2. **At the first start**, take the trade with that number as your last one: `GET /v1/trades/SYMBOL?after=<last_trade_id - 1>&limit=1`. If `last_trade_id` is 0 there is none yet. Go to step 4.
3. **After a break**, ask `GET /v1/trades/SYMBOL?after=<number of your last trade - 1>`, at least once and until you have reached `last_trade_id`. Each answer must begin with your last trade. Handle those behind it. Without a last trade, ask with `after=0` and handle all.

   If an answer begins with another trade, is empty, or is `404` or `410`, trades are lost to you. Do step 2. Then read again every order you hold as open, and every order placed or changed shortly before the break, whatever its state: [a crash](REFERENCE.md#after-a-crash) can have undone that too. If an order gets `404`:
   - After a `410` it may have ended and been forgotten. Do not send it again.
   - Otherwise the crash lost it, and its fills are void. Place it again under the same `client_id` if you still want it. If it has none, [ask the operator first](#following-without-missing-or-doubling-a-fill).
4. Handle the queue and then the stream. Skip every trade whose number is not above that of your last one.

**Your own fills** come on [a stream of their own](#your-own-orders-and-fills).

## Your own orders and fills

One stream tells an account every fill of its orders, the end of each order and each [stop order](#stop-orders) that is triggered, on every symbol. After a break it goes on where you stopped, also if the engine was killed meanwhile ([D130](DECISIONS.md)).

Open the WebSocket `/v1/stream` with your key in the handshake, as `Authorization: Bearer KEY`, and subscribe to the channel `orders`:

```json
{ "op": "subscribe", "channels": ["orders"] }
```

A browser cannot send this header with a WebSocket. Keep the key on your own server, which opens the stream and passes on to the page what it hears.

A key the engine does not have gets `401`, and without a key the subscription gets an `error` with the code `unauthorized`. The [other channels](#websocket-v1stream) work on the same connection. OE1 has no such stream, so open this one beside your session.

### Messages

```json
{ "type": "subscribed", "channel": "orders", "after": { "ACME": "17:13091606656000000000" }, "halted_symbols": ["ZETA"] }
{ "type": "events", "channel": "orders", "symbol": "ACME", "place": "19:16551606656000000000", "events": [
    { "type": "fill", "trade_id": 118, "order_id": 65536, "side": "sell", "price": 10000, "qty": 2, "filled_qty": 5, "maker": true, "ts": 1730000000000000000 },
    { "type": "order", "order": { ... order status ... }, "ts": 1730000000000000000 } ] }
{ "type": "reset", "channel": "orders", "symbol": "ACME", "place": "240:9307180540448384000", "reason": "dropped" }
{ "type": "halted", "channel": "orders", "symbol": "ACME" }
```

- `subscribing`: comes before `subscribed` if you have events on more than 256 symbols, or if more than 256 are halted. It has some of them, in the same fields `after` and `halted_symbols`. Put those of all these messages and of `subscribed` together. Only with `subscribed` do you have them all and are subscribed.
- `events`: 1 to 64 of your events on one symbol, in the order in which they happened. They come together if they happened together, or while you were behind.
- `fill`: one of your orders traded. `side` is the side of your order, and `maker` is true if it was resting. `filled_qty` is how much of the order is filled with this fill, what traded before an [amend](#patch-v1ordersid) included. `trade_id` is the number of the trade on the other routes too.
- `order`: one of your orders has ended, filled, canceled or rejected, whoever ended it. An amend to no more than has traded ends it too, `canceled` with the reason `amended`. `order` is its last [status](#order-status), and `ts` the time at which it ended.
- `triggered`: a trade has reached the stop price of one of your orders: `{ "type": "triggered", "order_id": 65536, "ts": 1730000000000000000 }`. Its fills and its end come after it. What of a limit order rests is not told: it is what the fills leave.
- `reset`: some of your events on this symbol cannot be told. [Read your orders again](#following-without-missing-or-doubling-a-fill).
- `halted` and `resumed`: the operator has halted a symbol or let it trade again. `halted_symbols` in `subscribed` names those that are halted then.

No message on this channel has over 32,768 bytes, the usual limit of some WebSocket libraries. Skip a message or an event of a type you do not know, and keep the `place` of the message if it has one.

What became of a request that opens or changes an order is in its answer. If that is lost, send the request again or read the order by its ID.

`place` says how far you have come on the symbol once you have all events of the message. The number before the colon counts your events there from 1, without a gap. Keep the last `place` of each symbol, and pass them all back after a break:

```json
{ "op": "subscribe", "channels": ["orders"], "after": { "ACME": "18:14821606656000000000", "ZETA": "4:6920000000000000000" } }
```

You then get what you missed, each event once, and after that what is new. The events of one symbol come in order, and those of two symbols in any order. Leave out a symbol you have no place of. Without `after` the stream begins now, and `subscribed` gives your places. Such a message can have up to 1 MB. A bad `after` gets an `error` with the code `invalid_after`.

You are told of a fill as soon as an order that trades is answered: once the command is in the log, and before the disk has it. A killed engine loses nothing of it. If [the machine crashes](REFERENCE.md#after-a-crash), the last fills can be undone, and you get a `reset` when you come back. An open order that had no event yet can be lost as well, and then nothing tells you. So read your open orders once after any break.

### Following without missing or doubling a fill

1. **At the first start** subscribe without `after`, keep the places of `subscribed`, then read [`GET /v1/orders`](#get-v1orderssymbolbtc-usdlimit100), every page. Note the `filled_qty` of each order.
2. **With each `triggered`** the order is no longer parked. **With each `fill`** set the filled quantity of the order to its `filled_qty`, if that is higher than what you have. Never add `qty`: the list can already hold a fill that reaches you later. **With each `order`** the order has ended, and its `filled_qty` is the last word.
3. Keep the `place` of a message together with what you made of all its events.
4. **After a break** subscribe with all your places in `after`. After `subscribed` read your open orders once, and each order that you hold as open and that is not in the list with [`GET /v1/orders/{id}`](#get-v1ordersid). If it has ended, the stream tells you of it. Go on with step 2.
5. **After a `reset`** keep its `place`, or none for that symbol if it has none. Read your open orders of that symbol, as in step 1, and take each `filled_qty` as it stands there, also if you had a higher one. Then read each order that you hold as open and that is not in the list by its ID.

**If an order gets `404`,** the engine does not know it any more. Either it has ended and the symbol has forgotten it: at 700 orders a second that end, after 2.4 minutes. Then you get a `reset` for `dropped`, which after a break can come later than the `404`. Or the machine crashed or a backup was restored, and the order is lost.

- **With a `client_id`** send the same request [again](#sending-an-order-again) if you still want the order. If it had ended in the last 24 hours, you get `409 order_finished` and nothing is placed. Then ask the operator, who has the trades.
- **Without one,** as every order over OE1, ask the operator first. If you send it again and it had ended, you have placed two.

| `reason` of a `reset` | What happened |
|---|---|
| `dropped` | You were away too long, or one command made more events than the symbol holds, which can happen while you are there: an order that sweeps the book, or one that sets off many stop orders. The symbol no longer holds all [trades](#get-v1tradessymbolafter117), [ended orders](#get-v1ordersid) and triggered ones since your place |
| `unknown_place` | You were told of events that the engine does not have: the machine crashed, or a backup was restored |
| `unknown_symbol` | The engine does not serve this symbol. Drop its place |

**If you read slowly** you fall behind, and nobody else does. Your events wait in the engine. If you stay slower than they come, you get a `reset` for `dropped` in the end, as after a long break.

- **The engine sends at most 16 messages ahead** of what you have read. If you do not get through them within 10 s, it closes the connection. So if a message takes you more than half a second, read it at once and work on it elsewhere. Come back with your places.
- **It finds that out by pings,** every 5 s and after every eighth message. WebSocket libraries answer them by themselves while you read.
- **Follow the other channels on a connection of their own.** There a client that falls behind is closed, and that would end this stream too.

**An account can have 16 streams,** and each gets everything. One more gets an `error` with the code `too_many_streams`. A connection that the network dropped without a word counts until the pings find it, so try again after 15 s.

### Cancel on disconnect

With `"cancel_on_disconnect": true` in the `subscribe` for `orders`, all open and parked orders of your account, on every symbol, are canceled when the stream breaks ([D132](DECISIONS.md)). It is in force once `subscribed` has the same field.

- **A break** is every end of the connection without an `unsubscribe` before it: you close it, it is cut, the network carries nothing for 10 to 15 s, you take longer than 10 s for [what was sent ahead](#following-without-missing-or-doubling-a-fill), the server shuts down, or [the key of its handshake is removed](#post-v1operatorreload-keys).
- **To leave your orders open,** unsubscribe from `orders`, wait for `unsubscribed`, then close.
- **With several streams** that asked for it, the last one to break cancels. A connection that the network dropped without a word counts until the pings find it.
- **If the engine is stopped or killed,** the next start cancels the orders before it takes a new one.
- The orders end with the reason `user_cancel`, as if you had canceled them. When you come back with your places, you are told of each.
- An order that reaches the engine after the break stays open, so stop sending first. It stays open too if the engine is killed before it has canceled the others. Only if the kill comes while the engine writes the break to disk, usually some milliseconds, the next start cancels all.

If the engine cannot put your wish on disk, you get an `error` in place of `subscribed`, and nothing is canceled.

### An example client

This program prints each fill and each end of an order, and goes on where it stopped, whichever breaks: the program, the network or the engine. It keeps its state in `state.json`.

- Stopped after it printed the lines of a message and before it kept the place, it prints them again. If your program must not do that, keep the place in one transaction with what you made of the event.
- Stopped while it reads the open orders for the first time, it begins again at the next start. An order that it printed as open and that ended in between then has no line for its end.
- It works on each message before it reads the next. If yours takes longer, read in one goroutine and work in another.

A test runs it against the engine ([`stream_example_test.go`](../cmd/engine/stream_example_test.go)).

```go
// Run it with: ENGINE=127.0.0.1:8080 KEY=your-key go run client.go
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/coder/websocket"
)

type order struct {
	OrderID   uint64 `json:"order_id"`
	Symbol    string `json:"symbol"`
	Status    string `json:"status"`
	FilledQty int64  `json:"filled_qty"`
}

type message struct {
	Type, Symbol, Place, Reason, Message string
	After                                map[string]string
	Events                               []event
}

type event struct {
	Type, Side string
	OrderID    uint64 `json:"order_id"`
	Price, Qty int64
	FilledQty  int64 `json:"filled_qty"`
	Order      order
}

// state is what the program knows: its places, and its open orders.
type state struct {
	Places map[string]string // nil before the first start
	Open   map[uint64]order
}

func (s *state) save() error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile("state.tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename("state.tmp", "state.json")
}

var (
	engine = os.Getenv("ENGINE")
	header = http.Header{"Authorization": {"Bearer " + os.Getenv("KEY")}}
)

func main() {
	s := &state{Open: map[uint64]order{}}
	if data, err := os.ReadFile("state.json"); err == nil {
		if err := json.Unmarshal(data, s); err != nil {
			log.Fatal(err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Fatal(err)
	}
	for { // whatever broke, come back
		log.Print(follow(s))
		time.Sleep(time.Second)
	}
}

func follow(s *state) error {
	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws://"+engine+"/v1/stream", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	subscribe := map[string]any{"op": "subscribe", "channels": []string{"orders"}}
	if s.Places != nil {
		subscribe["after"] = s.Places
	}
	data, err := json.Marshal(subscribe)
	if err != nil {
		return err
	}
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		return err
	}
	places := map[string]string{} // where a first start begins
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var m message
		if err := json.Unmarshal(data, &m); err != nil {
			return err // the connection was cut in the middle of a message
		}
		switch m.Type {
		case "subscribing", "subscribed":
			maps.Copy(places, m.After)
			if m.Type == "subscribing" {
				continue // the rest follows
			}
			if s.Places != nil {
				err = s.readOrders("", true)
			} else if err = s.readOrders("", false); err == nil {
				s.Places = places
				fmt.Println("following")
			}
			if err != nil {
				return err
			}
		case "events":
			for _, e := range m.Events {
				s.take(m.Symbol, e)
			}
		case "reset":
			fmt.Printf("%s: %s, reading the orders\n", m.Symbol, m.Reason)
			if err := s.readOrders(m.Symbol, false); err != nil {
				return err // the same place gets the same reset
			}
			delete(s.Places, m.Symbol)
		case "error":
			return errors.New(m.Message)
		}
		if m.Place != "" {
			s.Places[m.Symbol] = m.Place
		}
		if err := s.save(); err != nil {
			return err
		}
	}
}

func (s *state) take(symbol string, e event) {
	switch e.Type {
	case "fill":
		o := s.Open[e.OrderID]
		o.OrderID, o.Symbol = e.OrderID, symbol
		o.FilledQty = max(o.FilledQty, e.FilledQty)
		s.Open[e.OrderID] = o
		fmt.Printf("order %d: %s %d at %d, %d filled\n", e.OrderID, e.Side, e.Qty, e.Price, o.FilledQty)
	case "order":
		delete(s.Open, e.Order.OrderID)
		fmt.Printf("order %d is %s, %d filled\n", e.Order.OrderID, e.Order.Status, e.Order.FilledQty)
	}
}

// readOrders reads the open orders of symbol, or of all if it is empty, and
// looks up those that were open and no longer are. After a break that the
// stream goes on from, it tells of what happened, and readOrders only finds
// orders that the engine does not know any more.
func (s *state) readOrders(symbol string, goesOn bool) error {
	open := map[uint64]bool{}
	for next := ""; ; {
		var page struct {
			Orders []order
			Next   string
		}
		query := url.Values{"limit": {"1000"}}
		if symbol != "" {
			query.Set("symbol", symbol)
		}
		if next != "" {
			query.Set("after", next)
		}
		if _, err := get("/v1/orders?"+query.Encode(), &page); err != nil {
			return err
		}
		for _, o := range page.Orders {
			open[o.OrderID] = true
			if !goesOn {
				s.Open[o.OrderID] = o // now, as the next page may not come
				fmt.Printf("order %d is open, %d filled\n", o.OrderID, o.FilledQty)
			}
		}
		if next = page.Next; next == "" {
			break
		}
	}
	for id, was := range s.Open {
		if open[id] || (symbol != "" && was.Symbol != symbol) {
			continue
		}
		var o order
		found, err := get(fmt.Sprintf("/v1/orders/%d", id), &o)
		switch {
		case err != nil:
			return err
		case !found:
			fmt.Printf("order %d is not known any more\n", id)
		case goesOn:
			continue
		default:
			fmt.Printf("order %d is %s, %d filled\n", id, o.Status, o.FilledQty)
		}
		delete(s.Open, id)
	}
	return nil
}

// get reports whether the engine knows what path names.
func get(path string, into any) (found bool, err error) {
	req, err := http.NewRequest(http.MethodGet, "http://"+engine+path, nil)
	if err != nil {
		return false, err
	}
	req.Header = header
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return true, json.NewDecoder(res.Body).Decode(into)
	case http.StatusNotFound:
		return false, nil
	}
	return false, errors.New(res.Status)
}
```

## The operator

The operator is whoever runs the engine: it settles the trades and looks after the market. It has keys of its own and a port of its own, which `-operator-addr` opens ([D090](DECISIONS.md)):

```bash
bin/engine keygen -keys keys/keys operator keys/operator.key
bin/engine -keys keys/keys -symbols ACME,ZETA -operator-addr 127.0.0.1:8081
```

[In a container](REFERENCE.md#in-a-container) the port must be published too. The routes below are on that port only, and only an operator's key opens them. Any other key gets `401 unauthorized`. An operator's key has no account and gets the same answer on the other routes and over OE1. So whoever steals a trading key can act for its account and see what that account sees, and nothing here. This port has no TLS either: keep it on the machine itself or on a network you trust.

### `GET /v1/operator/trades/{symbol}?after=117&wait=30`

The trades after number 117, oldest first, each with the accounts of both orders:

```json
{ "symbol": "ACME", "last_trade_id": 118, "oldest_trade_id": 1,
  "trades": [ { "trade_id": 118, "book_seq": 7, "price": 10000, "qty": 2, "taker_side": "buy",
                "taker_order_id": 131072, "maker_order_id": 65536, "ts": 1730000000000000000,
                "taker_account": 2, "maker_account": 1 } ] }
```

- `after`: required. The number of the last trade you have, 0 for none.
- `wait`: up to this many seconds, at most 60, the engine holds the request until there is a trade to answer with. Default 0. If none comes the answer has no trades.
- `limit`: 1 to 1000 trades in one answer, default 100.
- `oldest_trade_id`: the oldest trade you can still ask for.

One loop for each symbol follows the trades live and closes the gap after a break. No trade is missing and none is there twice:

1. Take the number of the last trade you have stored, 0 at the first start.
2. Ask for the trades after it, with `wait=30`.
3. Store them, and go on with step 1.
4. If the answer is `410 trades_dropped`, some of the trades you lack are no longer held, and asking again does not bring them back. Note the gap, and go on with step 2 from `oldest_trade_id - 1`, with the `oldest_trade_id` in the error. A loop that begins at 0 meets this when the symbol has made more trades than it holds.

**A trade you are given is final.** The engine answers once the trade is on disk, so a crash of the machine does not undo it. By default that is about 10 ms after it was made, and [longer with many symbols](REFERENCE.md#after-a-crash). A [restored backup](REFERENCE.md#backup-and-restore) can lack it. So can the engine after a disk has failed and only the engine was restarted, where [a start does not compare the log with the disk](REFERENCE.md#after-a-failed-disk). The trades on the public routes come sooner and [can be undone](#reconnecting-without-missing-or-doubling-a-trade).

**Do not stay away too long.** Each symbol holds its last 100,000 trades, and fewer above 64 symbols. If you ask for one that is gone you get `410 trades_dropped`, never a list with a gap. One command that makes more trades than are held, as an order that sweeps the book can, has the same effect, however closely you follow. The distance from your last trade to `oldest_trade_id` says how much room is left. Set `-trades` to the trades a second of your busiest symbol, times the longest break in seconds that you want to survive: 50 trades a second and an hour make 180,000. [What they cost](REFERENCE.md#memory-and-open-files).

Once a symbol's log has failed the answer is `500 log_failed`, as the last trades may not be on disk. Go on after the restart with the trade you have.

### `POST /v1/operator/cancel`

Cancels open orders, whoever placed them ([D092](DECISIONS.md)):

| Body | Cancels every open order |
|---|---|
| `{ "account": 7, "symbol": "ACME" }` | of account 7 on ACME |
| `{ "account": 7 }` | of account 7, on every symbol |
| `{ "symbol": "ACME" }` | on ACME, of every account |

`200 OK` with `{ "canceled": 412 }`, once the cancels are on disk. Every order that was open or parked when the request arrived has then gone: canceled, or filled just before. An order placed later stays. To clear an account for good take its keys out of the keys file and [reload it](#post-v1operatorreload-keys) first, and to clear a symbol [halt it](#post-v1operatorhalt-and-post-v1operatorresume) first.

- Each order is canceled by a command of its own. Other clients' orders and cancels go on between them. Canceling 100,000 orders took 0.2 s.
- The owner finds the order `canceled` with the reason `operator_cancel`. The stream shows the levels change as for any cancel.
- After an error, which also says how many orders were `canceled`, or without an answer, send the request again. It cancels what is left.
- These cancels are not in `matching_engine_cancels_total`, which counts what clients ask for.

### `POST /v1/operator/halt` and `POST /v1/operator/resume`

`{ "symbol": "ACME" }` halts one symbol, or lets it trade again ([D093](DECISIONS.md)). `200 OK` with `{ "symbol": "ACME", "halted": true }`, once it is on disk. Halting a halted symbol changes nothing. After `log_failed` a halt can be in effect all the same, also after the restart, and so can its end: look at `halted` in the [book](#get-v1bookssymboldepth20).

While a symbol is halted:

- **New orders** of every type and **amends** get `409 halted`. Nothing is applied, and the `client_id` of an order stays free: use [the same one](#what-an-answer-says) when you send again. A retry of an order placed or amended before the halt still gets that order.
- **Cancels** go through, the operator's too.
- **`/healthz`** stays `ok` and names the symbol: `{"status":"ok","halted":["ACME"]}`. The book has `"halted": true`, and the stream says `halted` and later `resumed`.
- **A restart** leaves it halted, and the start log names it.

Orders sent before the halt can still trade until the answer arrives, as they stand before it in the queue. The book keeps its orders, and the parked ones stay too. To take them out as well, [cancel them](#post-v1operatorcancel) once the symbol is halted.

### `POST /v1/operator/reload-keys`

Has the engine read the file of `-keys` again, without a restart ([D144](DECISIONS.md)). It takes no body. [A leaked key](REFERENCE.md#a-leaked-key) and [another account](REFERENCE.md#in-a-container) have the commands around it.

```json
{ "keys": 3, "added": 1, "removed": 1, "accounts_without_key": [2] }
```

- `keys`: how many the engine has now. `added` and `removed`: how many it did not have before, and how many are gone. If `keys` is lower than you expect, the file was cut short: mend it and ask again.
- `accounts_without_key`: all accounts that have open or parked orders and no key, whenever they lost it ([D162](DECISIONS.md)). To see them at any time, ask for a reload with the file as it is. Their orders stay and can still trade, a stop order too, since a new key gives the account all of them back. If they should go, [cancel them](#post-v1operatorcancel). The log of a start warns of these accounts too, with their number and the first ten.

**Once the answer is there, nothing more is taken from a removed key** ([D145](DECISIONS.md)):

- A request with it gets `401`, also one that was sent before and whose body came later.
- A WebSocket whose handshake presented it is closed with code 1008 and the reason `key removed`. An OE1 connection that logged in with it is closed too, and the session can be [resumed](#disconnects) with another key of the account.
- If such a stream had asked for [cancel on disconnect](#cancel-on-disconnect), this is a break. The orders that go with it are gone when the answer is there, unless the log of their symbol has failed, and those placed after it stay.

**What you can still see after the answer:**

- **An OE1 command that was in its symbol's queue** is done, some milliseconds later and before anything that you send after the answer. So orders of that key can be open, also after such a break. A [cancel](#post-v1operatorcancel) of the account's orders takes them all.
- **A connection that is not quite gone.** An OE1 client can read for about 0.1 s more what was sent to it before. A WebSocket whose client reads nothing stays open for up to 15 s. Nothing that either sends is done.

**The answer takes** some milliseconds, 0.2 s if 100,000 orders have to be canceled, and up to 5 s if a client with the removed key does not read the answer to a request of its own. While the disk stands still it may not come at all, nor to a second reload. The new keys work and the removed one gets `401` before the answer, and requests with other keys go on.

Keys that stay in the file notice nothing, and neither do their connections. So to change a key without a break, add the new one, reload, move the clients, take the old one out and reload again.

**`409 keys_refused`** says what is wrong, with the number of the line if it is in one, and the engine keeps the keys it has. A file that is missing, cannot be read, is empty or has a line of over 64 KB has no such number. The same answer comes to a file without a key of the operator's, as nobody could reload after that. Mend the file soon: the engine does not start with it either.

An operator's key that is no longer in the file can ask for the reload that ends it.

## Binary order entry (OE1)

OE1 is a binary protocol for sending orders, amends and cancels over a persistent TCP session in fixed-length frames ([D041](DECISIONS.md)). The engine serves it on a listener of its own when started with `-oe-addr`, for example `-oe-addr 127.0.0.1:9000`; without the flag there is none. Like the HTTP API it has no TLS of its own ([nginx](REFERENCE.md#tls) can do it). A session logs in with a key, as a REST request sends one, and its orders belong to the key's account. Depth, order status, trade numbers and market data stay on REST and WebSocket.

**What this version serves:** logging in to a new session or resuming one, `NewOrder`, `Amend`, `Cancel`, `Ping`, `Heartbeat` and `Logout`. Only `too_many_sessions` is not sent.

**[Stop orders](#stop-orders) are placed and amended over REST.** A session can cancel one by its ID, and its `Amend` of one that is parked gets the status `amend_mismatch`. A session is not told of an order that REST placed, also not when it is triggered or trades. It learns of it on [the stream `orders`](#your-own-orders-and-fills), as of any fill of a resting order.

### Frames

Every frame is `length u16 | type u8 | body`, all integers little-endian. `length` counts the type byte and the body, and each type has one body size. The server closes the connection on a frame whose length is not the one its type has, or whose type it does not take. Padding is sent as zeros and ignored on receipt.

Client to server:

| Type | Frame | Body | Bytes |
|---|---|---|---|
| `K` | Login | version u16, session u64, next_server_seq u64, key in 32 bytes | 53 |
| `N` | NewOrder | client_seq u64, symbol u8, side u8, type u8, tif u8, price i64, qty i64 | 31 |
| `C` | Cancel | client_seq u64, order_id u64 | 19 |
| `R` | Amend | client_seq u64, order_id u64, price i64, qty i64, amend u32 | 39 |
| `P` | Ping | client_seq u64, 20 bytes of padding | 31 |
| `H` | Heartbeat | none | 3 |
| `O` | Logout | none | 3 |

Server to client:

| Type | Frame | Body | Bytes |
|---|---|---|---|
| `A` | LoginAccepted | session u64, next_server_seq u64, last_client_seq u64 | 27 |
| `J` | LoginRejected | reason u8 | 4 |
| `Y` | Symbol | index u8, name in 32 bytes padded with zeros | 36 |
| `E` | Event | server_seq u64, client_seq u64, event (64 bytes) | 83 |
| `D` | Done | server_seq u64, client_seq u64, status u8, reason u8, order_id u64, order_state u8 | 30 |
| `Q` | Pong | client_seq u64, 19 bytes of padding | 30 |
| `H` | Heartbeat | none | 3 |
| `Z` | EndOfSession | none | 3 |

An event is `seq u64, ts i64, type u8, side u8, reason u8, level_side u8, level_orders u32, order_id u64, maker_id u64, price i64, qty i64, level_qty i64`: the fields of an event in a REST reply, 0 where the REST reply omits one. An `amended` event has its `remaining_qty` in the place of maker_id, and it is `requeued` if level_side is 0. Enumerations have the numbers of package `book`, which never change (D008):

- `side` and `level_side`: buy 1, sell 2. `type` of an order: limit 1, market 2. `tif`: gtc 1, ioc 2, fok 3, post_only 4.
- `type` of an event: accepted 1, rejected 2, trade 3, rested 4, canceled 5, amended 6, dequeued 7. Parked 8 and triggered 9 are not sent over OE1.
- `reason`: none 0, invalid_command 1, invalid_order_id 2, invalid_side 3, invalid_type 4, invalid_tif 5, market_gtc 6, invalid_price 7, invalid_qty 8, unexpected_field 9, duplicate_order_id 10, unknown_order 11, fok_unfillable 12, user_cancel 13, ioc_remainder 14, operator_cancel 15, self_trade 16, amended 17, would_trade 18. Invalid_stop_price 19, stop_reached 20 and amend_mismatch 21 are not sent over OE1. A later version may add numbers at the end.

### Sessions

The first frame on a connection must be `Login`, with version 2, the key and session 0 to open a new session. The server answers `LoginAccepted` with the session's number, a random nonzero 64-bit value, so that a number from before an engine restart is not taken for a new session, next_server_seq 1 and last_client_seq 0, then one `Symbol` frame per configured symbol in index order; the index is in the low bits of each of the symbol's order IDs ([D065](DECISIONS.md)). As the index is one byte here, the engine refuses `-oe-addr` with more than 256 symbols ([D067](DECISIONS.md)). `LoginRejected` says why a login was refused, and the server then closes the connection: bad_version 1, unknown_session 2, replay_lost 3 (the output the client missed is no longer held), too_many_sessions 4, bad_key 5 (the key is not one the engine has). A Login of version 1, type `L` with a body of 18 bytes and no key, gets bad_version. This version sends all but too_many_sessions, and has no limit on sessions: a session without a connection holds up to about 1.5 MB for 60 s.

`client_seq` starts at 1 in a session and rises by one with each `NewOrder`, `Amend`, `Cancel` and `Ping`. A frame whose number is not above the last one taken is a resend and is dropped; a number that skips one closes the connection. `server_seq` starts at 1 and numbers every `Event` and `Done` of the session. A `Ping` is answered with a `Pong` of the same client_seq without reaching the engine; a `Pong` has no server_seq.

Either side sends `Heartbeat` after 1 s without sending anything, and the server closes a connection on which nothing has arrived for 15 s. `Logout` ends the session: the server answers every command it has taken, sends all it holds for the client, then closes the connection; frames after the `Logout` are not read. When the server shuts down, it answers the commands it has taken, and until the last of them is answered it answers every command that arrives with `Done` shutting_down; it then sends `EndOfSession` and closes the connection, and sends `EndOfSession` only then. Frames that arrive after `EndOfSession` are not read either, and TCP can answer unread frames with a reset instead of a close: a client that sends after its `Logout` or during a shutdown may lose what it had not yet read, a shutdown's `EndOfSession` included.

### Commands and replies

A `NewOrder` is `POST /v1/orders` without `client_id`, naming its symbol by index and with every field required: a tif of 0 is invalid, where REST would take a default. A `Cancel` is `DELETE /v1/orders/{id}`, and an `Amend` is `PATCH /v1/orders/{id}`. Commands of one session for one symbol are applied in the order sent. The reply to a command is one `Event` frame per event in the REST reply, in book order, then one `Done`; the frames of one command come together, and a reply that holds no events, as the 404 and 409 answers and that to an amend sent again hold none, is a `Done` alone. Replies are matched to commands by client_seq: replies to commands for different symbols, and the `Done` that the server gives at once to a command it did not queue (`invalid`, `unknown_symbol`, `unknown_order`, `internal`, `busy`, `shutting_down`), can come in another order than the commands were sent. `Done.status` matches the REST answer one to one:

| `status` | REST answer |
|---|---|
| ok 1 | 200 |
| invalid 2 | 400 with a validation reason, which `Done.reason` carries, also for an order outside the symbol's limits; nothing was applied |
| unknown_symbol 3 | 404 `unknown_symbol` |
| unknown_order 4 | 404 `unknown_order` |
| order_finished 5 | 409 `order_finished` |
| internal 6 | 500 `internal` |
| log_failed 7 | 500 `log_failed` without `order`: not applied, but if the log could not be read back either it can take effect with the restart, so look at `GET /v1/orders` before you send an order again |
| log_failed_applied 8 | 500 `log_failed` with `order`: applied, but its log record may not be durable |
| busy 9 | 503 `busy`: the symbol's queue was full, and nothing was queued |
| shutting_down 10 | 503 `shutting_down` |
| halted 11 | 409 `halted` |
| amend_stale 12 | 409 `amend_stale` |
| would_trade 13 | 409 `would_trade` |
| amend_mismatch 14 | 409 `amend_mismatch` |

`order_id` is the new order's ID, also when it failed validation (its ID was taken), or the ID the cancel or the amend named; 0 if the command got no ID. `order_state` is the order's status after the command, open 1, filled 2, canceled 3 or rejected 4, and 0 if the REST answer holds no order, as a 409 does. For any status but invalid, `reason` is the reason in that order status (`user_cancel`, `amended`, `ioc_remainder`, `fok_unfillable`, `self_trade`, `would_trade`), or 0.

### Disconnects

Orders stay on the book when a connection closes. To have them canceled, open [a stream that asks for it](#cancel-on-disconnect) beside the session. An engine restart ends every session, and the outcome of a command whose `Done` never arrived is then unknown. A client that must be able to retry an order across a restart sends it over REST with a `client_id`. An `Amend` can be sent again in any session: its number keeps it from being done twice.

A session is kept for 60 s after its connection ends, whatever ended it other than `Logout` and shutdown. A client that reconnects within that time resumes it: it logs in with a key of the account that opened the session, the session and the next server_seq it expects. The server answers `LoginAccepted` with that number as next_server_seq and the last client_seq it took, then sends every `Event` and `Done` the client missed, then live traffic. The `Symbol` frames are not sent again, and a `Pong` lost with a connection is not either. The client sends again its own frames above that client_seq; each command is then applied once and answered once. An accepted `Login` for a session whose connection is still attached takes it over, and the server closes the earlier connection. The server holds the last 1 MB of a session's `Event` and `Done` frames. A `Login` that names no session held, a session another account opened, or a session that a `Logout` or a shutdown is ending, or that has a next_server_seq of 0 or above the next one the session will send, gets `LoginRejected` with `unknown_session`. One below the oldest frame held gets `replay_lost`, and the client can look up the order IDs it knows with `GET /v1/orders/{id}`. A refused `Login` leaves the session and its connection as they were.

### Flow control

A session whose unsent output passes 1 MB, or whose output takes over 10 s to write, is disconnected as a slow consumer. The frames a resume replays do not count towards the 1 MB. A client may put any number of frames in one write, and the server writes everything ready for a session in one write, without waiting for more.

A full symbol queue is answered with `Done` busy at once, and the server stops reading from a session that has 1,024 `NewOrder`, `Amend` and `Cancel` frames taken and not yet answered, so TCP holds the client back. A command answered at once holds no place once it is answered, and a `Ping` takes none.

## Operations

- `GET /`: a page that follows the book and trades of the server's first symbol over the stream; `/?symbol=ETH-USD` picks another.

- `GET /healthz`: `200 {"status":"ok"}`, or `503 {"status":"shutting_down"}` once shutdown has begun. From then on new orders, amends, cancels and WebSocket connections get `503 shutting_down`. Once a symbol's command log has failed, the answer is `200 {"status":"degraded","log_failed":["BTC-USD"]}`: that symbol takes no more orders, amends or cancels until a restart, and the others serve as before. While a symbol's last snapshot has failed, the answer is `200 {"status":"degraded","snapshot_failed":["BTC-USD"]}`: the symbol serves as before and keeps the log the snapshot would have replaced, its next sealed segment brings another try, and a snapshot that succeeds brings back `ok` ([D073](DECISIONS.md)). While files a durable snapshot of a symbol covers could not be removed, the answer is `200 {"status":"degraded","removal_failed":["BTC-USD"]}`: the symbol serves as before, its next snapshot tries again and brings back `ok` once none is left, and the next start removes any still there ([D074](DECISIONS.md)). While order IDs cannot be reserved (for example on a full disk), the answer is `200 {"status":"degraded","order_ids_failed":true}`: new orders get `500 internal` on every symbol, amends, cancels and queries are served, and the first order whose reservation succeeds brings back `ok`. Symbols the operator has halted are named in `halted`, whatever the status.
- `GET /metrics`: Prometheus metrics. Four requests are answered at once; one more gets `503` with a line of plain text. Whoever can read them can tell in a quiet hour, from the counts of cancels and amends, that a symbol has [stop orders](#stop-orders). If your clients should not, refuse the path in a proxy before the port.

| Metric | Type | Labels |
|---|---|---|
| `matching_engine_orders_total` | counter | `symbol`, `result`: `accepted`, `rejected`, `invalid`, `busy`, `halted`, `retried`, `failed` |
| `matching_engine_amends_total` | counter | `symbol`, `result`: `amended`, `rejected`, `stale`, `unknown`, `finished`, `invalid`, `busy`, `halted`, `retried`, `failed` |
| `matching_engine_cancels_total` | counter | `symbol`, `result`: `canceled`, `unknown`, `finished`, `busy`, `failed` |
| `matching_engine_trades_total` | counter | `symbol` |
| `matching_engine_queue_length` | gauge | `symbol` |
| `matching_engine_open_orders` | gauge | `symbol`; the orders in the book, without the parked ones |
| `matching_engine_client_ids` | gauge | `client_id`s that name an order, of all symbols |
| `matching_engine_data_dir_bytes` | gauge | Size of the files in the data directory |
| `matching_engine_clock_steps_total` | counter | Times the system clock [jumped](REFERENCE.md#if-the-clock-jumps) |
| `matching_engine_log_failed` | gauge | `symbol`; 1 once its command log has failed |
| `matching_engine_snapshot_failed` | gauge | `symbol`; 1 while its last snapshot has failed |
| `matching_engine_removal_failed` | gauge | `symbol`; 1 while the files its last snapshot covers could not be removed |
| `matching_engine_start_time_seconds` | gauge | Unix time of the engine's start. A later change of the clock does not move it, as it does `process_start_time_seconds` |
| `matching_engine_build_info` | gauge | `version`; always 1 |
| `matching_engine_order_ids_failed` | gauge | 1 while reserving order IDs fails |
| `matching_engine_log_fsync_duration_seconds` | histogram | `symbol` |
| `matching_engine_http_request_duration_seconds` | histogram | `route`, `code` |
| `matching_engine_ws_connections` | gauge | |
| `matching_engine_ws_disconnects_total` | counter | `reason`: `client`, `shutdown`, `write_failed`, and for slow consumers `slow_consumer_updates`, `slow_consumer_bytes`, `slow_consumer_write`; `no_pong` for a client of the channel `orders` that answered no ping; `key_removed` for one whose [key was removed](#post-v1operatorreload-keys) |

The Go runtime and process metrics (`go_*`, `process_*`) are served too.

The four counters of orders, amends, cancels and trades count REST requests and OE1 commands by the same rules, and a command is counted before its answer is sent. An OE1 command is counted once: a frame sent again and a frame replayed on a resume are not counted again, and a command the engine answers is counted even if its session has no connection left or has ended. `rejected` counts orders and amends the book refused (for example `fok_unfillable`, `would_trade` and `stop_reached`); `retried` counts orders answered by the order their `client_id` already names and amends whose order has what they ask for, and `invalid` includes `client_id_reused` and `too_many_stops`; `failed` counts commands not applied because of a log failure or shutdown, and REST requests not applied because the server saw the client's connection closed before it queued the command. A command that took effect counts as `accepted`, `rejected`, `amended` or its cancel result even if its log then failed. Requests that name no configured symbol are not counted, nor is an amend or a cancel of an ID whose counter the engine has not issued yet ([D019](DECISIONS.md)). Any other goes to the symbol whose index the ID holds, even if that symbol did not issue it: it is written to that symbol's command log, answered `404 unknown_order`, and counted there as `unknown`.
