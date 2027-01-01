# Benchmarks

End to end, with many symbols and for a restart these are the figures of version 0.4.0 (0df6ba1), beside 0.3.0 (1397d8c). Those of the matching core and of other engines are of 0.3.0, as that code is the same in 0.4.0. The [README](../README.md#results) has them in short.

The SPEC asks for a p99 under 5 ms at 50,000 orders per second, which is 71,429 requests/s of this flow. It is not met: three of the five runs there are invalid.

**The machines** are two Runpod `cpu3c` with 8 vCPUs, both threads of 4 cores, and 16 GB, on Linux 6.8, each rented for one run that ended on 2026-12-24. 0.4.0 ran on an AMD EPYC 9655P, where an fsync of 4 KiB takes 0.07 ms at the median. The core and the other engines ran on an EPYC 9655, with 0.05 ms. Everything is built with Go 1.27.5.

**The rules** were fixed before the first measurement ([D100](DECISIONS.md), [D124](DECISIONS.md)). Figures are medians of the runs. Two versions are compared by pairs of runs, one right after the other, and called different only at p < 0.05 in a sign test. No run was void. Every run is in [`bench-results/rented/v0.4.0`](../bench-results/rented/v0.4.0/README.md) or [`v0.3.0`](../bench-results/rented/v0.3.0/README.md), and sections that name another machine use older code.

## End to end

[`cmd/loadgen`](../cmd/loadgen) offers the SPEC §9 flow at a fixed rate over 64 keep-alive connections, 70% new orders and 30% cancels. Request i is due at t0 + i/rate whatever the replies, and latency counts from the due time, so a stall is charged to every request it delayed ([D030](DECISIONS.md)). It runs from there to the first trade push for the order on the WebSocket. A run is valid only if 99% of the rate went out, no request failed and every trade was pushed once and in order ([D036](DECISIONS.md)). Each run has a fresh engine with one symbol and an fsync every 10 ms, held to 4 vCPUs, and loadgen has the other 4.

**At 10,000 requests/s**, 10 runs of 300 s of each version, all valid, in ms:

| Version | p50 | p90 | p99 | p99.9 | Largest |
|---|---|---|---|---|---|
| 0.4.0, median | 0.582 | 1.14 | 1.57 | 14.0 | 72.1 |
| 0.4.0, range | 0.569 to 0.599 | 1.13 to 1.15 | 1.33 to 6.50 | 4.90 to 58.1 | 21.5 to 150 |
| 0.3.0, median | 0.581 | 1.14 | 1.54 | 9.51 | 59.3 |
| 0.3.0, range | 0.569 to 0.595 | 1.13 to 1.18 | 1.30 to 13.4 | 5.06 to 40.9 | 23.1 to 106 |

No difference between the versions shows at any of the five (p 0.109 to 1.000). Both use 50 µs of CPU per request.

**By rate**, 5 runs of 30 s each, latency in ms:

| Requests/s | p50 | p99 (range) | p99.9 | p99 of 0.3.0 | Due to sent, p50 | Sent to reply, p50 | CPUs busy: engine | loadgen |
|---|---|---|---|---|---|---|---|---|
| 5,000 | 0.59 | 1.23 (1.21 to 1.31) | 2.28 | 1.28 | 0.46 | 0.10 | 0.33 | 0.32 |
| 10,000 | 0.58 | 1.38 (1.35 to 1.45) | 3.81 | 1.35 | 0.42 | 0.12 | 0.55 | 0.54 |
| 15,000 | 0.18 | 1.80 (1.45 to 2.06) | 5.79 | 1.42 | 0.04 | 0.09 | 0.81 | 0.72 |
| 20,000 | 0.09 | 1.52 (1.35 to 3.07) | 7.14 | 1.27 | 0.02 | 0.06 | 1.12 | 1.03 |
| 25,000 | 0.10 | 2.79 (1.69 to 6.32) | 12.9 | 1.90 | 0.01 | 0.07 | 1.35 | 1.15 |
| 30,000 | 0.10 | 5.85 (2.74 to 11.9) | 15.5 | 7.41 | 0.01 | 0.07 | 1.53 | 1.37 |
| 40,000 | 0.10 | 18.5 (14.8 to 217) | 41.6 | 13.5 | 0.01 | 0.08 | 2.05 | 1.81 |
| 50,000 | 0.11 | 47.4 (30.2 to invalid) | 95.9 | 23.7 | 0.01 | 0.09 | 2.42 | 2.08 |
| 60,000 | 0.14 | 50.8 (45.5 to 165) | 90.8 | 43.0 | 0.01 | 0.12 | 2.75 | 2.36 |
| 71,429 | invalid | invalid (226 to invalid) | invalid | invalid | 14.4 | 0.48 | 3.06 | 2.29 |

- **Highest rate.** Both versions keep the median p99 under 5 ms up to 25,000 requests/s, and neither does at 30,000. On the EPYC 9655 0.3.0 kept it up to 50,000 ([`v0.3.0`](../bench-results/rented/v0.3.0/summary.txt)), so the two machines differ by more than the two versions do here.
- **Invalid runs** count as slower than any valid one. At 50,000 one run of 0.4.0 is invalid, and at 71,429 three of 0.4.0 and four of 0.3.0. In them loadgen sent under 99% of the rate, or fell behind on the trade stream and was disconnected as a slow consumer.

### The wait in loadgen's timer

Up to 10,000 requests/s most of the p50 is a wait in loadgen, before the engine sees the request. At 10,000, in the 300 s runs, a request goes out 0.42 ms after it was due at the median, and its reply comes 0.11 ms after it was sent at the median, with loopback and loadgen's own HTTP client included. In the p99 of 1.57 ms both have a part: that of the wait before the send is 1.08 ms, and from sending to the reply 0.81 ms. The timer adds 1.1 ms at most, so the p99.9 of 14.0 ms and the largest latency are stalls.

loadgen sleeps until the next request is due. Go rounds a sleep of under 1 ms up to 1 ms when the program has nothing else to run, so loadgen wakes about once a millisecond and sends all that came due since. From 15,000 requests/s on it is busy enough that the median request goes out in time; the p99 of the wait is still 0.95 to 1.09 ms up to 25,000. With the same engine and a loadgen that differs only in this sleep, the p50 at 5,000 requests/s falls from 0.64 to 0.14 ms on another VM ([`loadgen-timer`](../bench-results/loadgen-timer/README.md)).

### With segments and snapshots

On a VM with 4 vCPUs (Intel Xeon 2.30 GHz) at 10,000 requests/s, 3 runs of 300 s each, the p99 is 4.20 ms with segments and snapshots and 3.64 ms without, and the p50 0.28 ms with both ([`e2e-segments`](../bench-results/e2e-segments/README.md)). While a snapshot is written requests wait longer for a processor: in a trace of one, up to 4.5 ms against 0.4 ms before it.

### An fsync before every reply

With `-sync-interval=-1ns` the engine fsyncs each batch before it replies, so a machine crash loses no acknowledged command either. The run with the median p99 of 3, on a VM with 4 vCPUs (Intel Xeon 2.10 GHz) at commit 98ad32a, in ms ([`e2e-review`](../bench-results/e2e-review)):

| Requests/s | p50, every 10 ms | p50, every reply | p99, every 10 ms | p99, every reply |
|---|---|---|---|---|
| 10,000 | 0.20 | 0.48 | 1.76 | 2.81 |
| 15,000 | 0.18 | 0.53 | 3.37 | 4.85 |
| 20,000 | 0.19 | 0.58 | 5.14 | 7.99 |
| 25,000 | 0.20 | 0.72 | 7.41 | 14.5 |
| 30,000 | 0.22 | 0.83 | 10.7 | 21.2 |
| 40,000 | 0.32 | 63.7 | 22.7 | 254 |
| 50,000 | 0.98 | sent 38.2k/s | 41.1 | sent 38.2k/s |

![Latency by percentile at 20k/s, fsync every 10 ms against before every reply](img/latency-durability.svg)

- An fsync on this VM's disk takes 0.16 ms on average at 10k/s and up to 0.26 ms at 40k/s as the batches grow. Every command of a batch waits for it. At 40k/s the symbol's goroutine falls behind.
- With one symbol, as here, the interval fsync bounds what a machine crash loses to one interval of commands plus those taken during an fsync still running ([D031](DECISIONS.md)), and costs little. With many symbols a crash [loses more](REFERENCE.md#after-a-crash). An fsync per batch loses nothing acknowledged and costs more on a disk with slower fsyncs, such as the Windows runners' system disk below.

## Matching core

`BenchmarkApply` replays 65,536 commands of the SPEC §9 order flow ([`internal/flow`](../internal/flow)): GTC limit orders priced around the mid with a normal spread of 5 or 50 ticks, and about 30% cancels of earlier orders. Each pass starts from an empty book. `BenchmarkApplyDeep` runs the same flow on a book that also holds 10,000 or 1M resting orders outside the flow's prices. Medians of 10 runs, 0.3.0 against cb54d8d, the book before it reused the nodes of price levels ([D056](DECISIONS.md)):

| Book | Spread | ns per command, cb54d8d | ns per command, 0.3.0 | Commands per second, 0.3.0 | Allocations per command, cb54d8d → 0.3.0 |
|---|---|---|---|---|---|
| empty | 5 ticks | 81.2 | 74.5 | 13.43M | 0.30 → 0.23 |
| empty | 50 ticks | 87.2 | 75.8 | 13.20M | 0.35 → 0.12 |
| 10k resting | 5 ticks | 61.3 | 54.5 | 18.35M | 0.07 → 0.0007 |
| 10k resting | 50 ticks | 77.6 | 61.4 | 16.30M | 0.24 → 0.0004 |
| 1M resting | 5 ticks | 67.0 | 56.9 | 17.58M | 0.07 → 0.0008 |
| 1M resting | 50 ticks | 75.1 | 63.4 | 15.78M | 0.24 → 0.0005 |

0.3.0 is faster in all six, by 8% to 21% in the median pair (p 0.002, and 0.021 with 1M resting at 5 ticks). The SPEC target of 1M operations per second on one symbol holds 13 times over.

**Memory.** In the matching core alone, 1,000,000 resting orders on 1,000 price levels per side hold 123.7 MiB of heap, 129.7 bytes per order (`BenchmarkRestingOrders`). A book keeps the memory its orders took at its deepest point. The engine process holds more, among it the status of every resting order and of the last finished ones of each symbol: 100,000 up to 256 symbols, and above that 25,600,000 divided by the number of symbols (D022, D067).

## Amends

Changing one open order through the engine, each command answered before the next, on a shared cloud VM with 4 vCPUs ([`bench-results/amend`](../bench-results/amend/README.md)):

| Open orders | Amend, keeps its place | Amend, moves | Cancel and new order |
|---|---|---|---|
| 1 | 2.2 µs | 2.7 µs | 5.9 µs |
| 100,000 | 5.2 µs | 7.6 µs | 10.4 µs |

A stream without amends runs as before over HTTP. The core alone takes 0.9% longer for a command at a spread of 5 ticks, and no difference shows at 50. A program that sends one command after the other to the engine in its own process waits 4.0 to 6.0% longer than with 0.4.0, over the line of 2% set before ([D129](DECISIONS.md)).

## Stop orders

How long one trade that reaches many [stop orders](API.md#stop-orders) holds up its symbol, inside the engine and without HTTP, on a shared cloud VM with 4 vCPUs, the median of 20 runs ([`bench-results/stops`](../bench-results/stops/README.md)):

| Stop orders reached | They rest | Each trades with an order of its own |
|---|---|---|
| 10,000 | 5 ms | 10 ms |
| 100,000 | 94 ms | 159 ms |
| 1,000,000 | 1.3 s | 2.1 s |

An account can have 500 on a symbol, unless the operator allows more ([D143](DECISIONS.md)), so 1,000,000 take 2,000 accounts. Over HTTP on a slower machine, at 2.10 GHz, these held the symbol up for 1.9 s in one run when they rest, and for 3.2 to 3.7 s in six when each trades ([the reader's figures](../bench-results/stops/over-http.txt)). The engine then took about 2 GB of memory, or 1 GB where they rest, and in two of the seven runs an order on another symbol waited for 0.25 s.

Over HTTP at 10,000 requests/s, from an order to the push of its trade, medians of 20 rounds of an earlier build at 2.30 GHz ([`tail`](../bench-results/stops/tail.md)):

| Beside the load | p50 | p99 | p99.9 | Longest |
|---|---|---|---|---|
| nothing | 0.20 ms | 1.49 ms | 2.36 ms | 3.88 ms |
| 100,000 stop orders | 0.20 ms | 1.55 ms | 5.46 ms | 8.30 ms |
| 100,000 orders in the book | 0.20 ms | 1.56 ms | 5.39 ms | 7.81 ms |

The slowest answers wait for Go's garbage collector, which goes through all orders that the engine holds, of whichever kind.

On a slower machine, at 2.10 GHz, stop orders showed at the p99 too. This is 0.6.0 with them beside 0.5.0 without, medians of 20 rounds ([`v0.6.0`](../bench-results/stops/v0.6.0/summary.md)):

| Beside the load | p99 | p99.9 |
|---|---|---|
| nothing, 0.5.0 | 1.91 ms | 3.77 ms |
| 100,000 stop orders, 0.6.0 | 2.40 ms | 7.47 ms |
| Ratio (95%) | 1.26 (1.16 to 1.34) | 1.98 (1.74 to 2.16) |
| Rounds in which it was slower | 20 of 20 | 19 of 20 |

A stream without stop orders runs as in v0.5.0 over HTTP and in the core. A program that sends one command after the other to the engine in its own process waits up to 2.9% longer, over the line of 2% set before. That benchmark takes 1.6% longer (95%: 0.5% less to 5.8% more) when the global variables are moved in each round too, and 4.7% (3.2 to 7.1%) without the garbage collector ([`v0.6.0.txt`](../bench-results/stops/steps/v0.6.0.txt)). With 100,000 stop orders parked it waits 4 to 21% longer, about as with 100,000 other open orders, and the core takes 3.8 to 8.0% longer ([`v0.6.0`](../bench-results/stops/v0.6.0/summary.md)). An earlier build had 2.1 to 6.9% without stop orders, and 9.8% in the worst case with the variables moved, and [D139](DECISIONS.md) says what was found of the cause.

## Many keys and streams of accounts

Requests over HTTP, offered as fast as the engine takes them, with 1,000 keys on a shared cloud VM with 4 vCPUs. Medians of 20 rounds, in turns with the code before the streams ([`bench-results/account-stream`](../bench-results/account-stream/README.md)):

| Streams of accounts open | Requests/s before | Requests/s | Ratio (range) |
|---|---|---|---|
| none | 40,021 | 52,913 | 1.367 (1.212 to 1.667) |
| 1,000 | 40,021 | 47,723 | 1.201 (1.051 to 1.491) |

The engine finds a key in 0.09 µs, with one key as with 10,000. Before, it took 9.8 µs with 1,000 ([D142](DECISIONS.md)). With the old lookup on both sides the ratio is 1.012 without a stream. With 1,000 it is 0.862, below the line of 0.90 set before ([D134](DECISIONS.md)).

## Many symbols

1,048,576 commands of the same flow go to the engine from two senders, without HTTP, or to the books alone on one goroutine; each command's symbol is drawn uniformly or by Zipf ([D069](DECISIONS.md)). Median commands per second of 10 runs, with their range ([`summary.txt`](../bench-results/rented/v0.4.0/summary.txt), [`symbols/summary.txt`](../bench-results/rented/v0.4.0/symbols/summary.txt)). Time is that of a run of 0.4.0 against the run of 0.3.0 beside it, in the median pair:

| Symbols, uniform | 0.3.0 | 0.4.0 | Time | Books alone |
|---|---|---|---|---|
| 1 | 1.25M (1.16M to 1.50M) | 1.22M (1.02M to 1.45M) | 1.030 | 6.27M |
| 10 | 1.66M (1.60M to 2.23M) | 1.66M (1.61M to 2.12M) | 1.002 | 5.54M |
| 100 | 1.41M (1.37M to 1.46M) | 1.42M (0.56M to 1.70M) | 0.995 | 4.97M |
| 1,000 | 0.13M (0.08M to 0.56M) | 0.58M (0.54M to 0.72M) | 0.214 | 4.60M |
| 3,000 | 0.10M (0.07M to 0.26M) | 0.47M (0.39M to 0.56M) | 0.245 | 3.29M |
| 10,000 | 0.07M (0.03M to 0.20M) | 0.37M (0.34M to 0.45M) | 0.182 | 2.34M |

| Symbols, Zipf | 0.3.0 | 0.4.0 | Time | Books alone |
|---|---|---|---|---|
| 1 | 1.25M (1.16M to 1.45M) | 1.27M (1.17M to 1.48M) | 0.990 | 6.16M |
| 10 | 1.59M (1.50M to 1.82M) | 1.71M (1.54M to 1.93M) | 0.930 | 5.28M |
| 100 | 1.46M (1.34M to 1.54M) | 1.46M (1.32M to 1.69M) | 1.007 | 5.37M |
| 1,000 | 0.36M (0.29M to 0.53M) | 0.70M (0.64M to 0.80M) | 0.491 | 4.68M |
| 3,000 | 0.33M (0.26M to 0.56M) | 0.59M (0.52M to 0.63M) | 0.588 | 4.13M |
| 10,000 | 0.20M (0.15M to 0.27M) | 0.33M (0.32M to 0.42M) | 0.579 | 3.81M |

![Commands per second by number of symbols](img/symbols.svg)

- **From 1,000 symbols on 0.4.0 is faster,** in 10 of 10 pairs at each count, uniform and by Zipf (p 0.002). In 0.3.0 each symbol fsyncs its log on its own, and 0.4.0 fsyncs the logs of more than 100 symbols together ([D110](DECISIONS.md)).
- **With 1 symbol, uniform, 0.4.0 is slower:** it takes 3.0% more time, in 9 of 10 pairs (p 0.021). In the other five cases up to 100 symbols no difference shows (p 0.109 to 1.000). These are 12 comparisons at p < 0.05 each, so one can show a difference by chance.
- **On a slower disk,** on a 4 vCPU cloud VM with an fsync of 0.60 ms in place of 0.07, 0.4.0 took, before its last changes, 375,000 commands/s with 1,000 symbols against 34,000, and 188,000 with 9,950 against 11,000 ([`many-symbols`](../bench-results/many-symbols/README.md#the-code-of-d110)). On [a second VM](../bench-results/many-symbols/second-machine.md) it took 6.3 and 14 times as many as v0.3.1.
- **Memory.** An engine with 4,000,000 resting orders takes 2,151 MiB of resident memory with 1 symbol, 1,384 MiB with 10 and 1,926 MiB with 10,000, one run each. An engine with 10,000 empty books takes 139 MiB.
- **Idle**, with 10,000 symbols of one resting order each, it uses 0.0001 of a CPU.

## Restart

A start restores each symbol's newest snapshot and replays the log after it ([D073](DECISIONS.md)). Here one symbol holds 200,000 resting orders and no `client_id`s, and each start replays 131,072 commands after the snapshot. Median of 10 starts, and of 3 without a snapshot, with the files in the page cache ([D075](DECISIONS.md), [`restart/summary.txt`](../bench-results/rented/v0.4.0/restart/summary.txt)):

| Commands in the history | From the snapshot | Replaying all of it |
|---|---|---|
| 1,179,648 | 0.203 s | 0.57 s |
| 10,616,832 | 0.203 s | 5.2 s |
| 104,988,672 | 0.189 s | 45.8 s |

These are starts of 0.4.0 alone, so they say nothing against 0.3.0. D075 passes: the largest median is 1.07 times the smallest, and the rule asks for under 2. Each of the eight sets of files was checked once: a start from its snapshots gives the state that a replay of every record gives. The timed starts were not checked. The whole log of the largest history is 5.1 GB.

What is live takes time, however short the log:

| The same flow, 10,616,832 commands | From the snapshot |
|---|---|
| A `client_id` on every order, 5.8M held | 3.2 s |
| No cap on the book, 2.5M orders resting | 2.1 s |
| 10,000 symbols, 188,787 orders resting | 2.0 s |

With the default settings a start replays up to a full segment of each symbol, and [takes longer](REFERENCE.md#how-long-a-restart-takes).

## Against other engines

The [flash1-dev matching engine benchmark](https://github.com/flash1-dev/matching-engine-benchmark) drives one engine through a C interface with five scenarios, each of 1M orders and about 2M messages from seed 23, and checks every run's reports against a published hash. [`cmd/harness-adapter`](../cmd/harness-adapter) puts the book behind that interface ([D040](DECISIONS.md)). Under the rules of [D055](DECISIONS.md) every engine ran every scenario once in each of 10 rounds, after a state audit. The benchmark is at commit 424e4e5, the C++ engines at the commits it pins, built with GCC 13.3.0 at `-O3 -march=native`, and its two threads ran on two cores of one L3 cache. Median M messages per second ([`harness/summary.txt`](../bench-results/rented/v0.3.0/harness/summary.txt)):

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 14.06 | 5.98 | 13.71 | 12.02 |
| normal | 14.02 | 5.93 | 13.03 | 9.09 |
| swing-25 | 13.75 | 5.95 | 13.59 | 10.33 |
| swing-40 | 14.05 | 6.02 | 13.66 | 10.46 |
| flash-crash | 14.44 | 6.12 | 14.29 | 10.46 |
| Lowest, the benchmark's result | 13.75 | 5.93 | 13.03 | 9.09 |

- **Kautenja.** This book in runs is faster: it won all 10 pairs in every scenario.
- **CppTrader.** Neither is called faster. This book in runs won 9, 10, 8, 9 and 5 of the 10 pairs, and D055 asks for 8 in every scenario. The ranges of the runs overlap in all five:

  | Slowest to fastest run | static | normal | swing-25 | swing-40 | flash-crash |
  |---|---|---|---|---|---|
  | This book, in runs | 13.74 to 14.40 | 13.19 to 14.17 | 13.08 to 14.17 | 13.85 to 14.25 | 13.79 to 14.56 |
  | CppTrader | 13.29 to 14.16 | 12.36 to 13.25 | 12.25 to 13.85 | 12.69 to 14.20 | 13.62 to 14.81 |

- **How messages arrive.** This book and Kautenja take them in runs through `engine_on_batch`, and this book also hands its reports over in runs. CppTrader's adapter takes one message per call. With one message per call this book lost every pair to both. The benchmark takes the figure in runs, as it is higher by more than 0.1M.
- **Correctness.** All 200 runs and 20 audits have the published hash and are VALID. On the benchmark's 34 conformance cases this book's reports equal those of Liquibook, CppTrader and geseq ([`conformance.txt`](../bench-results/harness/conformance.txt)), which CI checks.

### Published seeds

Beyond seed 23, the benchmark publishes the hash of the agreed report stream for 10,000 more seeds of each scenario. A cell, one seed and one scenario (1M orders, about 2M messages), passes when this book's report stream has the published hash ([D054](DECISIONS.md), [`bench-results/seeds`](../bench-results/seeds/README.md)). On a laptop, with GCC 16.2.0:

- **All 10,000 seeds**, without seed 23: 50,000 of 50,000 cells passed, with the book at c5b2395 and, before [D056](DECISIONS.md) and [D057](DECISIONS.md), at 88f5c94.
- **The state audit** against Liquibook was VALID on all 500 cells of 100 seeds drawn with sample seed 20261205, with 192 state checks each, at both commits. CppTrader and Kautenja, run as controls on 20 of these seeds, passed 100 of 100 cells each.

**CI** checks 20 seeds drawn afresh on every push, and every seed in `regression_seeds.txt`, which lists none, as no seed has failed.

A hash covers the reports only; the book's state was not audited on the other 9,900 seeds.

## Where the time goes

A CPU profile of the engine at 25k/s before the optimizations (host not recorded; [`bench-results/m5-opt/cpu-before.pprof`](../bench-results/m5-opt/cpu-before.pprof)):

![Flame graph before the optimizations](img/flamegraph-before.png)

Reading and writing HTTP takes the largest share, about 19% in system calls alone. Decoding request bodies took 14%, of which 9.2 points were the check of their keys. GC took about 10%, and the matching goroutine, book included, about 10%. Two changes followed, each measured with the full sweep on a VM with 4 vCPUs ([`bench-results/m5-e2e`](../bench-results/m5-e2e) holds the three sweeps). The table gives the p99 in ms before the changes, after the key scan, and after the fsync change too, with the engine's CPU per request:

| Requests/s | p99 before | Keys scanned | And fsync aside | Engine CPU per request |
|---|---|---|---|---|
| 10k/s | 5.65 | 5.32 | 3.82 | 138 → 131 → 131 µs |
| 15k/s | 9.64 | 8.25 | 7.41 | 107 → 101 → 105 µs |
| 20k/s | 19.8 | 12.9 | 11.6 | 88 → 82 → 84 µs |
| 25k/s | 26.7 | 36.4 | 19.8 | 75 → 69 → 71 µs |
| 30k/s | sent 29.4k/s | 37.7 | 42.3 | 61 → 62 µs |
| 40k/s | | sent 32.8k/s | sent 39.2k/s | |

![Latency by percentile at 20k/s for each step](img/latency-percentiles.svg)

**Checking request keys with one scan.** A request body must be one JSON object whose field names match exactly, with no unknown or repeated fields ([API](API.md#post-v1orders)). The check decoded every value with a `json.Decoder`, which builds a syntax error after each key and scalar value and discards it. Now `json.Valid` checks the syntax and one scan finds the keys; a fuzz test holds the new check to the old one's answers. The check takes 0.51 µs instead of 5.79 µs ([`checkkeys.txt`](../bench-results/m5-opt/checkkeys.txt)), fell from 9.2% to 1.1% of the engine's CPU profile and cut its CPU per request by 5% to 8%; the 30k/s runs became valid.

**Running the fsync beside the matching goroutine** ([D031](DECISIONS.md)). Every 10 ms the symbol's goroutine stopped for its fsync, 0.8 ms on average and tens of milliseconds at times, and every command waited; a helper goroutine now runs it. At 10k/s, p90 fell from 0.91 to 0.57 ms and the median run's p99 from 5.32 to 3.82 ms, though the runs' ranges overlap (3.95 to 6.03 ms before, 3.81 to 7.68 ms after); at 30k/s the median p99 rose from 37.7 to 42.3 ms; at 25k/s the runs' p99 went from 20.0, 36.4 and 215 ms to 19.6, 19.8 and 28.7 ms; 40k/s sent 39.2k/s. The engine's CPU per request rose by up to 4%, with no change at 10k/s.

The profile after both changes ([`cpu-after.pprof`](../bench-results/m5-opt/cpu-after.pprof)), where the fsync runs on its own stack (`syncLoop`):

![Flame graph after the optimizations](img/flamegraph-after.png)

## On Windows

On GitHub's Windows runners the cost of an fsync depends on the disk ([`disks.txt`](../bench-results/m6-windows/disks.txt)). On the runner's system disk the median fsync after a write ranged from 3 to 31 ms across runs and write sizes, a write-through write from 4 to 30 ms, and writes to the file being flushed wait meanwhile. On its local disk both take under 1 ms, as on Linux. Writes to another file do not wait for a flush on either disk. No engine run was made on Windows itself.

## Earlier measurements

These machines and versions have other figures. Their full tables are in [this document at v0.3.0](https://github.com/sHyanorn/matching-engine/blob/v0.3.0/docs/BENCHMARKS.md).

| What | Machine and version | Result |
|---|---|---|
| [End to end, many symbols and restart](../bench-results/rented/v0.3.0/README.md) | Rented EPYC 9655, 8 vCPUs; 0.3.0, 2026-12-24 | p99 1.20 ms at 10,000 requests/s, under 5 ms up to 50,000; 1.50M commands/s with 1 symbol and 0.20M with 10,000; restart in 0.17 s |
| [Other engines](../bench-results/harness-laptop/README.md) | Laptop, Intel Core Ultra 7 256V, WSL2; bd4c488, 2026-12-06 | CppTrader and Kautenja faster in every pair: 10.56M and 9.58M messages/s against 7.87M |
| [Other engines](../bench-results/harness-laptop-2/summary.txt) | The same laptop; 559da3c, 2026-12-07 | None called faster: CppTrader 10.59M, Kautenja 9.94M, this book 10.57M in runs and 5.16M one per call |
| [Other engines](../bench-results/harness/summary.txt) | Xeon 2.30 GHz, 4 vCPUs; 2026-11-14 | This book 6.72M in runs, CppTrader 4.41M one per call, Liquibook 0.02M; geseq INVALID in all its runs |
| [Order index and node reuse](../bench-results/core-reuse/benchstat.txt) | The same VM; ea8d5fe and cb54d8d | 24% to 56% less time per command in the core (D038, D039) |
| [Level nodes reused, reports without a copy](../bench-results/level-reuse/README.md) | The laptop; ce354a5 to f138e3a | 5.5% to 14.3% less time per command in four of six core benchmarks, and 11 to 14 ns less per message (D056, D057) |
| [End to end](../bench-results/laptop-e2e/README.md) | The laptop; dea1c10 | p99 0.97 ms at 10,000 requests/s, under 5 ms in all three runs up to 25,000 |
| [End to end](../bench-results/e2e-review/default) | Xeon 2.10 GHz, 4 vCPUs; 98ad32a | p99 1.76 ms at 10,000 requests/s, under 5 ms in all three runs up to 15,000 |
| [Go 1.27.3](../bench-results/go1.27/benchstat.txt) | A slower VM | No slowdown of the core against Go 1.24.7 (D037) |

## Limits

- **One run on each machine.** A rented machine is shared, and its neighbours change; what they took of it stands with every run. The engine and loadgen share its memory, power and disk. The figures are not those of a network.
- **Other machines give other figures**, also in order: this book's median was below CppTrader's in every scenario on the laptop on 2026-12-06 and above it in every scenario on the EPYC 9655. One seed per scenario ran.
- **Engine comparison.** The hash and the 34 conformance cases leave out the quantity of a cancel ack and the order of a message's reports of different types; [`harness_test.go`](../internal/harness/harness_test.go) pins both for this book's adapter.
- **Core memory and pauses.** The order index saves memory at 1M resting orders only: at 850,000 a Go map holds 118.6 bytes per order against the index's 135.7, and at 1,200,000 127.7 against 180.0 ([D038](DECISIONS.md)). The largest single `Apply` while 1M orders come to rest is 8.59 and 4.53 ms with the index against about 1.0 ms with the map, so D038's 2 ms target for that pause is not met.
- **Between two machines.** The only latency between two machines that this repository claims is the round trip of OE1 Pings between two rented Pods, the floor of [`pair-floor`](../bench-results/pair-floor/README.md) (p50 56.3 to 64.2 µs over five runs). It claims no latency of the engine between two machines: two pilot pairs did not pass their gate, and their tables are published as they came out, not as claims ([`pair-pilot-1`](../bench-results/pair-pilot-1/README.md), [`pair-pilot-2`](../bench-results/pair-pilot-2/README.md), [D052](DECISIONS.md)). The laptop gives none either: every OE1 run there failed its send lag bound ([`laptop-matrix`](../bench-results/laptop-matrix/README.md)).
- **Durability.** On Linux [simulated power cuts](REFERENCE.md#after-a-crash) stand for a crash of the machine, without what a disk loses from a cache of its own. On Windows a log or ID reservation just created or renamed may be lost ([D027](DECISIONS.md)).
- **Restart.** The files were in the page cache; a cold start also waits for the disk.
- **Many symbols.** The 4,000,000 resting orders were loaded into the engine once for each count. By Zipf with 1,000 symbols and more the busiest symbols' queues were full at times, and the senders of 0.4.0 sent up to 1.0M commands again.
- **Windows.** The figures are disk tests. A laptop's local SSD should behave like the runner's local disk, but that was not measured.

## Measuring again

What v0.4.0 can change, beside v0.3.0, in one command on a rented Ubuntu 24.04 machine, in about 3.5 hours ([D124](DECISIONS.md)). It runs from a commit whose code is that of D124:

```bash
git checkout ef320fa
bash bench-results/rented/run.sh
```

`PARTS="symbols latency sweep restart core harness"` before it adds the matching core and the other engines. The figures of the core and of other engines come from [the script at 3fdbe9e](https://github.com/sHyanorn/matching-engine/blob/3fdbe9e/bench-results/rented/run.sh), which ran v0.3.0 beside v0.2.1.

The core, end to end, and a start that replays a log:

```bash
go test -run='^$' -bench='^(BenchmarkApply|BenchmarkApplyDeep|BenchmarkRestingOrders)$' -benchmem -count=10 ./book
make e2e OUT=bench-results/e2e
ENGINE_FLAGS=-sync-interval=-1ns make e2e OUT=bench-results/e2e-fsync
go test -run='^$' -bench='^BenchmarkReplay$' -benchmem -count=10 ./internal/engine
```

Two builds of the core are compared with [`bench-results/core-reuse/run.sh`](../bench-results/core-reuse/run.sh) `OUT 1 10 NAME...`, which alternates the test binaries `book.NAME.test`, and with benchstat (`golang.org/x/perf/cmd/benchstat`).

The comparison with other engines and the published seeds need git, clang, cmake, g++, Go, python3, and the Boost headers and {fmt} library (libboost-dev and libfmt-dev on Ubuntu); DIR is a working directory outside the repository:

```bash
export CC=gcc CXX=g++ ENGINES="matching-engine matching-engine-single cpptrader kautenja"
scripts/harness.sh setup DIR
scripts/harness.sh cases DIR OUT
scripts/harness.sh audit DIR OUT
scripts/harness.sh perf DIR OUT 1 10
scripts/harness.sh summary OUT > OUT/summary.txt
ENGINES=matching-engine scripts/harness.sh seeds DIR OUT 100
ENGINES="cpptrader kautenja" scripts/harness.sh seeds DIR OUT @bench-results/seeds/controls.txt
ENGINES=matching-engine scripts/harness.sh seed-audits DIR OUT OUT/seeds/matching-engine-100.json
ENGINES=matching-engine JOBS=4 scripts/harness.sh seeds DIR OUT all
```

The charts:

```bash
python3 scripts/plot.py symbols docs/img/symbols.svg bench-results/rented/v0.4.0/symbols
python3 scripts/plot.py percentiles docs/img/latency-durability.svg 20000 "fsync every 10 ms=bench-results/e2e" "fsync before every reply=bench-results/e2e-fsync"
```

Between two Pods (D050), each Pod runs the start command that `scripts/pair.sh boot` prints and also needs ENGINE_KEY, one key in 64 hex digits, the same on both Pods; `go run ./cmd/engine keygen 1 engine.key` writes one to `engine.key`. `scripts/pair.sh local` runs the same matrix on one machine (D053) and makes its own key.

The engine serves profiles with `-pprof`, for example `go run ./cmd/engine -keys keys/keys -allow-self-trade -pprof 127.0.0.1:6060` with the keys file `make run` makes, then `go tool pprof -http=: 'http://127.0.0.1:6060/debug/pprof/profile?seconds=10'` while loadgen runs.
