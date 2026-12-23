# Self-trade prevention, before and after (D095)

Before is v0.2.1, commit 737ed0f, and after is 5f661ee. Both ran by turns on
one cloud VM: Intel Xeon 2.10 GHz, 4 vCPUs, Linux 6.18, ext4, Go 1.27.5. The
link layouts ran at c2091cb, which has the same book.

## Order to trade through the engine

`e2e.sh`, 20 rounds of each at 10,000 requests/s for 10 s, both with one account
that trades with itself: after has `-allow-self-trade`, which before does not
know. Every run was valid (`e2e.txt`). The median of the runs, with 95%
bootstrap intervals over the rounds:

| Order to trade push | Before | After | Change |
|---|---|---|---|
| p50 | 0.291 ms | 0.290 ms | -0.3% (-3.0% to +2.5%) |
| p90 | 0.598 ms | 0.578 ms | -3.3% (-7.5% to +3.9%) |
| p99 | 2.22 ms | 2.15 ms | -3.1% (-38% to +15%) |
| p99.9 | 6.02 ms | 5.36 ms | -11% (-59% to +80%) |

No difference shows. The runs are too short to tell one above p90.

## The benchmarks of the core

20 rounds of each, pinned to one CPU (`core`, `latency`). The time of a command:

| Benchmark | Before | After | Change |
|---|---|---|---|
| Apply, sd=5 | 140.7 ns | 136.8 ns | none shown (p=0.39) |
| Apply, sd=50 | 130.2 ns | 132.2 ns | none shown (p=0.56) |
| Apply, sd=5, 1,000 owners | | 138.4 ns | |
| Apply, sd=50, 1,000 owners | | 135.1 ns | |
| ApplyDeep, 10,000 resting, sd=5 | 106.0 ns | 96.0 ns | -9.4% |
| ApplyDeep, 10,000 resting, sd=50 | 110.9 ns | 104.5 ns | -5.8% |
| ApplyDeep, 1M resting, sd=5 | 164.6 ns | 120.5 ns | -27% |
| ApplyDeep, 1M resting, sd=50 | 165.7 ns | 127.5 ns | -23% |
| RestingOrders, 1M orders | 500 ms | 440 ms | -12% |

The gain at 1M resting orders was there in each of three link layouts, and
with the first prototype too. Why was not looked into further.

In `ApplyLatency` p50 to p99 are within 5% of before, but for p99 of
empty-to-1M, 2.7 to 3.0 µs (p=0.06). p99.9 at sd=50 rose from 2.4 to 3.2 µs
(p=0.02), and p99.99 did not. The largest time of empty-to-1M went from 8
to 15 ms while its p99.99 fell from 181 to 33 µs. That is where the garbage
collector falls in the growth of the order index, whose code did not change:
without it the largest is 0.3 ms before and 0.1 ms after, and with `GOGC=50` it
is 17 and 16 ms.

## The core, over random link layouts

One program held the book of both commits and applied the flow of
`BenchmarkApply`, 65,536 commands on an empty book, with each in turn, 50
times. It was linked 12 times with another `-randlayout`, as where the linker
puts the code moves the time by 1 to 3%. `layouts/N.txt` has for each link the
median time of a command in ns and the median of its ratio to before. The table
has the means over the links, with 95% bootstrap intervals.

| Flow | Before | After | Change |
|---|---|---|---|
| sd=5, no owner | 118.4 ns | 115.1 ns | -3.1% (-3.8% to -2.5%) |
| sd=5, 1,000 owners | 120.9 ns | 117.6 ns | -3.4% (-4.2% to -2.7%) |
| sd=50, no owner | 125.3 ns | 123.1 ns | -1.1% (-1.6% to -0.5%) |
| sd=50, 1,000 owners | 129.2 ns | 127.3 ns | -0.6% (-1.4% to +0.4%) |

Before knows no owners, so its orders have none in any row. `by-value` in the
files is the commit before, ae89bf4, whose functions copied the command: 1.8%
(0.8% to 3.2%) slower than before at sd=50 without owners.
