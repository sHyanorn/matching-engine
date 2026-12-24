# matching-engine

[![CI](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml?query=branch%3Amain)

A limit order book matching engine in Go, for a small exchange, a simulator or a course. It matches limit and market orders by price and then time, answers over REST, streams the book and the trades over WebSocket, and writes every command to a log before it answers. After a crash it starts again with the same books.

It is a whole service with accounts and keys. Its matching core is also a Go package.

Take another engine if one of these fits better:

- **[CppTrader](https://github.com/chronoxor/CppTrader)** or **[Liquibook](https://github.com/enewhuis/liquibook)**: your program is in C++ and you want the matching as a library, or you need stop orders.
- **[exchange-core](https://github.com/exchange-core/exchange-core)**: you are on the JVM and want balances and risk checks beside the matching.

<p align="center"><img src="docs/img/demo.gif" width="800" alt="The order book page following one symbol while a load generator sends 2,000 requests per second"></p>

## Run it

With Docker, from the published image:

```bash
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.3.1 keygen -keys=/keys/keys 1 /keys/alice.key
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.3.1 keygen -keys=/keys/keys 2 /keys/bob.key
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 -v me-keys:/keys:ro -v me-data:/data \
  ghcr.io/shyanorn/matching-engine:0.3.1 -keys=/keys/keys -symbols=ACME,ZETA
until curl -sf localhost:8080/healthz > /dev/null; do sleep 1; done
mkdir -p keys
docker cp matching-engine:/keys/alice.key keys/alice.key
docker cp matching-engine:/keys/bob.key keys/bob.key
```

Or from source, the main branch, with Go 1.27.5 or later:

```bash
git clone https://github.com/sHyanorn/matching-engine && cd matching-engine
go build -o bin/ ./cmd/engine
mkdir -p keys
bin/engine keygen -keys keys/keys 1 keys/alice.key
bin/engine keygen -keys keys/keys 2 keys/bob.key
bin/engine -keys keys/keys -symbols ACME,ZETA
```

Either way this makes keys for accounts 1 and 2 and serves two symbols of your own. http://localhost:8080 shows the book of the first. Keep the order of the symbols at every start: add new ones at the end and leave none out.

In a clone, `docker compose up -d --wait` builds the image and serves BTC-USD and ETH-USD, and `docker compose cp keys:/keys/client.key client.key` copies out the key of account 1, which can trade with itself there.

### Place an order

In another terminal, account 1 sells 5 and account 2 buys 2 of them:

```bash
alice="Authorization: Bearer $(cat keys/alice.key)"
bob="Authorization: Bearer $(cat keys/bob.key)"
curl -s localhost:8080/v1/orders -H "$alice" \
  -d '{"symbol":"ACME","side":"sell","type":"limit","price":10000,"qty":5,"client_id":"a-1"}'
curl -s localhost:8080/v1/orders -H "$bob" \
  -d '{"symbol":"ACME","side":"buy","type":"limit","price":10000,"qty":2,"client_id":"b-1"}'
```

Prices and quantities are whole numbers from 1 to 1,000,000,000. You choose what one unit is worth.

An account does not trade with itself: an order that meets one of its own account is `canceled` with the reason `self_trade` ([more](docs/API.md#orders-of-one-account)). To try the engine with one key, start it with `-allow-self-trade`.

If an answer does not arrive, send the request again with the same `client_id`. Until 24 hours after the order has ended, the engine answers with the order it already has. Later the same request places a new order.

### Learn of a fill

- **The buyer** reads it in the answer: a `trade` event with price, quantity and `trade_id`.
- **The seller**, whose order was waiting, subscribes to `trades:ACME` on the WebSocket `/v1/stream`. Every trade there names both order IDs.
- **At any time**, `GET /v1/orders` lists your open orders with what is filled, and `GET /v1/orders/{id}` gives one order.

### Reconnect

Each symbol numbers its trades 1, 2, 3 and so on, also across restarts. Remember the last trade you handled. After a break, subscribe again and fetch the later trades with `GET /v1/trades/ACME?after=N`. With [four steps](docs/API.md#reconnecting-without-missing-or-doubling-a-trade) you neither miss nor double a trade.

## Use the matching core

The package [`book`](book) is the matching alone: no network, no files, no clock. You number the orders and stamp the commands, and it returns the events.

```bash
go get github.com/sHyanorn/matching-engine/book
```

```go
package main

import (
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
)

func main() {
	b := book.New()
	var events []book.Event
	for _, c := range []book.Command{
		{Kind: book.CommandNewOrder, OrderID: 1, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 101, Qty: 5, Timestamp: 1},
		{Kind: book.CommandNewOrder, OrderID: 2, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 101, Qty: 2, Timestamp: 2},
	} {
		events = b.Apply(c, events[:0])
		for _, e := range events {
			fmt.Printf("seq %d %v order %d maker %d: %d @ %d\n", e.Seq, e.Kind, e.OrderID, e.MakerID, e.Qty, e.Price)
		}
	}
	for _, l := range b.Depth(book.Sell, 10, nil) {
		fmt.Printf("ask %d: %d in %d order(s)\n", l.Price, l.Qty, l.Orders)
	}
}
```

prints

```text
seq 1 accepted order 1 maker 0: 5 @ 101
seq 2 rested order 1 maker 0: 5 @ 101
seq 3 accepted order 2 maker 0: 2 @ 101
seq 4 trade order 2 maker 1: 2 @ 101
ask 101: 3 in 1 order(s)
```

This program runs with v0.1.0 and later. `Book.Orders` and `Restore`, which save and rebuild a book, need v0.2.0. `Command.Owner`, which keeps the orders of one owner from trading with each other, needs v0.3.0. Before v1.0.0 a minor version may change the package. [`book/doc.go`](book/doc.go) explains the events.

## When something goes wrong

- **The engine crashes.** No answered order, cancel or trade is lost. A test kills the engine again and again while orders trade, and compares every trade, order and level after each restart.
- **The machine crashes or loses power.** You can lose the commands of the last 10 ms and those taken during the disk write then running. With many symbols it is more, since each has a log of its own to fsync and at most 32 fsync at once: at full load 1% of the commands reached the disk after 0.35 s or more with 1,000 symbols, and after 3.6 s or more with 9,950 ([measured](docs/REFERENCE.md#after-a-crash) on a 4 vCPU cloud VM). With `-sync-interval=-1ms` the engine writes to disk before every answer, which is slower.
- **The disk is full or fails.** A symbol whose log cannot be written answers `500 log_failed` and takes no more orders or cancels. An order answered this way without events is not in the book. If the disk failed at that very moment, the log can hold it all the same and the restart brings it: sent again with its `client_id`, it is placed only once. The book can still be read, and other symbols go on while they can write. `/healthz` says `degraded` and names the symbol. Free some space, then restart the engine and not the machine. If the disk itself failed, run `engine backup` first: the last commands answered may be in memory only, and a disk that turned read-only loses them at its next mount ([steps](docs/REFERENCE.md#after-a-failed-disk)).
- **A restart** loads each symbol's last snapshot and replays the log written after it, usually 64 MiB or less for each symbol. That took 8 to 34 seconds in [our runs](docs/REFERENCE.md#how-long-a-restart-takes). A smaller `-segment-size` shortens it.

[The reference](docs/REFERENCE.md) covers flags, files, [backups](docs/REFERENCE.md#backup-and-restore), [leaked keys](docs/REFERENCE.md#a-leaked-key), [alerts](docs/prometheus/alerts.yml), upgrades and memory.

## Results

Version 0.3.0 on a rented AMD EPYC 9655 with 8 vCPUs:

| What | Result |
|---|---|
| Order to trade message, 10,000 requests/s | [p50 0.58 ms, p99 1.2 ms, p99.9 7.1 ms, largest 221 ms](docs/BENCHMARKS.md#end-to-end) |
| Highest rate with p99 under 5 ms | [50,000 requests/s](docs/BENCHMARKS.md#end-to-end) |
| Engine without HTTP | [1.50M commands/s with 1 symbol, 0.20M with 10,000](docs/BENCHMARKS.md#many-symbols) |
| Matching core, one symbol | [13.2M to 18.4M commands/s](docs/BENCHMARKS.md#matching-core) |
| Its memory with 1M resting orders | [124 MiB](docs/BENCHMARKS.md#matching-core) |
| Restart, 200,000 resting orders, 131,072 commands after the snapshot, no `client_id`s | [0.17 s after 1M commands and after 105M](docs/BENCHMARKS.md#restart) |
| Other engines, slowest scenario | [13.7M messages/s in batches, 5.9M one by one; CppTrader 13.0M, Kautenja 9.1M](docs/BENCHMARKS.md#against-other-engines) |

Most of the 0.58 ms is a wait in the load generator, whose timer wakes about once a millisecond: at the median a request leaves 0.47 ms after it was due, and its reply comes 0.09 ms after it was sent. In batches this book is faster than Kautenja. Neither this book nor CppTrader is called faster.

On a laptop this book (c5b2395) gave the published reports for [10,000 seeds in five scenarios](docs/BENCHMARKS.md#published-seeds).

## Limits

- Limit and market orders only, with GTC, IOC and FOK. To amend an order, cancel it and place another.
- No balances or settlement. An account is the owner of keys and orders. The operator gets each trade [with both accounts](docs/API.md#the-operator) to settle it elsewhere.
- One process on one machine, with no replica to take over.
- No TLS, so keys cross the network in clear. The engine reads its keys only when it starts.
- Every trade on the public stream names both order IDs.
- A symbol holds its last 100,000 trades and the status of its last 100,000 finished orders. With many symbols each holds fewer: trades above 64, orders above 256.
- Remembered `client_id`s take 145 to 179 bytes each: 1.3 to 1.5 GB for a day of 100 orders a second. `-client-id-retention` shortens the 24 hours.
- A server clock that [jumps ahead](docs/REFERENCE.md#if-the-clock-jumps) ends the time for a safe retry early.
- The engine serves up to 65,536 symbols, and slows down with many: at full load, without HTTP, it took [688,000 commands/s with 1, 237,000 with 100, 42,000 with 1,000 and 12,000 with 9,950](bench-results/many-symbols/README.md) on a 4 vCPU cloud VM.

## More

[API](docs/API.md) · [Reference](docs/REFERENCE.md) · [Benchmarks](docs/BENCHMARKS.md) · [Design decisions](docs/DECISIONS.md) · [Specification](docs/SPEC.md) · [Tasks](docs/TASKS.md) · [MIT licence](LICENSE)
