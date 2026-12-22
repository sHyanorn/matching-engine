# matching-engine

[![CI](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/sHyanorn/matching-engine/actions/workflows/ci.yml?query=branch%3Amain)

A limit order book matching engine in Go: price-time priority matching, REST and WebSocket APIs, and a write-ahead command log that replays to the same book.

- **6.25M to 8.88M commands/s** in the matching core on one symbol, on a 4 vCPU cloud VM: medians over books from empty to 1M resting orders.
- **p99 of 4.2 ms from order to trade push** at 10k requests/s on another 4 vCPU cloud VM, with two snapshots in each run of 300 s; 3.6 ms there for the version before the command log had segments and snapshots.
- **A process crash loses no acknowledged command:** a test kills the engine under load and checks every order after the restart.
- **Same reports as other engines** on the [flash1-dev benchmark](docs/BENCHMARKS.md#published-seeds), which drives matching engines through a C interface: on a laptop, the book's reports matched, by hash, those other engines agree on for each of the benchmark's 10,000 seeds in five scenarios at commit c5b2395, which holds D056 and D057, with its state matching that of the open C++ engine Liquibook on 100 of them. CI checks 20 fresh seeds on every push.

```text
clients → HTTP/WebSocket API → per symbol: bounded queue → goroutine → order book
                                                           └─ write ahead → command log
```

<p align="center"><img src="docs/img/demo.gif" width="800" alt="The order book page following BTC-USD while cmd/loadgen sends 2,000 requests per second"></p>

## Results

Measured on two 4 vCPU cloud VMs and a laptop; [docs/BENCHMARKS.md](docs/BENCHMARKS.md) says which figure comes from which. All but the end-to-end p99 on the cloud VM were measured before the command log had segments and snapshots, in which the matching core has no part.

| Metric | Value |
|---|---|
| Core throughput, one symbol, cloud VM | 6.25M to 8.88M commands/s; 1.3 to 2.3 times an earlier version of this book on the same VM |
| End to end, order to trade push, cloud VM, 10k requests/s (70% orders, 30% cancels) for 300 s ([details](docs/BENCHMARKS.md#with-segments-and-snapshots)) | p50 0.28 ms, p99 4.2 ms, p99.9 15 ms, largest 105 ms; before segments and snapshots 0.28, 3.6, 9.4 and 71 ms. While a snapshot is written requests wait longer for a processor |
| End-to-end p99 on a laptop, in WSL2, before segments and snapshots ([details](docs/BENCHMARKS.md#on-a-laptop)) | 0.97 ms at 10k requests/s; under 5 ms up to 25k; 105 ms at 71,429 requests/s, which carry the [SPEC](docs/SPEC.md)'s target of 50,000 orders/s |
| Matching core heap, 1M resting orders (`BenchmarkRestingOrders`) | 124 MiB |
| Matching core against CppTrader and Kautenja, on a laptop in WSL2 ([flash1-dev benchmark](docs/BENCHMARKS.md#on-the-laptop), every run hash-checked) | Median of the worst scenario, as the benchmark ranks, on 2026-12-07: CppTrader 10.59M messages/s, taking one message per call; Kautenja 9.94M, taking many per call; this book 10.57M with many and 5.16M with one. CppTrader won at least 8 of 10 rounds against this book with many in three of five scenarios and Kautenja in four, and this book all 10 against Kautenja in one; D055 calls an engine faster only with 8 of 10 in every scenario, so none is. On 2026-12-06, before D056 and D057, both were faster than this book in all 10 rounds of every scenario |
| Test coverage | 93% of statements |

## How it works

```mermaid
flowchart LR
    client(["clients"])
    subgraph process["engine"]
        api["HTTP and WebSocket API<br>internal/api"]
        subgraph symbol["each symbol"]
            queue[["bounded queue"]]
            market["market goroutine<br>internal/engine"]
            book["order book<br>book"]
            log[("command log")]
        end
    end
    client -- "orders, cancels, queries" --> api
    api --> queue --> market
    market -- "apply" --> book
    market -- "write ahead" --> log
    market -- "events" --> api
    api -- "snapshots, deltas, trades" --> client
```

- **One goroutine per symbol** owns its book and log, so books need no locks and each book's results are deterministic: replaying its command log reproduces them ([D003](docs/DECISIONS.md)). Requests reach it through a bounded queue; when it is full, orders and cancels get 503 at once and queries wait for room (D020, D024).
- **The book** keeps price levels in a hand-written red-black tree with a FIFO queue per level (D004), and an index by order ID makes a cancel O(1). Prices and quantities are integers (D002).
- **The command log** gets each batch written to the operating system before the batch is applied and answered, so a crash of the process loses no acknowledged command: a test kills the engine under load and checks every order after the restart. A background goroutine fsyncs the log every 10 ms by default (D017, D031). Replaying it rebuilds the same book (D016). Each symbol's log is split into segments; after each sealed segment a background goroutine writes a snapshot of the symbol's state and then removes the segments it covers, so a restart restores the snapshot and replays only the log after it (D072, D073, D074). One engine at a time owns the data directory (D028).
- **The stream** sends each subscriber a full snapshot, then the levels each command changed, numbered without gaps; a client that falls behind is disconnected and resubscribes (D018, D026).

## Run it

With Docker:

```bash
docker compose up -d --wait
docker compose run --rm loadgen -rate 2000 -warmup 0s -duration 60s
```

Open http://localhost:8080 for the live book. With Go 1.27.5 or later, from the repository root, `make run` starts the engine with a key for account 1 in `keys/client.key`, and `go run ./cmd/loadgen -key-file keys/client.key -rate 2000 -warmup 0s -duration 60s` sends it order flow. Orders need the key ([D060](docs/DECISIONS.md)). To place one by hand, copy out the key compose made with `docker compose cp keys:/keys/client.key client.key`, or use `keys/client.key` after `make run`:

```bash
curl -s localhost:8080/v1/orders -H "Authorization: Bearer $(cat client.key)" \
  -d '{"symbol":"BTC-USD","side":"buy","type":"limit","price":10000,"qty":5}'
```

An order with a `client_id` can be sent again safely, after a timeout for example: the second request places nothing and returns the first order ([API](docs/API.md#post-v1orders)).

`make help` lists the test, benchmark, fuzz and load-test targets.

## Use the matching core

The matching core is the package [`book`](book), which other Go modules can import ([D059](docs/DECISIONS.md)); the rest of the engine stays internal. Its version numbers follow semantic versioning, and while the major version is 0 a minor version may change the API.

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
		{Kind: book.CommandNewOrder, OrderID: 2, Side: book.Sell, Type: book.Limit, TIF: book.GTC, Price: 102, Qty: 5, Timestamp: 2},
		{Kind: book.CommandNewOrder, OrderID: 3, Side: book.Buy, Type: book.Limit, TIF: book.GTC, Price: 102, Qty: 7, Timestamp: 3},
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
seq 3 accepted order 2 maker 0: 5 @ 102
seq 4 rested order 2 maker 0: 5 @ 102
seq 5 accepted order 3 maker 0: 7 @ 102
seq 6 trade order 3 maker 1: 5 @ 101
seq 7 trade order 3 maker 2: 2 @ 102
ask 102: 3 in 1 order(s)
```

The caller numbers the orders and stamps the commands; the book only matches them. The [package documentation](book/doc.go) gives the events each command produces and the rules they keep. CI gets the package from a fresh module on every push, runs its examples and this program, and compares the output with the one above. [`Book.Orders`](book/snapshot.go) saves a book as its resting orders and [`Restore`](book/snapshot.go) rebuilds it from them ([D064](docs/DECISIONS.md)).

## Limits

- The throughput VM is noisy: the 10 runs of the old or the new book on one benchmark differ by up to 1.96 times in time per command, and the book's speedup over its earlier version is measured on that VM only.
- The comparison with CppTrader and Kautenja ranks the engines on this laptop only: two slots, one seed per scenario, light work on the Windows side during the first that its protocol (D055) rules out and no record of what ran there during the second, and Windows choosing a performance or a low-power core for each pinned vCPU; the benchmark's own table, from Graviton4, is not compared.
- The benchmark's hash and its 34 conformance cases both check one canonical text, which leaves out a cancel ack's quantity and the order of a message's reports of different types; [`internal/harness/harness_test.go`](internal/harness/harness_test.go) pins both for this book.
- 50k requests/s is past what the VM of the end-to-end figures carries together with the load generator, before segments and snapshots as after: one of five runs there was valid ([details](docs/BENCHMARKS.md#with-segments-and-snapshots)).
- The end-to-end figures of the cloud VM and of the laptop differ in hardware, Go version and engine code, and nothing measured here says which of these accounts for the difference.
- A crash of the machine or a power loss can lose acknowledged commands: those of the last fsync interval, plus those taken while an fsync was still running (D017, D031).
- A data directory made by v0.2.0 or earlier keeps its resting orders, order IDs and `client_id`s, so a retry gets the order it already placed. Its IDs keep the symbol in 8 bits, so it serves at most 256 symbols: started with more, the engine refuses and leaves it as it was, and more symbols need a new data directory ([D070](docs/DECISIONS.md)).
- An engine older than this version refuses a data directory this version has started on: its logs carry version 4 headers. A failed first start of this version leaves the directory as it was, and a crash during that start leaves one an older engine reads as before or refuses, except where making a hard link to the old log fails, as on a file system with no hard links such as FAT: the engine then renames the log, and the crash can leave a symbol without its log, which an older engine starts with an empty book ([D072](docs/DECISIONS.md)).
- A symbol's files are its newest snapshot, the segment being written and the sealed segments no snapshot covers yet, and the snapshot after each seal removes the segments it covers. A segment is sealed at 64 MiB by default, or above 16 symbols at 1 GiB divided among them, and `-segment-size` sets another size ([D072](docs/DECISIONS.md)). Nothing bounds their total: the snapshot grows with the resting orders and the `client_id` names, which never expire; while snapshots fail every sealed segment is kept, and the files a snapshot covers that could not be removed stay until the symbol's next snapshot or the next start removes them; and a segment grows past its size until the next one is ready, which takes longer while every fsync place is busy ([D073](docs/DECISIONS.md), [D074](docs/DECISIONS.md)).
- Each symbol holds up to two files open, so 10,000 symbols need 20,056 open files with the process's own, and the engine leaves room for at least 32 network connections, 20,088 in all. Its connections over REST, WebSocket, OE1 and pprof together never exceed what the limit on open files leaves after the symbols, and it closes any more as it accepts them, so no connection takes a file a symbol's log needs. Where the system limits open files, the engine refuses to start below what its symbols and 32 connections need: raise the limit with `ulimit -n` or `LimitNOFILE` ([D072](docs/DECISIONS.md)).
- Throughput and memory at 2 to 10,000 symbols and restart time with a snapshot have a fixed protocol ([D069](docs/DECISIONS.md), [D075](docs/DECISIONS.md)) and no figures yet.
- The commands of each sealed segment are applied a second time in the background, to build the snapshot ([D073](docs/DECISIONS.md)). At full load that takes processor time from the engine, and it is not yet timed on the machine of the core figures.
- A restart with a snapshot takes time that grows with the live state: the resting orders and the `client_id` names. Names never expire, so when every order carries a `client_id` the snapshots and the restart time grow with every order placed: the named capped set of D075 holds 782,991 names after 1,179,648 commands and 5,831,673 after 10,616,832, 0.55 a command, as `TestWriteRestartSet` reports ([D063](docs/DECISIONS.md), [D073](docs/DECISIONS.md)).
- A damaged snapshot stops the engine at start, as a damaged sealed segment does: the segments it covered are gone ([D074](docs/DECISIONS.md)).
- Trade pushes carry the maker's and the taker's order IDs, so the ID of an order that traded is public.
- Keys cross the network in clear: none of REST, WebSocket and OE1 has TLS, and compose publishes the port on 127.0.0.1 only (D060). The engine reads its keys only when it starts, so changing one takes a restart, which ends OE1 sessions.

## Layout

| Path | What it holds |
|---|---|
| [`book`](book) | The matching core: price levels, matching, events; no I/O, clock or randomness. The one public package |
| [`internal/engine`](internal/engine) | Per-symbol goroutines, the command log and replay, order IDs, subscriptions |
| [`internal/api`](internal/api) | REST, WebSocket, metrics and the order book page |
| [`cmd/engine`](cmd/engine) | The service |
| [`cmd/loadgen`](cmd/loadgen) | An open-loop load generator that measures latency |
| [`internal/flow`](internal/flow) | The reproducible order flow both benchmarks use |

Docs: [API](docs/API.md) · [Benchmarks](docs/BENCHMARKS.md) · [Design decisions](docs/DECISIONS.md) · [Specification](docs/SPEC.md) and [tasks](docs/TASKS.md). Licence: [MIT](LICENSE).
