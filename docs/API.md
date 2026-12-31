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

The engine takes the keys it accepts from `-keys FILE`, one `ACCOUNT SHA256` line per key, and does not start without it. A line with the word `operator` in place of the account is a key of [the operator's](#the-operator). `engine keygen -keys FILE ACCOUNT KEYFILE` writes a new key to KEYFILE, readable by its owner only, and adds its line to FILE; run again, it changes nothing, and it does not put back a key whose line was taken out of FILE ([a leaked key](REFERENCE.md#a-leaked-key)). Use only keys that `keygen` has made. One that you make up can be guessed, and the engine cannot tell. loadgen reads its key from `-key-file`. An account may have several keys, and the engine reads them only when it starts. There is no TLS, so a key crosses the network in clear.

## Errors

Every error has the same shape:

```json
{ "error": { "code": "invalid_qty",
             "message": "engine: invalid command: invalid_qty: the quantity is 1 to 1000000000 lots" } }
```

| Status | Codes | Meaning |
|---|---|---|
| 400 | `bad_request`, `invalid_order_id`, `invalid_client_id`, `invalid_depth`, `invalid_after`, `invalid_limit`, `invalid_wait`, `invalid_account`, and every validation reason (`invalid_side`, `invalid_type`, `invalid_tif`, `market_gtc`, `invalid_price`, `invalid_qty`) | The request is malformed or invalid; nothing was applied |
| 401 | `unauthorized` (with `WWW-Authenticate: Bearer`) | The route needs a key the engine has; nothing was read or applied |
| 404 | `unknown_symbol`, `unknown_order`, `unknown_trade`, `not_found` | No such symbol, order, trade or route |
| 405 | `method_not_allowed` | The route does not take this method; see `Allow` |
| 409 | `order_finished` and `client_id_reused`, with `order_id` in the error, `amend_stale`, `would_trade`, `halted` | `order_finished`: the caller's own order is filled, canceled or rejected. `client_id_reused`: the `client_id` names another order; nothing was applied. `halted`: [the symbol is halted](#post-v1operatorhalt-and-post-v1operatorresume) and takes no new orders and no amends; nothing was applied. `amend_stale` and `would_trade`: [the amend](#patch-v1ordersid) is not the next of its order, or would make a `post_only` order trade; nothing was applied. Before you send again after `halted`, read [what an answer says](#what-an-answer-says) |
| 410 | `trades_dropped`, with `oldest_trade_id` in the error | Some of the trades asked for are no longer held |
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
- `qty`: 1 to 1,000,000,000.
- `client_id`: optional, at most 64 bytes, echoed back in order status. It makes a retry safe (see below).
- The body is one JSON object. Field names are case-sensitive; unknown and repeated fields are rejected.

`200 OK` once the order has been matched, with the order's status and the events it produced:

```json
{ "order": { ... order status ... }, "events": [ ... events ... ] }
```

A FOK order that cannot fill in full also returns `200`, with `"status": "rejected"` and `"reason": "fok_unfillable"`, and so does a `post_only` order that would trade, with `"reason": "would_trade"`. An order that stops [at one of its own account](#orders-of-one-account) returns `200` too. Look at `status`, not only at the 200.

#### Sending an order again

Give each order a `client_id` of its own. If a request times out or the connection breaks, send the same request again. Within an account a `client_id` names one order, also across restarts, while the order is open and for 24 hours after it has ended ([D063](DECISIONS.md), [D079](DECISIONS.md)). A retry in that time places nothing:

- It gets `200` with the order's current status and no events.
- It gets `409 order_finished` if the order has finished and its status has been forgotten (see [`GET /v1/orders/{id}`](#get-v1ordersid)). `order_id` in the error is its ID.
- It gets `409 client_id_reused`, with `order_id` too, if the symbol, side, type, tif, price or qty differs from those the order was placed with. An amend does not change that, so send the first request again as it was.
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

A refused amend changes nothing. One gets its number used up:

- `409 would_trade`: the order is `post_only`, and the price would make it trade. The same amend sent again gets the same answer, also once the price would no longer reach the other side. The message says which number is the next.

After the others the number is still the next:

- `409 amend_stale`: the number is not the next. The message says which one is.
- `400 invalid_price`, `400 invalid_qty` and `409 halted`: as for a new order.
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

`200 OK` with the caller's own open orders, each in the shape of `GET /v1/orders/{id}`:

```json
{ "orders": [ { ... order status ... } ], "next": "BTC-USD:1042" }
```

- `symbol`: optional; without it the list covers every symbol, in the server's order.
- `limit`: 1 to 1000 orders in one answer, default 100.
- `after`: where to go on. Pass back the `next` you were given, unchanged, with the same `symbol`; do not compose one yourself. The last page has no `next`, and it may be empty.

Within a symbol the orders stand in the order they came to rest. An order that stays open while you read the pages is in them exactly once, also if the engine restarts in between. One that goes to the back of a queue meanwhile, by an amend, can come a second time: the later one counts. Each symbol's part of a page is exact for one moment, and the whole list is not one moment: an order that is placed or finishes while you read may be in it or not.

A page of 100 holds up the matching of its symbol for about 4 µs and a page of 1,000 for about 40 µs, measured with 100,000 open orders of one account ([D077](DECISIONS.md)). A list over all symbols asks each symbol in turn, which took 22 ms with 9,900 symbols, so name the symbol if you have thousands.

### `DELETE /v1/orders/{id}`

`200 OK` with the order's final status (`"status": "canceled"`) and the events. Only the account that placed an order can cancel it. `409 order_finished` if it is the caller's own order and no longer rests. `404 unknown_order`, with the same body, for any other order: one placed by another account, resting or not, one never issued, or one whose status has been forgotten. A cancel answered 404 or 409 changes nothing: it makes no event and the book's `seq` stays ([D061](DECISIONS.md)).

### `GET /v1/orders/{id}`

`200 OK` with the order status. Resting orders are always found; each symbol remembers its most recently finished orders, 100,000 of them up to 256 symbols and 25,600,000 divided by the number of symbols above that ([D067](DECISIONS.md)). Another account's order gets `404 unknown_order`, the answer for an order that does not exist.

### Order status

```json
{ "order_id": 2305, "symbol": "BTC-USD", "client_id": "c-001",
  "side": "buy", "type": "limit", "tif": "gtc", "price": 6500000,
  "qty": 150, "filled_qty": 40, "remaining_qty": 110, "amends": 0,
  "status": "open", "reason": "", "ts": 1730000000000000000 }
```

- `price`, `qty`: as the last amend left them, if there is one. An amend to no more than has traded ends the order and leaves both as they were.
- `amends`: the number of the last amend that was done or got `would_trade`, 0 before the first. The next amend has the number after it.
- `status`: `open` (resting, possibly partly filled), `filled`, `canceled` (by the user or the operator, by an amend to no more than has traded, the unfilled part of an IOC or market order, or what was left of an order that reached one of its own account) or `rejected`.
- `reason`: why it was canceled or rejected (`user_cancel`, `operator_cancel`, `amended`, `ioc_remainder`, `self_trade`, `fok_unfillable`, `would_trade`), otherwise empty.
- `remaining_qty`: what is still resting; 0 once the order has finished.
- `ts`: when the order was placed, in Unix nanoseconds, set by the engine. An amend does not change it.

### Events

The events of one command, in order, as defined in `book/doc.go`:

```json
{ "seq": 7, "ts": 1730000000000000000, "type": "trade", "order_id": 2305,
  "maker_id": 1281, "trade_id": 118, "side": "buy", "price": 6500000, "qty": 40,
  "level_side": "sell", "level_qty": 0, "level_orders": 0 }
```

`type` is `accepted`, `rejected`, `trade`, `rested`, `canceled`, `amended` or `dequeued`. Fields a type does not use are omitted. `trade_id` numbers the symbol's trades (see [Trades](#get-v1tradessymbolafter117)). An event that changed a price level carries `level_side`, `level_qty` and `level_orders`, the level's total quantity and order count after the event at `price`; the three are always present together, even when 0.

`amended` begins the events of an amend, unless it ends the order, which is `canceled`:

```json
{ "seq": 12, "ts": 1730000000000000000, "type": "amended", "order_id": 2305, "side": "buy",
  "price": 6500100, "qty": 120, "remaining_qty": 80, "requeued": true }
```

`price` and `qty` are the new ones, and `remaining_qty` is what is open of it before the trades that may follow. With `"requeued": false` the order kept its place, and the event has the level. With `true` a `dequeued` follows, for the level it left and the quantity it had there, then its trades, and then `rested`, `canceled` with `self_trade`, or nothing if it filled.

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
   - Otherwise the crash lost it, and its fills are void. Place it again under the same `client_id` if you still want it. If it has none, [see first what has traded of it](#following-without-missing-or-doubling-a-fill).
4. Handle the queue and then the stream. Skip every trade whose number is not above that of your last one.

**Your own fills** come on [a stream of their own](#your-own-orders-and-fills).

## Your own orders and fills

One stream tells an account every fill of its orders and the end of each order, on every symbol. After a break it goes on where you stopped, also if the engine was killed meanwhile ([D130](DECISIONS.md)).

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
- `reset`: some of your events on this symbol cannot be told, or were undone. [Put your ledger right](#following-without-missing-or-doubling-a-fill).
- `halted` and `resumed`: the operator has halted a symbol or let it trade again. `halted_symbols` in `subscribed` names those that are halted then.

No message on this channel has over 32,768 bytes, the usual limit of some WebSocket libraries. Skip a message or an event of a type you do not know, and keep the `place` of the message if it has one.

What became of a request that opens or changes an order is in its answer. If that is lost, send the request again or read the order by its ID.

`place` says how far you have come on the symbol once you have all events of the message. The number before the colon counts your events there from 1, without a gap. Keep the last `place` of each symbol, and pass them all back after a break:

```json
{ "op": "subscribe", "channels": ["orders"], "after": { "ACME": "18:14821606656000000000", "ZETA": "4:6920000000000000000" } }
```

You then get what you missed, each event once, and after that what is new. The events of one symbol come in order, and those of two symbols in any order. Leave out a symbol you have no place of: it begins with your first event there, and with `{}` all do. Without `after` the stream begins now, and `subscribed` gives your places. Such a message can have up to 1 MB. A bad `after` gets an `error` with the code `invalid_after`.

You are told of a fill as soon as an order that trades is answered: once the command is in the log, and before the disk has it. A killed engine loses nothing of it. If [the machine crashes](REFERENCE.md#after-a-crash), the last fills can be undone, and you get a `reset` when you come back. An order that had no event yet can be lost as well, also one that traded by the answer to your request, and then nothing tells you. So take your position from the stream alone, and read your open orders once after any break.

### Following without missing or doubling a fill

**Keep a ledger of your own trades and add it up: that is your position.** A trade has the same number and time wherever you read it, so you can tell whether you have it and whether it still holds. The `filled_qty` of an order has neither, and the stream, the list and an answer can each be ahead of the others.

Keep on disk:

| | |
|---|---|
| **The ledger** of each symbol | A row for each side of a trade that is yours: `trade_id`, `ts`, `order_id`, side, `price`, `qty`, and whether a `fill` told you of it or you only read it. The rows stand in the order of the `trade_id` |
| **The `place`** of each symbol | That of the last message you have worked through, saved in one step with the rows that the message added or removed |
| **Your orders** | The ID of every order of the account, whichever program sent it, for ever. Beside them, which are open |
| **Orders without an answer** | The whole request, saved before you send it, until an answer [says what became of it](#what-an-answer-says) |

If a step fails or the connection breaks, go on from what is on the disk.

**After every connect, the first one too:**

1. **Subscribe** with `after` and all your places, `{}` if you have none. The stream goes on after them, or begins with your account's first event. The messages behind `subscribed` wait until step 4 is done.
2. **Send again** each order without an answer, the same request with the same `client_id`. The answer has its ID.
3. **Read your open orders,** every page of [`GET /v1/orders`](#get-v1orderssymbolbtc-usdlimit100). They replace the ones you held as open. Note their IDs.
4. **[Read the trades](#reading-the-trades-of-a-symbol)** of each symbol whose last row no `fill` has told you of. You read that row yourself after a `reset`, and a crash since then can have undone it without another `reset`.

**Then work through the messages one by one.** The others wait meanwhile.

- **`fill`:** Note the ID of the order. Add a row, unless there is one with this `trade_id`, `ts` and `order_id`. Then mark that one as told by a `fill`.
- **`order`:** The order is not open any more.
- **`reset`:** If you have neither a `place` of its symbol nor a row from the operator, [ask for one](#when-only-the-operator-knows): the account has traded there by orders that you do not know. Otherwise do step 2, also for orders whose answer is still on its way, do step 3 for the symbol, and read its trades. Then save the ledger with the `place` of the `reset`, or with none if it has none. If you stop before that, the same `reset` comes again.

**Before you save a `place`,** look at the number before its colon. It counts your events on the symbol, and these are your rows and your ended orders. If it is higher than both together, save nothing and connect again, as the engine can have lost trades while you worked. If it is higher once more, there is an order of the account that you do not know, and [only the operator](#when-only-the-operator-knows) can help. It can also be lower, as it does not count your orders that were undone. An unknown order can hide behind those.

#### Reading the trades of a symbol

1. Remove the rows at the end that you have only read. You may have read them before you knew all your orders, or a crash has undone them.
2. Take the last row that is left, and ask `GET /v1/trades/SYMBOL?after=<its trade_id - 1>&limit=1000`. If the answer begins with the trade of that row, the same `trade_id` and `ts`, this row and all before it hold. If it begins with another, is empty or is `404 unknown_trade`, the trade was undone: remove the row and go back to step 1. Without a row ask with `after=0`.
3. Go through the answer, its first trade included. Add a row where `taker_order_id` is one of your orders, with the side `taker_side`, and one where `maker_order_id` is, with the other side. Leave out what is there already.
4. Is the last trade of the answer its `last_trade_id`? Then you are done, and the stream tells of what comes now. If not, ask for the next ones with `after=<its trade_id>`, and do step 3 with them.

#### When only the operator knows

[The operator](#the-operator) has stored the trades and can tell your position when the engine cannot:

- An answer is `410 trades_dropped`: the engine no longer has a trade that you need.
- A `reset` comes for a symbol of which you have no `place`: another program has traded for the account before, or you have lost the ledger, and the stream can no longer tell you of it.
- The `place` counts more events than you know of, also after you have connected again.
- A `reset` comes, and an order without an answer cannot be sent again. It has no `client_id`, like every order over OE1, or it is more than 24 hours old and would be [placed twice](#sending-an-order-again).
- The account traded before the engine had version 0.5.0. The stream does not tell of that time.

Ask after step 3, so that you know the open orders, and when no other program sends. Ask for your position on the symbol after its newest trade. Put one row in place of the whole ledger, with the `trade_id` and `ts` of that trade, 0 if there is none, and the position. It counts all trades up to this one, so add none of those, and compare no `place` with this ledger. Read the trades from there, and keep this row in step 1. If this row is undone later, ask again.

**If an order gets `404`,** it is not open. Either it has ended and the symbol has forgotten it: at 700 orders a second that end, after 2.4 minutes. Or a crash or a restored backup has undone it, and a `reset` can still follow. Its rows in the ledger then say how much has traded. If you still want the rest, place a new order with a `client_id` of its own.

| `reason` of a `reset` | What happened |
|---|---|
| `dropped` | You were away too long. The symbol no longer holds all [trades](#get-v1tradessymbolafter117) and [ended orders](#get-v1ordersid) since your place |
| `unknown_place` | You were told of events that the engine does not have: the machine crashed, or a backup was restored. If you come back late, you get `dropped` for that too |
| `unknown_symbol` | The engine does not serve this symbol. Change nothing: your ledger and place hold again when it does |

**If you read slowly** you fall behind, and nobody else does. If you stay slower than your events come, you get a `reset` for `dropped` in the end.

- **The engine sends at most 16 messages ahead** of what you have read. If you do not get through them within 10 s, it closes the connection. So if a message takes you more than half a second, read it at once and work on it elsewhere. If the connection closes while you read trades, finish, save, and come back.
- **It finds that out by pings,** every 5 s and after every eighth message. WebSocket libraries answer them by themselves while you read.
- **Follow the other channels on a connection of their own.** There a client that falls behind is closed, and that would end this stream too.

**An account can have 16 streams,** and each gets everything. One more gets an `error` with the code `too_many_streams`. A connection that the network dropped without a word counts until the pings find it, so try again after 15 s.

### Cancel on disconnect

With `"cancel_on_disconnect": true` in the `subscribe` for `orders`, all open orders of your account, on every symbol, are canceled when the stream breaks ([D132](DECISIONS.md)). It is in force once `subscribed` has the same field.

- **A break** is every end of the connection without an `unsubscribe` before it: you close it, it is cut, the network carries nothing for 10 to 15 s, you take longer than 10 s for [what was sent ahead](#following-without-missing-or-doubling-a-fill), or the server shuts down.
- **To leave your orders open,** unsubscribe from `orders`, wait for `unsubscribed`, then close.
- **With several streams** that asked for it, the last one to break cancels. A connection that the network dropped without a word counts until the pings find it.
- **If the engine is stopped or killed,** the next start cancels the orders before it takes a new one.
- The orders end with the reason `user_cancel`, as if you had canceled them. When you come back with your places, you are told of each.
- An order that reaches the engine after the break stays open, so stop sending first. It stays open too if the engine is killed before it has canceled the others. Only if the kill comes while the engine writes the break to disk, usually some milliseconds, the next start cancels all.

If the engine cannot put your wish on disk, you get an `error` in place of `subscribed`, and nothing is canceled.

### An example client

This program does all of the above. It sends the orders that you type, prints each row that it adds or removes with your position on the symbol, and goes on where it stopped, whichever breaks: the program, the network or the engine. It keeps everything in `state.json`.

- Stopped after it printed the lines of a message and before it saved, it prints them again. If your program does more with a trade, do that in one transaction with the save.
- It sends an order only while it follows. One that gets no answer is sent again as soon as it is back, whatever the market does by then ([what to do instead](#what-an-answer-says)).
- Send every order of the account through it. It learns of others from the stream and the list, and after a `reset` it can lack their trades. Then it says that there are events which it does not know.
- If it goes on telling you to ask the operator, stop it. In the `Ledger` of `state.json` put [the operator's row](#when-only-the-operator-knows) in place of those of the symbol: `"ACME": [{"trade_id": 118, "ts": 1730000000000000000, "side": "buy", "qty": 40}]`. Until then it follows nothing.
- It writes the whole file for each message. If its own machine loses power, the file can lack the last order that it sent. A program for real money keeps this in a database.
- It works on each message before it reads the next. If yours takes longer, read in one goroutine and work in another.

Tests run it against the engine: [one step after the other](../cmd/engine/stream_example_test.go), and through [random histories](../cmd/engine/stream_histories_test.go) of breaks, crashes and restored backups.

```go
// Run it with: ENGINE=127.0.0.1:8080 KEY=your-key go run client.go
// Then type orders: the body of POST /v1/orders, each on one line.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// trade is a row of the ledger: one side of a trade.
type trade struct {
	TradeID uint64 `json:"trade_id"`
	TS      int64  `json:"ts"`
	OrderID uint64 `json:"order_id"` // 0 in a row from the operator
	Side    string `json:"side"`
	Price   int64  `json:"price"`
	Qty     int64  `json:"qty"`
	Told    bool   // by a fill, and not only read
}

func (t trade) same(u trade) bool { return t.TradeID == u.TradeID && t.TS == u.TS }

type order struct {
	OrderID  uint64 `json:"order_id"`
	ClientID string `json:"client_id"`
	Symbol   string `json:"symbol"`
	Status   string `json:"status"`
}

type message struct {
	Type, Symbol, Place, Reason, Message string
	Events                               []struct {
		Type  string
		trade // if it is a fill
		Order order
	}
}

// answer is what a request brings, whichever it is.
type answer struct {
	Order  order
	Orders []order
	Next   string
	Trades []struct {
		trade
		TakerSide string `json:"taker_side"`
		Taker     uint64 `json:"taker_order_id"`
		Maker     uint64 `json:"maker_order_id"`
	}
	LastTradeID uint64 `json:"last_trade_id"`
	Error       struct {
		Code, Message string
		OrderID       uint64 `json:"order_id"`
	}
}

type sent struct {
	At     time.Time
	Symbol string
	Body   json.RawMessage
}

// state is all that the program has to remember.
type state struct {
	Ledger map[string][]trade         // by symbol, in the order of the trade_id
	Places map[string]string          // by symbol
	Orders map[string]map[uint64]bool // by symbol, the ID of every order: true while it is open
	Sent   map[string]sent            // the orders without an answer, by client_id

	mu   sync.Mutex
	conn *websocket.Conn // nil unless the program follows
}

var (
	engine = os.Getenv("ENGINE")
	header = http.Header{"Authorization": {"Bearer " + os.Getenv("KEY")}}
	client = http.Client{Timeout: 10 * time.Second}
)

func main() {
	s := &state{}
	go func() {
		for in := bufio.NewScanner(os.Stdin); in.Scan(); {
			s.place(bytes.Clone(in.Bytes()))
		}
	}()
	for { // whatever broke, come back
		log.Print(s.follow())
		time.Sleep(time.Second)
	}
}

func (s *state) follow() error {
	s.mu.Lock()
	err := s.load()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, _, err := websocket.Dial(ctx, "ws://"+engine+"/v1/stream", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	err = wsjson.Write(ctx, conn, map[string]any{"op": "subscribe", "channels": []string{"orders"}, "after": s.Places})
	for err == nil {
		var m message
		err = wsjson.Read(ctx, conn, &m)
		s.mu.Lock()
		if err == nil {
			err = s.take(m)
		}
		if err != nil {
			s.conn = nil
		} else if m.Type == "subscribed" {
			s.conn = conn
			fmt.Println("following")
		}
		s.mu.Unlock()
	}
	return err
}

// take works through one message and saves what it made of it together with
// its place.
func (s *state) take(m message) error {
	switch m.Type {
	case "subscribed":
		if err := s.catchUp(""); err != nil {
			return err
		}
	case "events":
		for _, e := range m.Events {
			switch e.Type {
			case "fill":
				if _, known := s.Orders[m.Symbol][e.OrderID]; !known {
					s.note(m.Symbol, e.OrderID, true)
				}
				e.Told = true
				s.add(m.Symbol, e.trade)
			case "order":
				s.note(m.Symbol, e.Order.OrderID, false)
				fmt.Printf("order %d is %s\n", e.Order.OrderID, e.Order.Status)
			}
		}
	case "reset":
		fmt.Printf("%s: reset, %s\n", m.Symbol, m.Reason)
		if m.Reason == "unknown_symbol" {
			return nil // all of it holds again when the symbol is back
		}
		if s.Places[m.Symbol] == "" && !s.settled(m.Symbol) {
			return fmt.Errorf("%s: the account has traded here before, by orders that are not known here: ask the operator", m.Symbol)
		}
		if err := s.catchUp(m.Symbol); err != nil {
			return err // the same place gets the same reset
		}
	case "error":
		return errors.New(m.Message)
	}
	if n := s.unknown(m.Symbol, m.Place); n > 0 {
		return fmt.Errorf("%s: %d events of the account are not known here. If this comes again, ask the operator", m.Symbol, n)
	}
	if m.Place != "" {
		s.Places[m.Symbol] = m.Place
	} else if m.Type == "reset" {
		delete(s.Places, m.Symbol)
	}
	return s.save()
}

// catchUp does what has to be done after a break or, with a symbol, after a
// reset of it.
func (s *state) catchUp(symbol string) error {
	for id, o := range s.Sent {
		if time.Since(o.At) > 23*time.Hour { // the engine may have forgotten its client_id
			return fmt.Errorf("ask the operator what became of %s, and take it out of state.json", id)
		}
		if err := s.send(id, true); err != nil {
			return err
		}
	}
	if err := s.readOrders(symbol); err != nil {
		return err
	}
	if symbol != "" {
		return s.readTrades(symbol)
	}
	for symbol := range s.Ledger {
		if t := s.last(symbol); t.TradeID != 0 && !t.Told {
			if err := s.readTrades(symbol); err != nil {
				return err
			}
		}
	}
	return nil
}

// place sends an order that was typed.
func (s *state) place(body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var o order
	err := json.Unmarshal(body, &o)
	if err == nil && o.ClientID == "" {
		err = errors.New("an order needs a client_id")
	}
	if _, waits := s.Sent[o.ClientID]; err == nil && (waits || s.conn == nil) {
		err = errors.New("not sent: the program does not follow, or this client_id has no answer yet")
	}
	if err != nil {
		log.Print(err)
		return
	}
	s.Sent[o.ClientID] = sent{time.Now(), o.Symbol, body} // before it is sent, or nobody would know of it after a crash
	if err = s.save(); err == nil {
		err = s.send(o.ClientID, false)
	}
	if err != nil {
		log.Print(err)
		s.conn.CloseNow() // come back, and send it again
		s.conn = nil
	}
}

// send sends an order, again if an earlier copy got no answer.
func (s *state) send(id string, again bool) error {
	var a answer
	if err := call(http.MethodPost, "/v1/orders", s.Sent[id].Body, &a); err != nil {
		return err
	}
	switch code := a.Error.Code; {
	case a.Order.OrderID != 0:
		s.note(a.Order.Symbol, a.Order.OrderID, a.Order.Status == "open")
	case code == "order_finished":
		a.Order.OrderID = a.Error.OrderID
		s.note(s.Sent[id].Symbol, a.Order.OrderID, false)
	case code == "log_failed", code == "halted" && again:
		return nil // an earlier copy can still be done, so ask again after the next break
	case again && (code == "busy" || code == "internal" || code == "shutting_down"):
		return errors.New(a.Error.Message) // it does not say what became of an earlier copy
	}
	delete(s.Sent, id)
	fmt.Printf("%s: order %d %s\n", id, a.Order.OrderID, cmp.Or(a.Order.Status, a.Error.Code))
	return s.save()
}

// readOrders reads the open orders, of symbol or of all.
func (s *state) readOrders(symbol string) error {
	open := map[uint64]bool{}
	for next := ""; ; {
		query := url.Values{"limit": {"1000"}}
		if symbol != "" {
			query.Set("symbol", symbol)
		}
		if next != "" {
			query.Set("after", next)
		}
		var a answer
		if err := call(http.MethodGet, "/v1/orders?"+query.Encode(), nil, &a); err != nil {
			return err
		}
		if a.Error.Code != "" {
			return errors.New(a.Error.Message)
		}
		for _, o := range a.Orders {
			s.note(o.Symbol, o.OrderID, true)
			open[o.OrderID] = true
		}
		if next = a.Next; next == "" {
			break
		}
	}
	for of, orders := range s.Orders {
		for id, was := range orders {
			if was && !open[id] && (symbol == "" || symbol == of) {
				fmt.Printf("order %d is not open any more\n", id)
				orders[id] = false
			}
		}
	}
	return nil
}

// note keeps the ID of an order of the account, and whether it is open.
func (s *state) note(symbol string, id uint64, open bool) {
	if s.Orders[symbol] == nil {
		s.Orders[symbol] = map[uint64]bool{}
	}
	s.Orders[symbol][id] = open
}

// settled reports whether the ledger of symbol begins with the operator's row.
func (s *state) settled(symbol string) bool {
	return len(s.Ledger[symbol]) > 0 && s.Ledger[symbol][0].OrderID == 0
}

// unknown returns how many of the events that place counts are neither a row
// nor the end of an order that s knows.
func (s *state) unknown(symbol, place string) (n int) {
	if s.settled(symbol) {
		return 0 // the operator's row stands for any number
	}
	fmt.Sscanf(place, "%d:", &n)
	for _, open := range s.Orders[symbol] {
		if !open {
			n--
		}
	}
	return n - len(s.Ledger[symbol])
}

// readTrades reads the trades of symbol behind the last one that a fill has
// told of and that holds.
func (s *state) readTrades(symbol string) error {
	from := s.lastTold(symbol)
	for after := max(from.TradeID, 1) - 1; ; {
		var a answer
		if err := call(http.MethodGet, fmt.Sprintf("/v1/trades/%s?after=%d&limit=1000", symbol, after), nil, &a); err != nil {
			return err
		}
		if code := a.Error.Code; code != "" && code != "unknown_trade" {
			return fmt.Errorf("%s: %s: %s (after trades_dropped, ask the operator)", symbol, code, a.Error.Message)
		}
		n := len(a.Trades)
		if from.TradeID != 0 && (n == 0 || !from.same(a.Trades[0].trade)) {
			if from.OrderID == 0 {
				return fmt.Errorf("%s: trade %d of the operator's row was undone: ask the operator again", symbol, from.TradeID)
			}
			s.Ledger[symbol] = s.Ledger[symbol][:len(s.Ledger[symbol])-1]
			from = s.lastTold(symbol)
			after = max(from.TradeID, 1) - 1
			continue
		}
		from = trade{} // it holds
		for _, t := range a.Trades {
			t.OrderID, t.Side = t.Taker, t.TakerSide
			s.add(symbol, t.trade)
			t.OrderID, t.Side = t.Maker, map[string]string{"buy": "sell", "sell": "buy"}[t.TakerSide]
			s.add(symbol, t.trade)
		}
		if n == 0 || a.Trades[n-1].TradeID == a.LastTradeID { // the stream tells of those that come now
			fmt.Printf("%s: read the trades, position %d\n", symbol, s.position(symbol))
			return nil
		}
		after = a.Trades[n-1].TradeID
	}
}

// lastTold removes the rows at the end that s has only read, and returns the
// last one.
func (s *state) lastTold(symbol string) trade {
	for t := s.last(symbol); t.OrderID != 0 && !t.Told; t = s.last(symbol) {
		s.Ledger[symbol] = s.Ledger[symbol][:len(s.Ledger[symbol])-1]
	}
	return s.last(symbol)
}

// last returns the last row of a ledger, a zero one if it has none.
func (s *state) last(symbol string) (t trade) {
	if rows := s.Ledger[symbol]; len(rows) > 0 {
		t = rows[len(rows)-1]
	}
	return t
}

// add adds t to the ledger, if it is the account's and not there yet.
func (s *state) add(symbol string, t trade) {
	if _, own := s.Orders[symbol][t.OrderID]; !own {
		return
	}
	rows := s.Ledger[symbol]
	for i, r := range rows {
		if r.OrderID == 0 && t.TradeID <= r.TradeID {
			return // the operator has counted it
		}
		if r.same(t) && r.OrderID == t.OrderID {
			rows[i].Told = r.Told || t.Told
			return
		}
	}
	i := len(rows)
	for i > 0 && rows[i-1].TradeID > t.TradeID {
		i--
	}
	s.Ledger[symbol] = slices.Insert(rows, i, t)
	if t.Told {
		fmt.Printf("%s: order %d %s %d at %d, position %d\n", symbol, t.OrderID, t.Side, t.Qty, t.Price, s.position(symbol))
	}
}

func (s *state) position(symbol string) (qty int64) {
	for _, t := range s.Ledger[symbol] {
		if t.Side == "buy" {
			qty += t.Qty
		} else {
			qty -= t.Qty
		}
	}
	return qty
}

// load goes back to what was saved, whatever a message that failed has done.
func (s *state) load() error {
	s.Ledger, s.Places = map[string][]trade{}, map[string]string{}
	s.Orders, s.Sent = map[string]map[uint64]bool{}, map[string]sent{}
	data, err := os.ReadFile("state.json")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(data, s)
}

// save writes everything, so that no part of it is newer than another.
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

// call does a request and reads its answer, also one that is an error.
func call(method, path string, body []byte, into *answer) error {
	req, err := http.NewRequest(method, "http://"+engine+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header = header
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(res.Body).Decode(into)
}
```

## The operator

The operator is whoever runs the engine: it settles the trades and looks after the market. It has keys of its own and a port of its own, which `-operator-addr` opens ([D090](DECISIONS.md)):

```bash
bin/engine keygen -keys keys/keys operator keys/operator.key
bin/engine -keys keys/keys -symbols ACME,ZETA -operator-addr 127.0.0.1:8081
```

[In a container](REFERENCE.md#in-a-container) the port must be published too. The routes below are on that port only, and only an operator's key opens them. Any other key gets `401 unauthorized`. An operator's key has no account and gets the same answer on the other routes and over OE1. So whoever steals a trading key can act for its account and see what that account sees, and nothing here. There is no TLS on this port either: keep it on the machine itself or on a network you trust.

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

**Do not stay away too long.** Each symbol holds its last 100,000 trades, and fewer above 64 symbols. If you ask for one that is gone you get `410 trades_dropped`, never a list with a gap. The distance from your last trade to `oldest_trade_id` says how much room is left. Set `-trades` to the trades a second of your busiest symbol, times the longest break in seconds that you want to survive: 50 trades a second and an hour make 180,000. [What they cost](REFERENCE.md#memory-and-open-files).

Once a symbol's log has failed the answer is `500 log_failed`, as the last trades may not be on disk. Go on after the restart with the trade you have.

### `POST /v1/operator/cancel`

Cancels open orders, whoever placed them ([D092](DECISIONS.md)):

| Body | Cancels every open order |
|---|---|
| `{ "account": 7, "symbol": "ACME" }` | of account 7 on ACME |
| `{ "account": 7 }` | of account 7, on every symbol |
| `{ "symbol": "ACME" }` | on ACME, of every account |

`200 OK` with `{ "canceled": 412 }`, once the cancels are on disk. Every order that was open when the request arrived has then left the book: canceled, or filled just before. An order placed later stays. To clear an account for good take its key out of the keys file and restart first, and to clear a symbol [halt it](#post-v1operatorhalt-and-post-v1operatorresume) first.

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

Orders sent before the halt can still trade until the answer arrives, as they stand before it in the queue. The book keeps its orders. To empty it too, [cancel them](#post-v1operatorcancel) once the symbol is halted.

## Binary order entry (OE1)

OE1 is a binary protocol for sending orders, amends and cancels over a persistent TCP session in fixed-length frames ([D041](DECISIONS.md)). The engine serves it on a listener of its own when started with `-oe-addr`, for example `-oe-addr 127.0.0.1:9000`; without the flag there is none. Like the HTTP API it has no TLS. A session logs in with a key, as a REST request sends one, and its orders belong to the key's account. Depth, order status, trade numbers and market data stay on REST and WebSocket.

**What this version serves:** logging in to a new session or resuming one, `NewOrder`, `Amend`, `Cancel`, `Ping`, `Heartbeat` and `Logout`. Only `too_many_sessions` is not sent.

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
- `type` of an event: accepted 1, rejected 2, trade 3, rested 4, canceled 5, amended 6, dequeued 7.
- `reason`: none 0, invalid_command 1, invalid_order_id 2, invalid_side 3, invalid_type 4, invalid_tif 5, market_gtc 6, invalid_price 7, invalid_qty 8, unexpected_field 9, duplicate_order_id 10, unknown_order 11, fok_unfillable 12, user_cancel 13, ioc_remainder 14, operator_cancel 15, self_trade 16, amended 17, would_trade 18. A later version may add numbers at the end.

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
- `GET /metrics`: Prometheus metrics. Four requests are answered at once; one more gets `503` with a line of plain text.

| Metric | Type | Labels |
|---|---|---|
| `matching_engine_orders_total` | counter | `symbol`, `result`: `accepted`, `rejected`, `invalid`, `busy`, `halted`, `retried`, `failed` |
| `matching_engine_amends_total` | counter | `symbol`, `result`: `amended`, `rejected`, `stale`, `unknown`, `finished`, `invalid`, `busy`, `halted`, `retried`, `failed` |
| `matching_engine_cancels_total` | counter | `symbol`, `result`: `canceled`, `unknown`, `finished`, `busy`, `failed` |
| `matching_engine_trades_total` | counter | `symbol` |
| `matching_engine_queue_length` | gauge | `symbol` |
| `matching_engine_open_orders` | gauge | `symbol` |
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
| `matching_engine_ws_disconnects_total` | counter | `reason`: `client`, `shutdown`, `write_failed`, and for slow consumers `slow_consumer_updates`, `slow_consumer_bytes`, `slow_consumer_write`; `no_pong` for a client of the channel `orders` that answered no ping |

The Go runtime and process metrics (`go_*`, `process_*`) are served too.

The four counters of orders, amends, cancels and trades count REST requests and OE1 commands by the same rules, and a command is counted before its answer is sent. An OE1 command is counted once: a frame sent again and a frame replayed on a resume are not counted again, and a command the engine answers is counted even if its session has no connection left or has ended. `rejected` counts orders and amends the book refused (for example `fok_unfillable` and `would_trade`); `retried` counts orders answered by the order their `client_id` already names and amends whose order has what they ask for, and `invalid` includes `client_id_reused`; `failed` counts commands not applied because of a log failure or shutdown, and REST requests not applied because the server saw the client's connection closed before it queued the command. A command that took effect counts as `accepted`, `rejected`, `amended` or its cancel result even if its log then failed. Requests that name no configured symbol are not counted, nor is an amend or a cancel of an ID whose counter the engine has not issued yet ([D019](DECISIONS.md)). Any other goes to the symbol whose index the ID holds, even if that symbol did not issue it: it is written to that symbol's command log, answered `404 unknown_order`, and counted there as `unknown`.
