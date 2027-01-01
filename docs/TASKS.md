# Task List

Check off each item when it is done. All tests must pass at the end of every milestone.

## M0 Project setup
- [x] Confirm the go.mod module path; add staticcheck and golangci-lint configuration
- [x] Define the core types: Order, Side, OrderType, TIF, Trade, Event, Command
- [x] Write a Makefile: test, bench, fuzz, lint, run

## M1 Order book core
- [x] Implement the ordered price-level structure (red-black tree or skip list), with its own unit tests
- [x] Implement the FIFO doubly linked list for PriceLevel
- [x] Implement resting and matching of limit GTC orders
- [x] Implement cancels (O(1) lookup)
- [x] Implement L2 market depth queries
- [x] Table-driven matching scenario tests, at least 20 scenarios

## M2 Full order types and correctness
- [x] Market orders
- [x] IOC and FOK
- [x] Invariant check function `book.CheckInvariants()`
- [x] Property test: 100,000 random commands, checking invariants after every step
- [x] Fuzz test `FuzzBook`

## M3 Engine layer
- [x] Event loop with one goroutine per symbol
- [x] Command log (append-only file) and replay
- [x] Replay determinism tests
- [x] Event bus with fan-out to subscribers
- [x] Backpressure via bounded channels

## M4 Network API
- [x] REST API with input validation
- [x] WebSocket subscriptions and streaming, with message sequence numbers
- [x] Graceful shutdown (stop accepting, drain the queue, flush the log)
- [x] Prometheus metrics: order count, trade count, queue length, latency histogram
- [x] Integration tests

## M5 Performance
- [x] Matching core benchmarks
- [x] `cmd/loadgen` reproducible order flow generator
- [x] End-to-end latency measurement
- [x] pprof analysis and at least one data-backed optimization (e.g. object pooling to reduce allocations)
- [x] Write `docs/BENCHMARKS.md`, with charts

## M6 Presentation
- [x] Dockerfile and docker compose
- [x] README (English version only): introduction, architecture diagram, performance table, GIF, quick start
- [x] Optional: simple web order book visualization
- [x] Tidy up DECISIONS.md so that every decision has a rationale

## Review follow-ups
- [x] `book_delta` and REST events carry each changed level's order count
- [x] loadgen checks every trade push: none missing, duplicated or out of order
- [x] Recovery test that kills the engine under load and restarts it
- [x] Benchmark replay of the command log
- [x] Tighten README and API wording to match the implementation
- [x] Rerun the end-to-end sweep, and a sweep with an fsync per batch
- [x] Rerun the core benchmarks on the machine of the end-to-end sweep
- [x] Build with Go 1.27.3

## M7 Faster core and a same-machine comparison
- [x] Per-command latency benchmark for Book.Apply, with the clock's own cost
- [x] Open-addressing order index with incremental growth, checked by CheckInvariants
- [x] Reuse the nodes of orders that leave the book
- [x] Adapter for the flash1-dev matching engine benchmark
- [x] Results against reference engines on the same machine
- [x] Update BENCHMARKS and README with the results

## M8 Binary order entry
- [x] Protocol text and codec: docs/API.md, D041, `internal/oe`
- [x] Session server with Ping only, and loadgen's binary mode against it
- [x] One pair of rented machines: deployment, results retrieval and the network floor
- [x] Orders and cancels over a session
- [x] Session resume after a broken connection
- [x] loadgen sends the SPEC §9 flow over OE1
- [x] loadgen flows R1, R2 and T, and the trades counter check over OE1 (D048)
- [x] Optional spin, lock and pin mode of the OE1 path (D049)
- [x] Spin benchmarks: a reader at the session limit, and the mode against blocking (bench-results/spin)
- [x] Pilot runner and engine supervisor (`cmd/pairrun`, `scripts/pair.sh supervise` and `matrix`); `scripts/pair-test.sh pilot` rehearses them on one machine (D050)
- [x] Diagnostics for the pilot runner: a per-second series in loadgen's report, CPU counters, a wake meter, the engine's output, a masked log copy of the results (D051)
- Not done, closed by D052: Pilot pair: every flow five times, and the tuning comparisons (`bench-results/pair-pilot-1`, `bench-results/pair-pilot-2`)
- Not done, closed by D052: Four more pairs with the configuration fixed
- Not done, closed by D052: Publish every run, each latency with its pair's floor and as a range over pairs
- [x] Count OE1 commands in the orders, cancels and trades metrics
- [x] Publish both pilots' results and close the measurement between two machines (D052)

