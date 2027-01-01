# matching-engine Specification

## 1. One-line summary

A high-performance limit order book matching engine written in Go. It matches orders by price-time priority, streams market data in real time over WebSocket, and comes with a complete load-test report.

## 2. Capabilities to demonstrate

| Capability | Where it shows |
|---|---|
| Algorithms and data structures | Hand-written ordered price-level structure, O(1) cancels, complexity analysis |
| Backend development | REST and WebSocket APIs, concurrency model, graceful shutdown, observability |
| Engineering quality | Invariant tests, fuzzing, deterministic replay, benchmarks |
| Financial domain knowledge | Order types, market depth, matching rules |

## 3. Scope

### Required

- One or more symbols, each with its own independent order book
- Order types: limit and market
- Time in force: GTC (good till canceled), IOC (immediate or cancel: fill immediately, cancel the remainder), FOK (fill or kill: fill completely or cancel), post-only (GTC, but rejected if it would trade on arrival; D127)
- Order cancellation
- Partial fills
- Queries for market depth (L2 aggregated) and individual order status
- Real-time streaming: trades and incremental book updates
- Command log and deterministic replay: replaying the log yields exactly the same order book state; a snapshot of each symbol's state lets a restart replay only the log after it, and the log it covers is removed (restart time with a snapshot is not yet timed, D075)

### Optional

- Order amendment (reducing quantity keeps priority; increasing quantity or changing price re-queues the order): built (D125, D126)
- Stop orders (stop-limit and stop-market, triggered by the price of the last trade): built (D135 to D138)
- Self-trade prevention (buy and sell orders from the same account do not trade with each other): built, on by default (D095)
- A simple web order book display

### Out of scope

- User accounts, settlement, risk management
- 2026-12-13: keys name the account that sends each order and cancel, and only that account can cancel or look up its orders (D060, D061). Accounts hold no balances or limits; settlement and risk stay out of scope.
- 2026-12-23: the operator reads each trade with both accounts, cancels orders, halts a symbol and limits prices and quantities per symbol (D090 to D094). Settlement itself stays out of scope.
- 2026-12-31: the operator changes the keys, and with them the accounts, without a restart (D144, D145). TLS is out of scope: nginx does it before the engine (D146).
- Distributed deployment

## 4. Architecture

```
      REST / WebSocket / metrics (internal/api)
                       │
             command channel (chan)
                       │
    ┌──────────────────▼──────────────────┐
    │ engine: one goroutine per symbol    │  single-threaded matching, lock-free
    │ 1. write the command log            │
    │ 2. call book to match               │
    │ 3. publish events                   │
    └──────────────────┬──────────────────┘
                       │
              event bus (fan-out)
                       │
                WebSocket push
```

Design notes:

- Matching uses a single-threaded event loop (modeled on the LMAX architecture), so no locks are needed within a symbol and results are naturally deterministic
- `book` is a pure logic layer: commands in, events out, which makes it easy to test and replay
- The network layer and the matching layer are connected by a bounded channel; when it is full, a busy error is returned, which provides backpressure

## 5. Core data structures

```
OrderBook
├── bids: ordered price-level structure (high to low)
├── asks: ordered price-level structure (low to high)
└── orders: OrderID → *OrderNode       // O(1) lookup, used for cancels; open-addressing table (D038)

PriceLevel
├── price    int64
├── totalQty int64
└── queue    doubly linked list (FIFO) of *OrderNode
```

Ordered price-level structure: a hand-written red-black tree (D004). Also cache pointers to the best bid and best ask.

Complexity targets:

| Operation | Complexity |
|---|---|
| Add order (new price level) | O(log P), where P is the number of price levels |
| Add order (existing price level) | O(log P) lookup, then O(1) enqueue |
| Cancel order | O(1); O(log P) when the level becomes empty |
| Execute one trade | O(1) |
| Get best price | O(1) |
| Top N levels of the book | O(N) |

## 6. Matching rules

