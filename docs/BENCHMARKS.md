# Benchmarks

Every figure here was measured before the command log had segments and snapshots (D072, D073), except those of [With segments and snapshots](#with-segments-and-snapshots). All of them were measured before the list of open orders, trade numbers and expiring `client_id`s (D077 to D079); [`bench-results/everyday`](../bench-results/everyday/README.md) compares one order at a time before and after. The matching core has no part in either; its order index has another multiplier since (D038), with which `BenchmarkApply` showed no change.

On the second machine the matching core handles 6.25M to 8.88M commands per second on one symbol, 1.3 to 2.3 times as many as before its own order index and node reuse (24% to 56% less time per command; D038, D039). On a laptop, in WSL2, on the flash1-dev benchmark, through the benchmark's adapters, CppTrader's taking one message per call and Kautenja's messages in runs, the lowest scenario medians on 2026-12-07 were 10.59M messages/s for CppTrader, 9.94M for Kautenja and 10.57M for this book with messages in runs (5.16M with one message per call); CppTrader won at least 8 of 10 rounds against this book with messages in runs in three of the five scenarios and Kautenja in four, and this book won all 10 against Kautenja on normal, so by D055, which needs 8 of 10 in every scenario, none is called faster. On 2026-12-06, before level nodes were reused and reports handed to C without a copy (D056, D057), CppTrader and Kautenja were faster in all 10 rounds of every scenario, with 10.56M and 9.58M against this book's 7.87M. This book's report stream has the benchmark's published hash on all 10,000 published seeds of each scenario at commit c5b2395, with D056 and D057, as it had at commit 88f5c94 before them (D054). With segments and snapshots, on a third machine, the end-to-end p99 from a new order to its first trade push is 4.20 ms at 10k requests per second, against 3.64 ms for the version before them. On the first machine, before them, the same p99 is 1.76 ms at 10k requests per second and under 5 ms up to 15k; at 50k it is 41 ms, so the SPEC target of a p99 under 5 ms at 50,000 orders per second (about 71k requests per second in this flow) is out of reach on this machine. On the same laptop, with the faster book, the same p99 is 0.97 ms at 10k requests per second and under 5 ms up to 25k; at 71,429 it is 105 ms, so the target is not met there either. 1,000,000 resting orders take 123.7 MiB of heap. The other Linux figures come from 4 vCPU cloud VMs with noisy results, and the first machine's end-to-end figures predate the faster book (Limits). Raw results are in [`bench-results/`](../bench-results).

## Machines

| Name | Hardware | Used for |
|---|---|---|
| First machine | Intel Xeon 2.10 GHz, 4 vCPUs, Linux 6.18, ext4; Go 1.24.7 | End to end, startup and replay, and every section that names no other machine |
| Second machine | Intel Xeon 2.30 GHz, 4 vCPUs, Linux 6.18; Go 1.27.4 ([`core-reuse/env.txt`](../bench-results/core-reuse/env.txt), [`harness/env.txt`](../bench-results/harness/env.txt)) | Matching core, memory, comparison with Liquibook, CppTrader and geseq |
| Slower VM of the first one's type | | Optimization sweeps |
| Third machine | Intel Xeon 2.30 GHz, 4 vCPUs, Linux 6.18, ext4; Go 1.27.5 ([`e2e-segments`](../bench-results/e2e-segments/README.md)) | End to end with segments and snapshots |
| Another 4 vCPU VM | | The 50k requests per second rerun |
| GitHub's Windows runners | | Windows disk tests |
| Laptop | Intel Core Ultra 7 256V, 4 performance and 4 low-power cores, Windows 11; WSL2 with 8 vCPUs, Linux 6.18, ext4; Go 1.27.4, GCC 16.2.0 ([`laptop-matrix`](../bench-results/laptop-matrix/README.md), [`harness-laptop/env.txt`](../bench-results/harness-laptop/env.txt)) | End to end on a laptop, the pilot matrix over its loopback, the published seeds, comparison with CppTrader and Kautenja, and the matching core before and after D056 |

## Matching core

`BenchmarkApply` replays 65,536 commands of the SPEC §9 order flow ([`internal/flow`](../internal/flow)): GTC limit orders priced around the mid with a normal spread of 5 or 50 ticks, and about 30% cancels of earlier orders. Each pass starts from an empty book. `BenchmarkApplyDeep` runs the same flow on a book that also holds 10k or 1M resting orders outside the flow's prices. The passes of `BenchmarkApplyDeep` start with the last pass's nodes free, which is why its allocations per command fall further. The table compares the book before (commit ea8d5fe: Go's map as the order index, a new node for every resting order) and now (cb54d8d: its own order index, [D038](DECISIONS.md), and nodes reused, [D039](DECISIONS.md)) on the second machine. The builds ran alternately in 10 rounds, and the figures are medians ([`bench-results/core-reuse`](../bench-results/core-reuse/benchstat.txt)).

| Book | Spread | ns per command, before | ns per command, now | Commands per second, now | Allocations per command, before → now |
|---|---|---|---|---|---|
| empty | 5 ticks | 156 ± 14% | 119 ± 18% | 8.41M | 0.59 → 0.30 |
| empty | 50 ticks | 163 ± 7% | 123 ± 6% | 8.13M | 0.68 → 0.35 |
| 10k resting | 5 ticks | 178 ± 10% | 113 ± 24% | 8.88M | 0.59 → 0.07 |
| 10k resting | 50 ticks | 172 ± 12% | 128 ± 14% | 7.79M | 0.68 → 0.24 |
| 1M resting | 5 ticks | 279 ± 29% | 162 ± 36% | 6.25M | 0.59 → 0.07 |
| 1M resting | 50 ticks | 339 ± 25% | 149 ± 17% | 6.70M | 0.68 → 0.24 |

Every change in time per command is significant (p < 0.001): 24% to 56% less. The SPEC target of 1M operations per second on one symbol holds with 6 to 9 times to spare.

**Memory.** In the matching core alone, 1,000,000 resting orders on 1,000 price levels per side hold 123.7 MiB of heap, 129.7 bytes per order, against 127.7 MiB and 133.9 bytes with Go's map (`BenchmarkRestingOrders`). A book keeps the memory its orders took at its deepest point. The engine process holds more, among it the status of every resting order and of the last finished ones of each symbol: 100,000 up to 256 symbols, and above that 25,600,000 divided by the number of symbols (D022, D067).

**Level nodes reused, on the laptop, 2026-12-07.** In Part D of the slot of [D058](DECISIONS.md), test binaries of ce354a5 (B) and of 42a1ba7 (L, which reuses the nodes of price levels that leave the book, [D056](DECISIONS.md)) ran alternately in 10 rounds. Medians of the 10 runs ([`benchstat.txt`](../bench-results/level-reuse/slot/D/benchstat.txt)):

| Book | Spread | ns per command, B | ns per command, L | Change in time | Allocations per command, B → L |
|---|---|---|---|---|---|
| empty | 5 ticks | 76.76 | 75.56 | -1.57% (p = 0.050) | 0.30 → 0.23 |
| empty | 50 ticks | 85.49 | 78.07 | -8.68% (p < 0.001) | 0.35 → 0.12 |
| 10k resting | 5 ticks | 61.94 | 58.53 | -5.50% (p = 0.001) | 0.072 → 0.00076 |
| 10k resting | 50 ticks | 73.53 | 65.09 | -11.47% (p < 0.001) | 0.24 → 0.00044 |
| 1M resting | 5 ticks | 100.45 | 96.07 | none found (p = 0.271) | 0.073 → 0.0012 |
| 1M resting | 50 ticks | 105.55 | 90.49 | -14.27% (p = 0.002) | 0.24 → 0.00061 |

Time per command fell in four of the six at p ≤ 0.002 and rose in none; allocations per command fell in all six (p < 0.001). `BenchmarkRestingOrders` showed no change (244.7 and 242.6 ms, p = 0.529), and 1M resting orders still hold 123.7 MiB of heap. In `BenchmarkApplyLatency`, which D058 publishes without letting it decide anything, the p99.9 rose from 0.85 to 2.63 µs with 5 ticks and fell from 1.20 to 0.77 µs with 50 ticks, both at p < 0.001 ([`benchstat-latency.txt`](../bench-results/level-reuse/slot/D/benchstat-latency.txt)). These figures come from the laptop and do not compare with the table above.

## Against other engines

The [flash1-dev matching engine benchmark](https://github.com/flash1-dev/matching-engine-benchmark) drives one engine through a C interface with five scenarios, each of 1M orders and about 2M messages from seed 23, and checks every run's reports against a published hash, so a run whose reports differ does not pass. [`cmd/harness-adapter`](../cmd/harness-adapter) puts the book behind that interface ([D040](DECISIONS.md)); [`scripts/harness.sh`](../scripts/harness.sh) builds it, the benchmark at commit 424e4e5 and the open engines at the commits the benchmark pins: Liquibook, CppTrader and geseq/orderbook here, and Kautenja for [the laptop](#on-the-laptop) ([`versions.txt`](../bench-results/harness/versions.txt)). On the second machine, 10 rounds each ran every engine once on each scenario, one after another, starting one engine later each round.

Liquibook and CppTrader are built with g++ 13.3 at `-O3 -march=native`, geseq with Go 1.24.7 and the harness with clang 18.1. This book, Liquibook and geseq take messages in runs through `engine_on_batch`; CppTrader's adapter takes one message per call. This book's adapter also hands its reports over in runs. The benchmark's geseq adapter does so only with `ME_BULK_EMIT`, which was not set, so geseq pushed each report alone. Without runs, crossing between C and Go dominates: on normal, this book's adapter ran at 2.22M messages/s with one call and one push per message, 2.45M with messages in runs and one push per message, and 6.72M with both in runs ([`adapter/summary.txt`](../bench-results/harness/adapter/summary.txt)).

Median of 10 runs, M messages per second ([`summary.txt`](../bench-results/harness/summary.txt)):

| Scenario | This book | CppTrader | Liquibook | geseq |
|---|---|---|---|---|
| static | 7.27 | 4.83 | 0.02 | 1.32 |
| normal | 6.94 | 4.97 | 2.87 | 1.24 |
| swing-25 | 6.72 | 4.95 | 3.29 | 1.21 |
| swing-40 | 7.12 | 4.41 | 3.17 | 1.14 |
| flash-crash | 7.10 | 5.37 | 3.12 | 1.19 |
| Lowest, the benchmark's result | 6.72 | 4.41 | 0.02 | 1.14 |
| Largest over smallest run of a scenario | 1.20 to 1.46 | 1.79 to 2.09 | 1.24 to 2.07 | 1.33 to 1.60 |
| Runs with the published hash | 50 of 50 | 50 of 50 | 50 of 50 | 50 of 50 |
| Runs the harness calls VALID | 50 of 50 | 50 of 50 | 50 of 50 | 0 of 50 |

- **Run by run.** In the same round and scenario, this book was faster than CppTrader in 46 of 50 runs; the median ratio per scenario was 1.28 to 1.60, and single ratios ran from 0.92 to 2.08.
- **geseq.** Every run had the published hash, and its state audits match Liquibook's. The harness calls a run INVALID when its probes take more than 25% of the timed window ([`src/harness.cpp`](https://github.com/flash1-dev/matching-engine-benchmark/blob/424e4e5649652febb5b0c4c80859d74c4654131e/src/harness.cpp#L777)); in geseq's 50 runs they took 46.6% to 56.5%, so none is VALID.
- **Liquibook** took 105 to 129 s for each static run, 0.02M messages per second; its medians on the other scenarios were 2.87M to 3.29M.
- **Correctness.** On the benchmark's 34 conformance cases the three reference engines produce the same report stream and this book's equals it ([`conformance.txt`](../bench-results/harness/conformance.txt)); CI runs the 34 cases against `internal/harness`. This book and CppTrader are VALID in the state audit on all five scenarios.

### Published seeds

Beyond seed 23, the benchmark publishes the hash of the agreed report stream for 10,000 more seeds of each scenario. A cell, one seed and one scenario (1M orders, about 2M messages), passes when this book's report stream has the published hash ([D054](DECISIONS.md), [`bench-results/seeds`](../bench-results/seeds/README.md)). On the laptop, with GCC 16.2.0, the book at commit 88f5c94, before [D056](DECISIONS.md) and [D057](DECISIONS.md):

- **100 seeds** drawn with sample seed 20261205: 500 of 500 cells passed, and the state audit against Liquibook was VALID on all 500, with 192 state checks each. CppTrader and Kautenja, run as controls on 20 of these seeds, passed 100 of 100 cells each.
- **All 10,000 seeds**, without seed 23, in 20 chunks of 500: 50,000 of 50,000 cells passed. The run's files are in `bench-results/seeds` at commit fab1836.

With D056 and D057, the adapter built at 8e675a9, whose book and adapter are those of main's head ([`level-reuse/seeds`](../bench-results/level-reuse/seeds/versions.txt)):

- **The same 100 seeds**: 500 of 500 cells passed, and the harness called all 500 runs VALID.

At commit c5b2395, which holds D056 and D057:

- **All 10,000 seeds**, in the same 20 chunks: 50,000 of 50,000 cells passed, and the state audit against Liquibook was VALID on all 500 cells of the 100 seeds, with 192 state checks each.

**CI** checks 20 seeds drawn afresh on every push, and every seed in `regression_seeds.txt`, which lists none, as no seed has failed.

A hash covers the reports only; the book's state was not audited on the other 9,900 seeds.

### On the laptop

This book ran against CppTrader and Kautenja on the laptop of the Machines table, in WSL2, under the rules of [D055](DECISIONS.md) in two timed slots: on 2026-12-06 with the book at bd4c488, and on 2026-12-07 as Part A of the slot of [D058](DECISIONS.md), with the book at 559da3c, whose book and adapter differ from bd4c488's by level nodes reused ([D056](DECISIONS.md)) and reports handed to C without a copy ([D057](DECISIONS.md)). The slot of 2026-12-06 ran to its end, so the later one is not the repeat D055 allows after an interrupted slot; both are published, and the results of 2026-12-06 stand as they were. The book of 2026-12-07 is the current one.

#### 2026-12-06

The protocol of [D055](DECISIONS.md), fixed before the first timed run, on the laptop of the Machines table, in WSL2, on 2026-12-06 ([`bench-results/harness-laptop`](../bench-results/harness-laptop/README.md)). Four engines ran: this book at bd4c488 with Go 1.27.4, once with messages in runs and once with one message per call ([`no-batch.diff`](../bench-results/harness/adapter/no-batch.diff)); CppTrader and Kautenja at the commits the benchmark pins, built by its scripts with GCC 16.2.0 at `-O3 -march=native`. They ran through the benchmark's adapters: CppTrader's takes one message per call ([`cpptrader_adapter.cpp`](https://github.com/flash1-dev/matching-engine-benchmark/blob/424e4e5649652febb5b0c4c80859d74c4654131e/additional_references/cpptrader_adapter/cpptrader_adapter.cpp#L166)), Kautenja's takes messages in runs through `engine_on_batch` ([`kautenja_adapter.cpp`](https://github.com/flash1-dev/matching-engine-benchmark/blob/424e4e5649652febb5b0c4c80859d74c4654131e/additional_references/kautenja_adapter/kautenja_adapter.cpp#L359)), and both push each report alone. In each of 10 rounds every engine ran each scenario once at seed 23, the engine that ran first moving by one each round, with the harness's matcher on vCPU 2 and its drainer on vCPU 3. The check of D053 passed at its third attempt (Windows 9.33% busy over 60 s; the first two read 11.75% and 23.44%); the 20 state audits ran, then the 200 runs from 14:00:41 to 14:10:56 UTC.

Median of 10 runs, M messages per second ([`summary.txt`](../bench-results/harness-laptop/summary.txt)):

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 9.42 | 5.02 | 11.29 | 13.82 |
| normal | 8.11 | 4.55 | 10.56 | 9.58 |
| swing-25 | 7.87 | 4.48 | 10.68 | 11.47 |
| swing-40 | 8.25 | 4.54 | 11.13 | 11.10 |
| flash-crash | 8.47 | 4.58 | 11.67 | 11.73 |
| Lowest median, the benchmark's result | 7.87 (swing-25) | 4.48 (swing-25) | 10.56 (normal) | 9.58 (normal) |
| Slowest to fastest run, all scenarios | 5.66 to 9.96 | 4.02 to 5.13 | 9.63 to 11.94 | 9.35 to 14.09 |
| Scenarios VALID | 5 of 5 | 5 of 5 | 5 of 5 | 5 of 5 |

- **Pairs.** In a pair of one round and one scenario, the run with the strictly higher throughput wins. CppTrader and Kautenja each won 10 of 10 pairs against this book in every scenario, so by D055 both were faster than this book at bd4c488 on this laptop. In every scenario their slowest run is faster than the fastest of this book with messages in runs.
- **The batch rule.** This book's lowest median with messages in runs, 7.87, beats that with one message per call, 4.48, by more than the benchmark's 0.1M messages/s, so 7.87 is its result.
- **Correctness.** All 200 runs and 20 audits had the published hash, were VALID and exited 0; each audit matched Liquibook in 192 state checks.
- **The host.** A run's mean over the 4 performance cores was 14.5% to 38.1% busy at 136.8% to 185.4% of their nominal frequency, and over the 4 low-power cores 0.3% to 16.8% busy. D055 has nothing else run on the machine during the slot; light work ran on the Windows side during it: reading files and git commands, and a pytest run that ended before the per-second host record began at 13:55:55 UTC. The record covers the audits and the runs; no run is excluded.

#### 2026-12-07, with D056 and D057

The protocol of [D058](DECISIONS.md), fixed before its first timed run; its Part A is D055 as written ([`bench-results/harness-laptop-2`](../bench-results/harness-laptop-2)). The same four engines ran, built the same way, this book from main's head 559da3c, with the same rounds, order and pinning as on 2026-12-06. The check of D053 passed at its first attempt (WSL's 1-minute load 0.40, mains power, Windows 5.27% busy over 60 s); after a rehearsal of one round, which is not published, the 20 state audits ran, then the 200 runs from 05:27:14 to 05:37:21 UTC.

Median of 10 runs, M messages per second ([`summary.txt`](../bench-results/harness-laptop-2/summary.txt)):

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 10.57 | 5.22 | 11.21 | 13.97 |
| normal | 10.72 | 5.16 | 10.59 | 9.94 |
| swing-25 | 10.62 | 5.18 | 10.75 | 11.55 |
| swing-40 | 10.92 | 5.21 | 11.18 | 11.43 |
| flash-crash | 11.27 | 5.33 | 11.86 | 11.82 |
| Lowest median, the benchmark's result | 10.57 (static) | 5.16 (normal) | 10.59 (normal) | 9.94 (normal) |
| Scenarios VALID | 5 of 5 | 5 of 5 | 5 of 5 | 5 of 5 |

Slowest to fastest run of each scenario:

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 10.27 to 11.09 | 5.01 to 5.40 | 10.91 to 11.47 | 13.40 to 14.33 |
| normal | 10.46 to 10.96 | 5.08 to 5.36 | 10.12 to 10.79 | 9.29 to 10.44 |
| swing-25 | 9.70 to 10.83 | 5.07 to 5.32 | 10.48 to 10.86 | 11.01 to 11.90 |
| swing-40 | 10.68 to 11.33 | 5.00 to 5.27 | 10.53 to 11.58 | 10.51 to 11.86 |
| flash-crash | 10.47 to 11.65 | 5.12 to 5.39 | 11.18 to 12.05 | 10.43 to 12.44 |

- **Pairs.** Against this book with messages in runs, CppTrader won 10, 4, 7, 8 and 10 of the 10 pairs on static, normal, swing-25, swing-40 and flash-crash, and Kautenja 10, 0, 10, 8 and 9; this book won the others. Neither engine won at least 8 in every scenario, nor this book against either, so by D055 none is called faster on this laptop. The runs of this book and of CppTrader overlap in every scenario. Those of this book and of Kautenja overlap on swing-40 and flash-crash; on static and swing-25 every run of Kautenja was faster than every run of this book, and on normal every run of this book was faster than every run of Kautenja.
- **The batch rule.** This book's lowest median with messages in runs, 10.57, beats that with one message per call, 5.16, by more than the benchmark's 0.1M messages/s, so 10.57 is its result.
- **Correctness.** All 200 runs and 20 audits had the published hash, were VALID and exited 0; each audit matched Liquibook in 192 state checks.
- **The host.** Over the 200 runs, a run's mean over the 4 performance cores was 13.7% to 32.5% busy at 132.1% to 186.5% of their nominal frequency, and over the 4 low-power cores 0.0% to 11.7% busy ([`host-runs.txt`](../bench-results/harness-laptop-2/host-runs.txt)). The per-second record ran from 05:20:37 to 05:56:56 UTC, through all four parts of D058; no run is excluded. No record says what else ran on the Windows side during the slot; the per-second record gives each processor's load.

#### What D056 and D057 save, 2026-12-07

In the slot of [D058](DECISIONS.md), right after Part A, Part B ran four builds of this book with messages in runs, B (ce354a5, the book and adapter of 2026-12-06), L (42a1ba7, B with level nodes reused), D (B with [`direct-reports.diff`](../bench-results/level-reuse/direct-reports.diff), reports handed to C without a copy) and LD (f138e3a, both, the code of Part A's book), in 10 rounds of the five scenarios at seed 23, the build that ran first moving by one each round. All 200 runs were VALID with the published hash. With t = 10^9 / throughput, the time per message in ns, the saving of L in one round and scenario is ((tB - tL) + (tD - tLD)) / 2, that of D ((tB - tD) + (tL - tLD)) / 2, and their interaction (tB - tL) - (tD - tLD). Medians over the 10 rounds, smallest to largest in brackets, and the rounds in which a saving was above 0 ([`summary.txt`](../bench-results/level-reuse/slot/summary.txt)):

| Scenario | Median M msgs/s, B | Median M msgs/s, LD | Saving of L, ns | L above 0 | Saving of D, ns | D above 0 | Interaction, ns |
|---|---|---|---|---|---|---|---|
| static | 9.46 | 10.60 | 0.10 (-2.35 to 3.12) | 5 of 10 | 10.90 (8.82 to 14.56) | 10 of 10 | -0.04 (-7.78 to 11.14) |
| normal | 7.99 | 10.70 | 20.66 (14.93 to 28.04) | 10 of 10 | 12.88 (1.05 to 19.04) | 10 of 10 | 2.40 (-23.44 to 15.09) |
| swing-25 | 7.61 | 10.70 | 23.04 (15.40 to 45.94) | 10 of 10 | 12.79 (2.63 to 26.27) | 10 of 10 | 2.86 (-18.22 to 23.55) |
| swing-40 | 8.13 | 10.80 | 21.73 (13.12 to 34.67) | 10 of 10 | 12.14 (8.59 to 23.63) | 10 of 10 | 3.81 (-3.37 to 29.88) |
| flash-crash | 8.41 | 11.29 | 17.85 (15.21 to 23.36) | 10 of 10 | 13.74 (5.52 to 19.55) | 10 of 10 | 0.14 (-8.39 to 18.26) |

- **D.** Its saving was above 0 in all 10 rounds of every scenario, so by D058 D saves time on this laptop.
- **L.** Its saving was above 0 in all 10 rounds of four scenarios and in 5 of 10 on static, where it allocates 19.9% fewer objects per run than B, against 99.3% to 99.9% fewer in the other four ([`allocs.txt`](../bench-results/level-reuse/allocs.txt)); so Part B does not settle L.
- **Both stay.** D058 keeps D057 on Part B, and D056 on the book benchmarks of Part D, in which L took less time in four of six at p ≤ 0.002 and made fewer allocations in all six, and no sub-benchmark of the three took more time ([Matching core](#matching-core)).

**Objects and collections.** Part C replays seed 23 in one process (`TestProfReplay`, without the C boundary, its thread pinned to vCPU 2): two runs of 6 passes per build and scenario, on normal and swing-25. Passes 2, 4 and 6 are wire passes, which in B and L also copy each report into the benchmark's layout, as the adapter did before D057. Median ns per message of each kind of pass, and objects allocated and collector cycles per pass ([`summary.txt`](../bench-results/level-reuse/slot/summary.txt)); Part C makes no claim:

| Build | Normal, plain | Normal, wire | Swing-25, plain | Swing-25, wire | Objects per pass, normal; swing-25 | Collector cycles per pass, normal; swing-25 |
|---|---|---|---|---|---|---|
| B | 86.56 | 95.29 | 88.59 | 96.67 | 863,145 to 863,152; 963,806 to 963,815 | 22; 23 |
| L | 68.74 | 78.36 | 68.59 | 77.99 | 5,850 to 5,853; 3,974 to 3,977 | 0; 0 |
| D | 88.71 | 89.09 | 89.13 | 88.04 | 863,145 to 863,157; 963,809 to 963,817 | 22; 23 to 24 |
| LD | 69.68 | 70.78 | 69.74 | 70.19 | 5,850 to 5,852; 3,974 to 3,976 | 0; 0 |

## End to end

[`cmd/loadgen`](../cmd/loadgen) offers the same flow at a fixed rate, 70% of requests new orders and 30% cancels ([D030](DECISIONS.md)). Request i is due at t0 + i/rate whatever the replies and goes out over one of 64 keep-alive connections, and latency counts from the due time, so a stall is charged to every request it delayed. The latency reported runs from the due time of a new order to the first trade push for it on the WebSocket. Each run starts a fresh engine on an empty data directory (fsync every 10 ms, one symbol), discards a 10 s warmup and measures 30 s; each rate runs three times, and the run with the median p99 stands for it. A run is valid only if 99% of the target rate went out, no request failed, and every trade was pushed once and in order, which the pushes, the trades in the replies and the engine's trade counter confirm by number and by a hash of each trade ([D036](DECISIONS.md)). A 1 ms sleep loop in loadgen records its own pauses (hiccups, after jHiccup). More connections than the load needs only add work on both sides: on the slower VM at 15k/s, 512 connections gave a p99 of 11.2 ms against 7.26 ms with 64.

Latency from order to trade push, in ms, at commit 98ad32a, before segments and snapshots ([`bench-results/e2e-review/default`](../bench-results/e2e-review/default)):

| Requests/s | Valid runs | p50 | p90 | p99 | p99.9 | max | p99 of each run | Engine CPU per request | Worst hiccup |
|---|---|---|---|---|---|---|---|---|---|
| 10k/s | 3 of 3 | 0.20 | 0.82 | 1.76 | 5.96 | 9.33 | 1.73, 1.76, 1.89 | 95 µs | 6 ms |
| 15k/s | 3 of 3 | 0.18 | 0.33 | 3.37 | 7.35 | 12.5 | 3.16, 3.37, 3.44 | 82 µs | 8 ms |
| 20k/s | 3 of 3 | 0.19 | 0.37 | 5.14 | 8.96 | 13.5 | 5.03, 5.14, 5.57 | 70 µs | 7 ms |
| 25k/s | 3 of 3 | 0.20 | 0.51 | 7.41 | 11.9 | 19.0 | 7.10, 7.41, 10.3 | 62 µs | 53 ms |
| 30k/s | 3 of 3 | 0.22 | 1.64 | 10.7 | 22.6 | 31.9 | 10.6, 10.7, 10.9 | 54 µs | 12 ms |
| 40k/s | 3 of 3 | 0.32 | 7.24 | 22.7 | 28.7 | 36.5 | 21.5, 22.7, 24.3 | 45 µs | 15 ms |
| 50k/s | 3 of 3 | 0.98 | 21.2 | 41.1 | 48.5 | 53.7 | 40.0, 41.1, 43.4 | 39 µs | 22 ms |
| 60k/s | 0 of 1 | | | | | | sent 59.1k/s | | |

![p50, p99 and p99.9 by load](img/latency-by-load.svg)

- **Capacity.** At 60k requests/s loadgen sent 1.5% too few requests and fell so far behind on the trade stream that the engine disconnected it as a slow consumer. The engine alone takes about 2 cores at 50k/s; loadgen's CPU was not recorded at these rates.
- **Engine CPU per request** falls as the rate rises, which fits fixed costs, from idle wakeups to GC, being shared by more requests.
- **The tail** above p99 depends on single pauses. The hiccup meter runs no engine code, yet it saw pauses of up to 53 ms, in the 25k/s run with a 10.3 ms p99. The spread between runs at one rate shows how far to trust a single run.

### With segments and snapshots

The same method at commit 648e01c on the third machine, alternating with 84d1662, the last commit without segments and snapshots. The window at 10k/s is 300 s, so that each run holds two seals at the default segment size and the snapshot after each ([`bench-results/e2e-segments`](../bench-results/e2e-segments/README.md)):

| Commit, at 10k/s | Valid runs | p50 | p90 | p99 | p99.9 | max | p99 of each run | Engine CPU per request |
|---|---|---|---|---|---|---|---|---|
| 84d1662, before | 3 of 3 | 0.28 | 0.49 | 3.64 | 9.37 | 71.5 | 2.50, 3.64, 3.77 | 132 µs |
| 648e01c | 3 of 3 | 0.28 | 0.51 | 4.20 | 14.9 | 105 | 3.82, 4.20, 4.35 | 133 µs |

- **While a snapshot is written** requests wait longer for a processor: in a trace of one, up to 4.5 ms against 0.4 ms before it. The symbol's goroutine waited for no lock and no fsync.
- **The largest latency** of a run was 25.2 to 71.5 ms before and 31.1 to 105 ms with snapshots, so single stalls of this VM are as large without a snapshot.
- **50k/s** is past what this VM carries on either version. The runs of 648e01c sent 42.7k to 47.5k/s, 0 of 3 valid; those of 84d1662 sent 48.0k and 49.9k/s, 1 of 2 valid, with a p99 of 398 ms.
- **Against the first machine.** Machine, Go version, engine and window differ. The engine takes 132 µs of CPU per request here at 84d1662, against 95 µs there.

### 50k requests per second

The p99 at 50k/s depends on the machine: 40.0, 41.1 and 43.4 ms in the table (median 41.1 ms) and 123.5, 141.1 and 148.3 ms (median 141.1 ms) in three runs of the same sweep on another 4 vCPU VM, which reproduced the table at 10k/s (1.75 ms against 1.76 ms). The setup is close to capacity: with a target of 60k/s the machine here sent 59.1k/s. At 50k/s the median service time was 0.43 to 0.49 ms, and the lag between a request's due time and its send (a p99 of 38 to 42 ms) made up nearly all of the p99: the 64 connections carry one request each, so a stall of more than 1.28 ms leaves requests due while every connection is busy, and with so little capacity to spare the backlog drains slowly.

### An fsync before every reply

With `-sync-interval=-1ns` the engine fsyncs each batch before it replies, so a machine crash loses no acknowledged command either ([`bench-results/e2e-review/fsync-each-batch`](../bench-results/e2e-review/fsync-each-batch)):

| Requests/s | Valid runs | p50 | p90 | p99 | p99.9 | max | p99 of each run | Engine CPU per request |
|---|---|---|---|---|---|---|---|---|
| 10k/s | 3 of 3 | 0.48 | 0.72 | 2.81 | 15.6 | 37.3 | 2.57, 2.81, 3.33 | 115 µs |
| 15k/s | 3 of 3 | 0.53 | 0.85 | 4.85 | 9.54 | 15.2 | 3.95, 4.85, 5.70 | 86 µs |
| 20k/s | 3 of 3 | 0.58 | 1.07 | 7.99 | 12.4 | 17.6 | 7.39, 7.99, 8.66 | 70 µs |
| 25k/s | 3 of 3 | 0.72 | 3.50 | 14.5 | 20.6 | 24.8 | 12.7, 14.5, 14.6 | 62 µs |
| 30k/s | 3 of 3 | 0.83 | 6.17 | 21.2 | 31.7 | 41.8 | 20.9, 21.2, 28.7 | 54 µs |
| 40k/s | 3 of 3 | 63.7 | 212 | 254 | 267 | 270 | 67.4, 254, 296 | 44 µs |
| 50k/s | 0 of 1 | | | | | | sent 38.2k/s | |

![Latency by percentile at 20k/s, fsync every 10 ms against before every reply](img/latency-durability.svg)

- An fsync on this VM's disk takes 0.16 ms on average at 10k/s and up to 0.26 ms at 40k/s as the batches grow. Every command of a batch waits for it, so the p50 rises by 0.3 to 0.6 ms and the p99 by 1 to 10 ms up to 30k/s.
- At 30k/s the symbol's goroutine spends about three quarters of its time in fsync, with about 8 requests per batch, and at 40k/s it falls behind: the runs stay valid, as no request failed, but the p99 reaches 254 ms (67 to 296 ms across runs).
- With one symbol, as here, the interval fsync bounds what a machine crash loses to one interval of commands plus those taken during an fsync still running ([D031](DECISIONS.md)), and costs little. With many symbols a crash [loses more](REFERENCE.md#after-a-crash). An fsync per batch loses nothing acknowledged but costs latency at every rate and capacity from 40k/s, and more on a disk with slower fsyncs, such as the Windows runners' system disk below.

### On a laptop

The same sweep on a laptop, in WSL2 with 8 vCPUs shared by the engine and loadgen, at commit dea1c10, after D038 and D039 and before segments and snapshots, with rates up to 71,429/s ([D053](DECISIONS.md), [`bench-results/laptop-e2e`](../bench-results/laptop-e2e/README.md)):

| Requests/s | Valid runs | p50 | p90 | p99 | p99.9 | max | p99 of each run | Engine CPU per request | Worst hiccup |
|---|---|---|---|---|---|---|---|---|---|
| 10k/s | 3 of 3 | 0.23 | 0.39 | 0.97 | 2.44 | 5.03 | 0.93, 0.97, 1.50 | 120 µs | 11 ms |
| 15k/s | 3 of 3 | 0.26 | 0.45 | 1.19 | 4.23 | 6.69 | 1.14, 1.19, 1.29 | 115 µs | 7 ms |
| 20k/s | 3 of 3 | 0.29 | 0.53 | 1.90 | 6.74 | 10.1 | 1.86, 1.90, 2.15 | 110 µs | 7 ms |
| 25k/s | 3 of 3 | 0.34 | 0.66 | 3.33 | 7.32 | 12.6 | 2.93, 3.33, 3.50 | 102 µs | 9 ms |
| 30k/s | 3 of 3 | 0.37 | 0.75 | 4.55 | 9.09 | 14.3 | 4.24, 4.55, 5.75 | 92 µs | 10 ms |
| 40k/s | 3 of 3 | 0.43 | 1.18 | 9.00 | 13.5 | 18.7 | 8.72, 9.00, 9.35 | 76 µs | 11 ms |
| 50k/s | 3 of 3 | 0.52 | 3.68 | 16.3 | 22.6 | 28.6 | 14.3, 16.3, 18.2 | 66 µs | 15 ms |
| 60k/s | 3 of 3 | 0.81 | 13.6 | 33.8 | 68.2 | 76.9 | 33.6, 33.8, 216 | 58 µs | 16 ms |
| 71,429/s | 3 of 3 | 14.2 | 59.0 | 105 | 115 | 118 | 98.6, 105, 138 | 53 µs | 21 ms |

- **The SPEC target.** At 71,429/s, the SPEC's 50,000 orders per second, all three runs are valid and their p99 is 98.6 to 138 ms. As at 50k/s on the first machine, the lag from due time to send makes up nearly all of it: a p99 of 104 ms in the median run, whose median service time was 0.66 ms. The p99 stays under 5 ms in all three runs up to 25k/s.
- **The host.** Over each run, Windows recorded the 4 performance cores about 67% busy at 10k/s and 93% at 71,429/s, and their frequency falling from about 148% to 118% of nominal; the vCPUs run on whichever cores the host gives them.
- **OE1.** This laptop gives no OE1 latency. The pilot matrix of D050, run here with both sides on one machine, ended after two rounds: every OE1 run failed its send lag bound of 10 µs ([`laptop-matrix`](../bench-results/laptop-matrix/README.md)).

## Where the time goes

A CPU profile of the engine at 25k/s before the optimizations (host not recorded; [`bench-results/m5-opt/cpu-before.pprof`](../bench-results/m5-opt/cpu-before.pprof)):

![Flame graph before the optimizations](img/flamegraph-before.png)

Reading and writing HTTP takes the largest share, about 19% in system calls alone. Decoding request bodies took 14%, of which 9.2 points were the check of their keys. GC took about 10%, and the matching goroutine, book included, about 10%. Two changes followed, each measured with the full sweep on the slower VM ([`bench-results/m5-e2e`](../bench-results/m5-e2e) holds the three sweeps). The table gives the p99 in ms before the changes, after the key scan, and after the fsync change too, with the engine's CPU per request:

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

## Startup and replay

The engine starts by restoring each symbol's newest snapshot and replaying the segments of its command log that the snapshot does not cover: the segment being written, and any sealed after the snapshot was taken ([D073](DECISIONS.md)). The slot of D075 for such a start has not run. With the default settings, on a shared cloud VM, starts from snapshots with 5.8 million `client_id`s took about 9 s, and the replay of a full segment 2.5 to 3.5 s for each symbol ([`restart-default`](../bench-results/restart-default/results.txt), [D087](DECISIONS.md)). `BenchmarkReplay` starts an engine on a log of 1M commands of the flow, with no snapshot, and closes it ([`bench-results/replay`](../bench-results/replay/replay.txt), median of 10 runs). It replays 1.87M commands/s, 534 ns each, about 3.7 times the cost of `Book.Apply` alone on the same flow, both measured before D038 and D039: each record is also read, checksummed and decoded, and the order history is rebuilt. Those runs read version 1 logs, 45 bytes per command without a `client_id`; a version 2 log, which records the account (D061), takes 49. Extrapolated linearly, at 10k requests/s an hour of load is about 36M commands, a 1.8 GB log and 19 s of replay with no snapshot; a day is 864M commands, 42 GB and about 8 minutes.

## On Windows

On GitHub's Windows runners the cost of an fsync depends on the disk ([`disks.txt`](../bench-results/m6-windows/disks.txt)). On the runner's system disk the median fsync after a write ranged from 3 to 31 ms across runs and write sizes, a write-through write from 4 to 30 ms, and writes to the file being flushed wait meanwhile. On its local disk both take under 1 ms, as on Linux. Writes to another file do not wait for a flush on either disk. No engine run was made on Windows itself.

## Limits

- **Machines.** Figures differ between machines. Before D038 and D039 the book took 144 to 198 ns per command on the first machine, with a ± of at most 5% ([`core-current`](../bench-results/core-current/benchstat.txt), commit b9d0d3f), and 224 to 333 ns on another VM of that type ([`m5-core`](../bench-results/m5-core/baseline.txt)); the ± in the core table reaches 36%, and the 10 runs of the old or the new book on one benchmark there differ by up to 1.96 times in time per command. The book's speedup over its earlier version is measured on that VM only. The benchmark's own table was measured on Graviton4 and does not compare with the figures here.
- **Engine comparison, second machine.** This book's adapter and CppTrader's differ in delivery: this book receives messages and hands reports over in runs, CppTrader takes one message per call. With one call and one push per message, this book's adapter ran 2.22M messages/s on normal, in separate runs; CppTrader's median there is 4.97M. It is not recorded which commit the perf adapter was built from ([`harness/env.txt`](../bench-results/harness/env.txt)). One engine's runs of one scenario differ by up to 1.46 times for this book and up to 2.09 times for the others, so the table ranks the engines on this VM and says nothing about absolute throughput. The hash and the 34 conformance cases leave out the quantity of a cancel ack and the order of a message's reports of different types; [`harness_test.go`](../internal/harness/harness_test.go) pins both for this book's adapter.
- **Engine comparison, laptop.** One laptop in two slots, 2026-12-06 and 2026-12-07, and one seed per scenario, with light work on the Windows side during the first that D055 rules out; no record says what else ran there during the second. Windows decides whether a performance or a low-power core runs vCPUs 2 and 3 and can move them during a run (D053), so a run's throughput depends on where the host placed it; the host record gives each logical processor's load, not which vCPU ran on it. The figures rank the engines on this laptop only; they are not converted to Graviton4 or set against the benchmark's own table. On the second machine this book's median was above CppTrader's in every scenario ([`harness/summary.txt`](../bench-results/harness/summary.txt)), and on the laptop it was below in every scenario on 2026-12-06 and in four of five on 2026-12-07. The second machine's runs and those of 2026-12-06 differ, among other things, in the machine (a KVM cloud VM against WSL2 under Windows 11), the compilers (clang 18.1.3 and g++ 13.3.0 there, GCC 16.2.0 here), Boost (1.83 there, 1.92.0 here), the other engines in the rounds, and this book's commit: the second machine's runs were made on 2026-11-14, and bd4c488 is of 2026-12-06 ([`harness/env.txt`](../bench-results/harness/env.txt), [`harness-laptop/versions.txt`](../bench-results/harness-laptop/versions.txt)). The files do not show what reverses the order.
- **Core memory and pauses.** The order index saves memory at 1M resting orders only: at 850,000 the Go map holds 118.6 bytes per order against the index's 135.7, and at 1,200,000 127.7 against 180.0 ([D038](DECISIONS.md)). The largest single `Apply` while 1M orders come to rest is 8.59 and 4.53 ms with the index against about 1.0 ms with the map, so D038's 2 ms target for that pause is not met.
- **End to end.** On the first machine, loadgen and the engine share the 4 vCPUs. The same commit moved from 1.68 to 2.96 ms p99 at 10k/s between container restarts ([`ws-backlog`](../bench-results/ws-backlog/README.md)), and the slower VM measured 3.82 ms at 10k/s and 7.41 ms at 15k/s. The first machine's figures predate D038 and D039 and were not measured again there; `Book.Apply` is 1.4% to 2% of the engine's CPU in the profiles. The 141.1 ms at 50k/s on another VM comes from reports that are not in this repository. The optimization sweeps ran on the slower VM, which used 131 µs of CPU per request at 10k/s against 95 µs on the first machine and recorded a stall of up to about 128 ms in one 10k/s run ([`after-fsync`](../bench-results/m5-e2e/after-fsync), commit ec2f59e, before D035 and D036); their comparisons hold within it and their absolute figures do not carry over.
- **Between two machines.** The only latency between two machines that this repository claims is the round trip of OE1 Pings between two rented Pods, the floor of [`pair-floor`](../bench-results/pair-floor/README.md) (p50 56.3 to 64.2 µs over five runs). It claims no latency of the engine between two machines: two pilot pairs did not pass their gate, and their tables are published as they came out, not as claims ([`pair-pilot-1`](../bench-results/pair-pilot-1/README.md), [`pair-pilot-2`](../bench-results/pair-pilot-2/README.md), [D052](DECISIONS.md)).
- **Laptop.** One laptop in one slot. Which core, performance or low-power, runs each vCPU is up to the host, Windows shares the cores, and their frequency fell as the load rose. The laptop and the first machine differ in hardware, in what the engine runs on (WSL2 under Windows 11, a cloud VM), in Go (1.27.4 against 1.24.7) and in the engine's code, the book of D038 and D039 among it, and the files do not show which difference accounts for which figure.
- **Go version.** The first machine's figures were measured with Go 1.24.7 and the project now builds with Go 1.27.5. Go 1.27.3 showed no slowdown in the core benchmarks, which ran on a third, slower and noisier VM with the book before D038 ([`bench-results/go1.27`](../bench-results/go1.27/benchstat.txt), [D037](DECISIONS.md)); 1.27.4 and 1.27.5 are security patch releases and were not compared with 1.27.3.
- **Durability.** No test covers a machine crash on Linux ([D017](DECISIONS.md)), and on Windows a log or ID reservation just created or renamed may be lost ([D027](DECISIONS.md)).
- **Replay.** The benchmark reads a log the page cache holds; a cold start also waits for the disk. A start replays only the log its snapshot does not cover, but it restores each symbol's live state, so its time grows with the resting orders and the `client_id` names still held (D073, D079), and the slot of D075 has not run. Replaying a `client_id` on every order costs more than `BenchmarkReplay` shows: with 10 symbols 0.4M commands/s against 1.87M, on another machine ([`restart-default`](../bench-results/restart-default/results.txt)). With every order named and names kept for ever, the capped set of D075 holds 782,991 names after 1,179,648 commands and 5,831,673 after 10,616,832, 0.55 a command, as `TestWriteRestartSet` reports.
- **Many symbols.** Every table above is for one symbol. With many the disk slows the engine down: at full load, without HTTP, on ext4 on a 4 vCPU cloud VM, it took 931,000 commands/s with 1 symbol, 324,000 with 100, 375,000 with 1,000 and 188,000 with 9,950, and with the logs in memory 764,000 with 1,000 ([`many-symbols`](../bench-results/many-symbols/README.md#the-code-of-d110)). Beside it v0.3.0 took 934,000 with 1, 394,000 with 100, 34,000 with 1,000 and 11,000 with 9,950. From 101 symbols on the logs are fsynced in rounds (D110). Memory with many symbols is not measured, and the slot of D069 has not run.
- **Windows.** The figures are disk tests. A laptop's local SSD should behave like the runner's local disk, but that was not measured.

## Measuring again

```bash
go test -run='^$' -bench='^(BenchmarkApply|BenchmarkApplyDeep|BenchmarkRestingOrders)$' -benchmem -count=10 ./book
```

The comparison of builds under Matching core builds a test binary of each commit with `go test -c -o book.NAME.test ./internal/book` (the build with only node reuse is ea8d5fe with [`reuse-on-map.diff`](../bench-results/core-reuse/reuse-on-map.diff) applied), alternates them with [`bench-results/core-reuse/run.sh`](../bench-results/core-reuse/run.sh) `OUT 1 10 NAME...` and compares them with benchstat (`golang.org/x/perf/cmd/benchstat`).

The comparison with other engines needs git, clang, cmake, g++, Go, python3, and the Boost headers and {fmt} library (libboost-dev and libfmt-dev on Ubuntu); DIR is a working directory outside the repository:

```bash
scripts/harness.sh setup DIR
scripts/harness.sh cases DIR bench-results/harness
scripts/harness.sh perf DIR bench-results/harness 1 10
scripts/harness.sh summary bench-results/harness > bench-results/harness/summary.txt
```

The adapter variants apply [`no-batch.diff`](../bench-results/harness/adapter/no-batch.diff) or [`push-each.diff`](../bench-results/harness/adapter/push-each.diff) to `cmd/harness-adapter/main.go`, build the library as `setup` does, and run the harness on normal ten times each.

On the laptop the comparison of D055 and the published seeds of D054 run with GCC 16.2.0 first on PATH; the slot itself, with the check of D053 and the host record, ran from the scripts in [`harness-laptop/slot`](../bench-results/harness-laptop/slot):

```bash
export CC=gcc CXX=g++ ENGINES="matching-engine matching-engine-single cpptrader kautenja"
scripts/harness.sh setup DIR
scripts/harness.sh audit DIR OUT
scripts/harness.sh perf DIR OUT 1 10
scripts/harness.sh summary OUT > OUT/summary.txt
ENGINES=matching-engine scripts/harness.sh seeds DIR OUT 100
ENGINES="cpptrader kautenja" scripts/harness.sh seeds DIR OUT @bench-results/seeds/controls.txt
ENGINES=matching-engine scripts/harness.sh seed-audits DIR OUT OUT/seeds/matching-engine-100.json
ENGINES=matching-engine JOBS=4 scripts/harness.sh seeds DIR OUT all
```

The slot of D058 ran from the scripts in [`level-reuse/slot`](../bench-results/level-reuse/slot): `build.sh` builds every tree it measures, `slot.sh` runs the check of D053 and the host record on Windows, and `slot-wsl.sh` runs the four parts in WSL2; Part A is the D055 commands above. Parts B to D need the four builds in DIR/bench as `matching-engine-B_adapter.so`, `-L`, `-D` and `-LD`, built as `setup` builds the book's adapter; `replay-NAME.test` from `go test -c -tags prof -o replay-NAME.test ./internal/harness` and `book.NAME.test` as under Matching core, of the same trees; and HASH, the scenario's line in DIR/bench/reference/correctness_hash.txt:

```bash
ENGINES="matching-engine-B matching-engine-L matching-engine-D matching-engine-LD" scripts/harness.sh perf DIR SLOT/B 1 10
ME_PROF_WORKLOAD=DIR/bench/orders_normal_s23_n1000000.bin ME_PROF_HASH=HASH ME_PROF_PASSES=6 ME_PROF_WIRE=alt ME_PROF_PIN=2 \
  ./replay-B.test -test.run '^TestProfReplay$' -test.count=1 > SLOT/C/B/normal/1.txt 2>&1; echo "exit $?" >> SLOT/C/B/normal/1.txt
BIN=. bench-results/core-reuse/run.sh SLOT/D 1 10 B L
python3 bench-results/level-reuse/summary.py SLOT > SLOT/summary.txt
cd SLOT/D && benchstat B.txt L.txt > benchstat.txt && benchstat B-latency.txt L-latency.txt > benchstat-latency.txt
```

Part C runs the replay command for each scenario, normal then swing-25, and each build, in the order B, L, D, LD for run 1 and LD, D, L, B for run 2.

```bash
go test -run='^$' -bench='^BenchmarkReplay$' -benchmem -count=10 ./internal/engine
```

```bash
make e2e OUT=bench-results/e2e
```

```bash
ENGINE_FLAGS=-sync-interval=-1ns make e2e OUT=bench-results/e2e-fsync
```

On one machine (D053): check that the machine is quiet as D053 says; on a Windows host, start the record of its cores; then, in WSL2, the pilot matrix with each side pinned to half of the CPUs, which writes `results/`, and the sweep up to 71,429/s; then average the record over each run of both:

```bash
python scripts/hostcpu.py cores > host-cores.txt && python scripts/hostcpu.py record 7200 host-cpu.csv  # Windows
COMMIT=$(git rev-parse HEAD) TREE=$(git rev-parse 'HEAD^{tree}') scripts/pair.sh local                  # WSL2
make e2e OUT=bench-results/laptop-e2e RATES="10000 15000 20000 25000 30000 40000 50000 60000 71429"     # WSL2
python scripts/hostcpu.py runs host-cores.txt host-cpu.csv results/runs.jsonl                            # Windows
python scripts/hostcpu.py runs host-cores.txt host-cpu.csv bench-results/laptop-e2e/runs.txt             # Windows
```

`pair.sh local` makes its own engine key. Between two Pods (D050), each Pod runs the start command that `scripts/pair.sh boot` prints and also needs ENGINE_KEY, one key in 64 hex digits, the same on both Pods; `go run ./cmd/engine keygen 1 engine.key` writes one to `engine.key`.

```bash
python3 scripts/plot.py sweep docs/img/latency-by-load.svg bench-results/e2e
python3 scripts/plot.py percentiles docs/img/latency-durability.svg 20000 "fsync every 10 ms=bench-results/e2e" "fsync before every reply=bench-results/e2e-fsync"
```

The engine serves profiles with `-pprof`, for example `go run ./cmd/engine -keys keys/keys -allow-self-trade -pprof 127.0.0.1:6060` with the keys file `make run` makes, then `go tool pprof -http=: 'http://127.0.0.1:6060/debug/pprof/profile?seconds=10'` while loadgen runs.