## Latency on one machine
- [x] End-to-end sweep on a laptop in WSL2, up to 71,429 requests/s (D053, `bench-results/laptop-e2e`)
- Not done, ended after 2 of its 5 rounds by the stop rule of D050: Pilot matrix over loopback on the same laptop; every OE1 run failed the send lag bound (D053, `bench-results/laptop-matrix`)

## M9 Public package and order entry keys
- [x] Build with Go 1.27.5
- [x] The matching core is the public package `book`, with a package example and a CI job that gets it from a fresh module (D059)
- [x] Command log version 2 records each command's account; a cancel by another account is refused, and replay refuses it again (D061)
- [x] Orders and cancels need a key, over REST and over OE1 version 2 (D060)
- [x] loadgen, compose, the scripts and the pair runner send keys
- [x] Release workflow: a two-platform image with licences and provenance, and release notes (D062)

## Snapshots and log truncation
- [x] A book is saved as its resting orders and restored from them: `Book.Orders`, `book.Restore` (D064)
- [x] The SPEC §9 flow capped at a number of resting orders, so histories of any length end with the same live state (`flow.Capped`)
- [x] Log segments, the snapshot file and its writer, and the log truncated behind each snapshot (D072, D073, D074)
- [x] End to end at 10,000 requests/s with and without segments and snapshots (`bench-results/e2e-segments`)
- [x] Restart time at 1M, 10M and 100M commands, with and without a snapshot, on the rented machine (D075, D100)

## M10 Scale to 10,000 symbols
- [x] Order IDs carry the symbol's index in 16 bits; command log version 3 names the layout (D065, D066)
- [x] A data directory of v0.1.0 opens with its orders, IDs and client_ids, and keeps IDs with the symbol in 8 bits and at most 256 symbols (D070)
- [x] Per-symbol queue and history defaults keep the totals of 256 symbols; `-symbols-file`; OE1 refused above 256 symbols (D067)
- [x] At most 32 log fsyncs at once, no fsync timer for an idle symbol, missing logs created in parallel (D068)
- [x] Replay of every symbol compared byte for byte: 300 symbols under the race detector, 10,000 in CI
- [x] loadgen `-symbols-file`; end-to-end run in CI at 10,000 symbols with every book compared across a restart
- [x] Throughput and memory from 1 to 10,000 symbols on the rented machine (D069, D100)
- [ ] README, BENCHMARKS and release notes

## M11 Everyday needs of a small exchange
- [x] `GET /v1/orders`: an account's open orders, in pages (D077)
- [x] Trades numbered per symbol, `GET /v1/trades/{symbol}`, and how a client reconnects without a gap (D078)
- [x] A client_id expires some time after its order has ended (D079)
- [x] The page and the start log name the server's own symbols
- [x] The limits of price and quantity stand in the error and in API.md
- [x] Kill tests in which orders trade
- [x] README of at most 1,500 words, a reference page, release notes of v0.2.0

## v0.2.1
- [x] A start that leaves out a symbol the data directory holds is refused (D080)
- [x] `engine -version`; the start log says the version, what was recovered and when a directory was converted
- [x] README and reference for the published image: first start, another account, upgrade

## v0.3.0: operating a venue for a week
- [x] A directory with files of a symbol and no segment of its log is refused, and no crash leaves one (D081)
- [x] `engine backup` of a running engine, with the restore and its check in the reference (D082)
- [x] The steps for a leaked key; keygen does not put one back (D083)
- [x] A health check in the image, and `--restart` in the documented `docker run` (D084)
- [x] Start times with the default settings, with and without a snapshot (D087)
- [x] Metrics of the data directory, the open orders and the `client_id`s, and alert rules (D085)
- [x] A clock that jumps is logged and counted (D086)
- [x] A refused directory names the user it must belong to; another symbol in a container

## v0.3.0: what the operator of a venue needs
- [x] The operator has keys and a port of its own (D090)
- [x] Each trade with both accounts, on disk before it is told, live and after a break (D091)
- [x] The operator cancels all open orders of an account, of a symbol, or of an account in one symbol (D092)
- [x] A symbol can be halted, and a restart keeps it halted (D093)
- [x] Limits per symbol on price and quantity (D094)
- [x] An account does not trade with itself, unless `-allow-self-trade` is set (D095)
- [x] Backups, refusals and halts together with the upgrade from v0.2.1; release notes of v0.3.0

## v0.3.1: after a failed disk
- [x] After a failed fsync no file with answered commands is emptied or named (D120)
- [x] A start puts on disk what it reads, and says what the disk lacked (D121)
## The speed of v0.3.0
- [x] The rules of the measurement on one rented machine, before its first run (D100)
- [x] One command that measures v0.3.0 there, goes on after a restart and ends with one archive (`bench-results/rented`)
- [x] The run, its results in `bench-results/rented` and docs/BENCHMARKS.md
- [x] README: one machine and one version in its table, and a figure for more than one symbol
- [x] What the p50 at low rates is made of: most of it is a wait in loadgen (`bench-results/loadgen-timer`)
- [ ] loadgen sends each request when it is due at low rates too

