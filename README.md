# matching-engine

[![CI](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml?query=branch%3Amain)

A limit order book matching engine in Go, for a small exchange, a simulator or a course. It is a service with accounts and keys: orders come in over REST and match by price and then time, and the book and the trades go out over WebSocket. The matching core is also [a Go package](#use-the-matching-core). The engine leaves TLS to nginx, and a browser cannot open [an account's own stream](docs/API.md#messages), so a public exchange needs its own gateway.

**If the engine crashes, no order, cancel or trade that it answered is lost.** It writes every command to a log before it answers, and starts again with the same books. A power cut can cost the orders of [the last 10 ms or more](#when-something-goes-wrong), unless you set every answer to wait for the disk.

**It takes 25,000 requests a second** for one symbol, engine and clients sharing 8 vCPUs, and 99% of the trades are on the stream within 5 ms of their order ([results](#results)).

**Take another** for matching as a C++ library: [CppTrader](https://github.com/chronoxor/CppTrader) or [Liquibook](https://github.com/enewhuis/liquibook). For balances and risk checks on the JVM, take [exchange-core](https://github.com/exchange-core/exchange-core).

## Run it

With Docker, this makes keys for accounts 1 and 2 and serves two symbols of your own, ACME and ZETA:

```bash
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 keygen -keys=/keys/keys 1 /keys/alice.key
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 keygen -keys=/keys/keys 2 /keys/bob.key
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 -v me-keys:/keys:ro -v me-data:/data \
  ghcr.io/shyanorn/matching-engine:0.7.0 -keys=/keys/keys -symbols=ACME,ZETA
until curl -sf localhost:8080/healthz > /dev/null; do sleep 1; done
mkdir -p keys
docker cp matching-engine:/keys/alice.key keys/alice.key
docker cp matching-engine:/keys/bob.key keys/bob.key
```

Account 1 sells 5 and account 2 buys 2:

```bash
alice="Authorization: Bearer $(cat keys/alice.key)"
bob="Authorization: Bearer $(cat keys/bob.key)"
curl -s localhost:8080/v1/orders -H "$alice" \
  -d '{"symbol":"ACME","side":"sell","type":"limit","price":10000,"qty":5,"client_id":"a-1"}'
curl -s localhost:8080/v1/orders -H "$bob" \
  -d '{"symbol":"ACME","side":"buy","type":"limit","price":10000,"qty":2,"client_id":"b-1"}'
```

The second answer, cut here: the buyer got 2 at 10000 from order 65536, the seller's.

```json
{"order":{"order_id":131072, … "qty":2,"filled_qty":2,"remaining_qty":0,"amends":0,"status":"filled", …},
 "events":[ … {"seq":4, … "type":"trade","order_id":131072,"maker_id":65536,"trade_id":1,"side":"buy","price":10000,"qty":2, …}]}
```

Now kill the engine and start it again. The book still has the seller's other 3:

```bash
docker kill matching-engine && docker start matching-engine
until curl -sf localhost:8080/healthz > /dev/null; do sleep 1; done
curl -s localhost:8080/v1/books/ACME
```

```json
{"symbol":"ACME","seq":4,"bids":[],"asks":[{"price":10000,"qty":3,"orders":1}]}
```

http://localhost:8080 shows the first symbol's book:

<p align="center"><img src="docs/img/demo.gif" width="800" alt="The order book page following one symbol while a load generator sends 2,000 requests per second"></p>

- **Prices and quantities** are whole numbers from 1 to 1,000,000,000. You choose what one unit is worth.
- **Symbols** keep their order at every start: add new ones at the end and leave none out.
- **An account does not trade with itself.** An order that meets one of its own account is [canceled](docs/API.md#orders-of-one-account). To try the engine with one key, start it with `-allow-self-trade`.
- **To change an open order**, send `PATCH /v1/orders/{id}` with another price, another quantity or both. It keeps its ID and what it has traded, and with less quantity at the same price also its place in the queue ([rules](docs/API.md#patch-v1ordersid)).
- **To only rest an order**, give it `"tif":"post_only"`. If it would trade at once it is rejected.
- **To wait for a price**, add a `stop_price`. The order is parked until a trade reaches that price ([stop orders](docs/API.md#stop-orders)).
- **Without Docker**, [build it with Go](docs/REFERENCE.md#from-source).

### Send an order again

If no answer arrives, send the same request with the same `client_id`. You get the order that the engine already has, until 24 hours after the order ended. Later, or if the server's clock [jumps ahead](docs/REFERENCE.md#if-the-clock-jumps), the same request places a new order.

### Learn of a fill

- **The buyer** above reads it in the answer.
- **The seller**, whose order was waiting, has [a stream of its position and its fills](docs/API.md#your-own-orders-and-fills) on the WebSocket `/v1/stream`. After a break it goes on where it stopped, and on request it cancels your open orders if it breaks.
- **At any time**, `GET /v1/orders` lists your open orders and what is filled.

## When something goes wrong

**A crash of the engine loses nothing it has answered.** A test kills it again and again while orders trade, and compares every trade, order and level after each restart. [Twelve hours with 9 million orders and 64 kills](bench-results/long-run/README.md) lost none either. Other failures can cost more:

- **The machine crashes or loses power.** You can lose the commands of the last 10 ms and those taken during the disk write then running. With many symbols it is more: at full load the slowest 1% of the commands took at least 0.32 s to reach the disk with 1,000 symbols, and 1.4 s with 9,950 ([measured](docs/REFERENCE.md#after-a-crash) on a 4 vCPU cloud VM). With `-sync-interval=-1ms` the engine writes to disk before every answer: it is slower, and nothing answered is lost.
- **The disk is full.** A symbol whose log cannot be written answers `500 log_failed` and takes no more orders or cancels. `/healthz` names it, its book can still be read, and other symbols go on while they can write. Free some space, then restart the engine and not the machine. An order whose answer holds `order` was placed. Send the others again with their `client_id`: none is placed twice.
- **The disk itself fails.** The answer is the same, but the last commands answered may be in memory only. A reboot or a new mount loses them. Run `engine backup` to another disk first, then follow [the steps](docs/REFERENCE.md#after-a-failed-disk).

**A restart** answers nothing until it has loaded each symbol's last snapshot and replayed the log written after it. With 200,000 open orders and millions of `client_id`s that took [8 to 34 seconds](docs/REFERENCE.md#how-long-a-restart-takes). A smaller `-segment-size` shortens it.

[The reference](docs/REFERENCE.md) covers flags, files, [backups](docs/REFERENCE.md#backup-and-restore), [leaked keys](docs/REFERENCE.md#a-leaked-key), [alerts](docs/prometheus/alerts.yml), upgrades and memory.

## Results

Thousands of symbols are slower than one, as each has its own log. Version 0.4.0 on a rented AMD EPYC 9655P with 8 vCPUs, unless a row says otherwise:

| What | Result |
|---|---|
| Order to trade message, 10,000 requests/s | [p50 0.58 ms, p99 1.6 ms, p99.9 14 ms, largest 150 ms](docs/BENCHMARKS.md#end-to-end) |
| Highest rate with p99 under 5 ms | [25,000 requests/s](docs/BENCHMARKS.md#end-to-end) |
| Engine without HTTP | [1.22M commands/s with 1 symbol, 0.37M with 10,000](docs/BENCHMARKS.md#many-symbols) |
| The same on a 4 vCPU cloud VM with a slower disk, before the last changes of v0.4.0 | [931,000 commands/s with 1 symbol, 188,000 with 9,950](bench-results/many-symbols/README.md#the-code-of-d110) |
| Matching core of v0.3.0, one symbol | [13.2M to 18.4M commands/s](docs/BENCHMARKS.md#matching-core) |
| Its memory with 1M resting orders | [124 MiB](docs/BENCHMARKS.md#matching-core) |
| Restart, 200,000 resting orders, 131,072 commands after the snapshot, no `client_id`s | [0.20 s after 1M commands, 0.19 s after 105M](docs/BENCHMARKS.md#restart) |
| v0.3.0 and other engines, slowest scenario | [this book 13.7M messages/s in batches and 5.9M one by one; CppTrader 13.0M, Kautenja 9.1M](docs/BENCHMARKS.md#against-other-engines) |

With 1 symbol and no HTTP v0.4.0 takes 3.0% more time than v0.3.0. The rows of v0.3.0 are from an EPYC 9655, and v0.4.0 has the same core.

Of the 0.58 ms, 0.42 is the load generator's own timer: at the median the reply comes 0.11 ms after the request.

**Against other engines**, on the public [flash1-dev benchmark](https://github.com/flash1-dev/matching-engine-benchmark), this book is faster than Kautenja in batches. The runs do not decide between it and CppTrader. One by one, it is slower than both.

**Are the trades right?** An earlier version gave the reports that the benchmark publishes for [all 10,000 seeds in five scenarios](docs/BENCHMARKS.md#published-seeds). CI checks 20 new seeds on every push.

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

`Book.Orders`, `Book.Stops` and `Restore` save and rebuild a book, and [`book/doc.go`](book/doc.go) explains the events. Before v1.0.0 a minor version may change the package.

## Limits

- **Orders:** limit and market with GTC, IOC, FOK and post-only, and [stop orders](docs/API.md#stop-orders).
- **No balances or settlement.** The operator gets each trade [with both accounts](docs/API.md#the-operator) to settle.
- **One process on one machine**, with no replica and at most 65,536 symbols.
- **No TLS of its own:** without [nginx before it](docs/REFERENCE.md#tls) keys cross the network in clear. A [leaked key](docs/REFERENCE.md#a-leaked-key) works until a restart unless [the operator's port](docs/REFERENCE.md#in-a-container) is open.
- **Open to read.** Without a key one can read the book, the trades with both order IDs, and `/metrics`, which [can tell of stop orders](docs/API.md#stop-orders).
- **[Memory](docs/REFERENCE.md#memory-and-open-files):** the `client_id`s of a day of 100 orders a second take 1.3 to 1.5 GB, and the process about twice that. `-client-id-retention` shortens the 24 hours.

## More

[API](docs/API.md) · [Reference](docs/REFERENCE.md) · [Benchmarks](docs/BENCHMARKS.md) · [Design decisions](docs/DECISIONS.md) · [Specification](docs/SPEC.md) · [Tasks](docs/TASKS.md) · [MIT licence](LICENSE)