1. A new buy order is compared with the best ask; it trades if the bid is greater than or equal to the ask, at the price of the resting (passive) order
2. Orders at the same price fill in order of arrival
3. A market order trades until the opposite side is exhausted or its quantity is used up; any remainder is canceled and never rests on the book
4. The remainder of an IOC order is canceled; FOK checks the fillable quantity first and, if it is not enough, rejects the whole order without producing any trades
5. Each fill produces one Trade event containing both order IDs, the price, the quantity, and a sequence number
6. A new order that reaches a resting order of its own account trades no further: its remainder is canceled, whatever its type, and the resting order stays. A FOK order that would reach one before it is filled is rejected without producing any trades. The operator can turn this rule off (D095)
7. An amend gives a resting order another price or total quantity. With less quantity at the same price the order keeps its place. Otherwise it leaves its place, and what is open of it is matched and rests by rules 1 to 6 as a new order. A total not above what has traded cancels the rest (D125)
8. A post-only order whose price reaches the best opposite price is rejected, and an amend that would bring one there is rejected and leaves the order as it was (D127)
9. An order with a stop price is parked beside the book until a trade reaches that price, at or above it for a buy and at or below it for a sell. It is then matched by rules 1 to 6 as a new order, after the command that made the trade and before the next one. Several go one by one, a buy and a sell in turns, those reached first by the price first, and in order of arrival at one price. An order whose stop price the last trade has reached already is rejected (D135)

## 7. Invariants (for property tests)

- The book is never crossed: the best bid is below the best ask
- Quantity conservation: submitted quantity, or the total of the last amend, equals filled plus remaining plus canceled
- Each price level's totalQty equals the sum of the remaining quantities of the orders in its queue
- Orders in the orders map correspond one-to-one with orders in the tree
- After a command no parked order has a stop price that the last trade has reached
- Replaying the same command log twice produces exactly the same event sequence

## 8. API

### REST

| Method | Path | Description |
|---|---|---|
| POST | `/v1/orders` | Place an order |
| PATCH | `/v1/orders/{id}` | Amend an order |
| DELETE | `/v1/orders/{id}` | Cancel an order |
| GET | `/v1/orders/{id}` | Get an order |
| GET | `/v1/books/{symbol}?depth=20` | Market depth |
| GET | `/healthz` | Health check |
| GET | `/metrics` | Prometheus metrics |

Example order request:

```json
{ "symbol": "BTC-USD", "side": "buy", "type": "limit", "tif": "gtc",
  "price": 6500000, "qty": 150, "client_id": "c-001" }
```

### WebSocket `/v1/stream`

Subscribe message: `{"op":"subscribe","channels":["trades:BTC-USD","book:BTC-USD"]}`

The channel `orders`, for a client with a key, tells an account its own fills and the ends of its orders, and goes on after a break where the client stopped (D130 to D133).

Pushed message types of the other channels: `trade`, `book_delta`, `book_snapshot`. Every data message carries a sequence number that counts the subscription's data messages from 1 without gaps; a client that falls behind is disconnected, then reconnects and subscribes again for a fresh snapshot (D018, D026).

## 9. Performance targets and load testing

On an ordinary laptop (with the CPU model stated in the report; measured on a rented machine with 8 vCPUs instead):

- Matching core benchmark: more than 1 million operations per second on a single symbol
- End to end (from a REST order to receiving the trade push): p99 latency under 5 ms at a test load of 50,000 orders per second (not met by 0.4.0: 50,000 orders are 71,429 requests, where three of five runs are invalid; it stays under 5 ms up to 25,000 requests per second; BENCHMARKS.md)
- Memory: memory usage with 1 million resting orders

`cmd/loadgen` generates a reproducible random order flow (fixed random seed) that simulates a realistic distribution: prices normally distributed around the mid price, and about 30% cancels.

The load-test report `docs/BENCHMARKS.md` covers the test environment, methodology, throughput, latency distribution charts (p50/p90/p99/p999), pprof flame graph screenshots, and before/after optimization comparisons.

## 10. Testing strategy

- Unit tests: every order type and edge case (empty book, an order that fills exactly, a level becoming empty)
- Table-driven tests: matching scenarios described as inputs and expected outputs in YAML or Go tables
- Property tests: generate large numbers of random commands and check the section 7 invariants after every step
- Fuzz tests: native Go fuzzing, ensuring that arbitrary input never crashes and the invariants hold
- Race detection: all tests run under `-race`

## 11. Deliverables

- A runnable service and Docker image
- README: what it is and for whom, quick start, performance table, demo GIF; the architecture diagram is in `docs/REFERENCE.md`
- `docs/BENCHMARKS.md` load-test report
- `docs/DECISIONS.md` technical decision log