## v0.4.0: many symbols
- [x] The documents say what a power loss takes with many symbols, and how fast the engine is with them
- [x] The logs of more than 100 symbols are fsynced in shared rounds (D110)
- [x] A power cut and a failing disk under a running engine, each by one command (`scripts/power-cut.sh`, `scripts/disk-error.sh`)
- [x] After a failed write the log is read back, and what is in it takes effect (D122)
- [x] The start on a failed disk and the power cut at a seal, both ways of fsyncing, in the same two scripts
- [x] The same speeds on a second machine, and the figures of the release notes and documents for both (`bench-results/many-symbols/second-machine.md`)
- [x] The rules for measuring v0.4.0 beside v0.3.0 on a rented machine, before its first run (D124)
- [x] That run, its results in `bench-results/rented/v0.4.0`, and its figures in the README, docs/BENCHMARKS.md and the release notes

## v0.5.0: what a trader can send
- [x] An order can be amended in one command, over REST and OE1, and keeps its ID (D125)
- [x] An amend that is sent again is done once (D126)
- [x] Post-only orders (D127)
- [x] The operator's cancel finds orders that an amend has moved (D128)
- [x] Both commands in the random stream, the fuzz targets, the plain book, the replay tests, the kill tests and the full disk
- [x] The speed of a stream without them beside v0.4.0, one line of which failed, and the cost of an amend (D129, `bench-results/amend`)

## v0.5.0: an account's own stream
- [x] What it may cost, fixed before any run (D134)
- [x] Every fill of an account's orders and the end of each, on one stream, live and after a break or a kill (D130, D131)
- [x] How a client joins or goes on after a `reset` without losing or doubling a fill (D133)
- [x] Open orders canceled when the stream breaks, also with the engine (D132)
- [x] docs/API.md with a client that a test runs
- [x] The runs of D134: 1,000 streams cost more than their line over HTTP, and the other three held (`bench-results/account-stream`)
- [x] A client that reads slowly is not closed and keeps its orders, and no message has over 32,768 bytes (D130)
- [x] No order that was placed after a break is canceled by the next start, and no account that has unsubscribed (D132)
- [x] An account has 16 streams at most, with the runs that say why (D134)
- [x] A key is looked up by its hash, however many there are (D142)
- [x] A restored backup gives out no order ID again (D153)
- [x] A client takes its position from a ledger of its own trades, and random histories hold the client of docs/API.md to it (D154, D155)
- [x] The engine tells an account its position, and the ledger is gone (D157)

## v0.6.0: stop orders
- [x] The rules, and a plain book written from them before the code (D135, D136)
- [x] Stop-limit and stop-market orders in `book`, over REST and in the stream of an account
- [x] In the command log and the snapshots, and directories of earlier versions open (D137)
- [x] What other accounts can learn of a parked order, closed or written down (D138)
- [x] The kill tests with stop orders that are placed, amended, triggered and canceled
- [x] A number that an account can have parked on a symbol (D143)
- [x] What they cost whoever sends none, two lines of which failed, and how long many of them hold up a symbol (D139, `bench-results/stops`)
- [x] A stop price of 0 or null is refused and not taken for one left out (D160)
- [x] The status of an order says that it was triggered (D161)
- [x] The client of docs/API.md with stop orders, in random histories (D175, `bench-results/example-client`)
- [x] What parked orders take in memory, and a snapshot that has room for them from the start (D176, `bench-results/open-orders`)
- [x] Directories of v0.4.0 and v0.5.0 with every position, and the way back (`bench-results/upgrade`)

## v0.7.0: accounts and keys, and TLS
- [x] TLS in the engine or before it: both tried and timed in turns (`bench-results/tls`)
- [x] The operator has the keys file read again, and a file with a mistake changes nothing (D144)
- [x] A removed key does nothing once the reload has answered: 1,000 reloads under load, a kill during one, and twelve ways of attack (D145, `bench-results/keys`)
- [x] The streams of a removed key cancel nothing after that either, which a second reader found
- [x] What it costs an order, by a rule fixed before the run, which failed by one of four figures after D162 (D147)
- [x] Each reload and each start name the accounts that have orders and no key (D162)
- [x] nginx before the engine, with a compose file, and what it does to quiet, lost and restarted connections (D146)
- [x] The client of docs/API.md while its key is changed, in random histories (D155)
