# What stop orders cost (D139)

Three questions: does a stream of orders without a stop price run as fast as before, does it with 100,000 stop orders parked beside it, and how long do stop orders hold up their symbol when one trade reaches many of them?

The run is from 2026-12-27, of 0727305 beside 3e9c5d1. **The line failed.**

- **Without stop orders it held in the core and in the load test,** whose line looks at the p50 alone. It failed in the engine's benchmarks, where a program in the same process sends one command after the other: they take 2.1 to 6.9% longer.
- **With 100,000 stop orders parked it held in the load test alone.** The core takes 3.3 and 7.8% longer, and the engine's benchmarks 13 to 29%.
- **With 100,000 orders beside the load, parked or resting, the slowest answers over HTTP take about twice as long.** That is the garbage collector ([below](#the-tail-over-http)).
- **One trade that reaches 10,000 stop orders holds up its symbol for 5 ms, or for 10 ms if each of them trades.** With 100,000 it is 94 and 159 ms, and with 1,000,000 it is 1.3 and 2.1 s. That is with 500 for each account, as D143 allows, on 6011711 ([`many-6011711.txt`](many-6011711.txt), which `many.py` reads). With all of one account 0727305 took 4 and 9 ms for 10,000, and 85 and 132 ms for 100,000. All of this is inside the engine.
- **Over HTTP on a slower machine 1,000,000 took 1.9 s in one run where they rest, and 3.2 to 3.7 s in six where each trades.** A reader measured it, and [`over-http.txt`](over-http.txt) has the figures and how they were made. The benchmark on that machine takes 1.7 to 2.0 s and 2.6 to 3.6 s. Why HTTP takes longer was not found.

**The cause:**

- **Parked orders cost what any open orders cost.** 100,000 limit orders that rest at the same prices cost the engine without stop orders as much or more: 12 to 36% on an empty book, where parked ones cost 10 to 28%. On one CPU, with the garbage collector off, 5 to 11% are left of 19%. With 100,000 other orders open already, parked ones cost 9.3% on four CPUs and resting ones 9.7%, and on one CPU no difference shows for either. So by the rule no code was changed for it. The core has no such control.
- **What a stream without stop orders loses in the engine comes with the stop orders in `book`, and is explained in part.** A second search found the commit, below.

## Once more, of 0.6.0 as it comes out

All of the run was made again on 2026-12-31, of 7a6cb8e beside eba7839b, which is v0.5.0 ([`v0.6.0/summary.md`](v0.6.0/summary.md)). **The line failed again, and nowhere that it had held before.**

- **Without stop orders** it held in the core (1.009 and 1.009 times as long), in the load test (0.971) and in two of the engine's three benchmarks (0.991 and 1.019). An order and a cancel with 100,000 others open took 1.029 times as long, with 0.980 to 1.051 as its interval.
- **With 100,000 stop orders parked** it held in the load test alone (0.993). The core took 1.080 and 1.038 times as long, and the engine's benchmarks 1.042 to 1.207.
- By the rule set before the run, the search below stands as the cause.
- **The case over the line, with the global variables moved in each round too** ([`steps/v0.6.0.txt`](steps/v0.6.0.txt), 20 rounds of `steps.sh`, b3d148d beside eba7839b): 1.016 times as long (95%: 0.995 to 1.058), and 1.047 (1.032 to 1.071) without the garbage collector. The build of 2026-12-27 had 1.098 and 1.028. This has no line, and the one above stays failed.
- **What the line does not look at:** from an order to the push of its trade 100,000 parked orders took 1.26 times (95%: 1.16 to 1.34) as long at p99, in all 20 rounds, and 1.98 times (1.74 to 2.16) at p99.9. The run of 2026-12-27 had 1.04 and 2.21 on a faster machine.

## The second search: which commit, and why

All runs are of the case that failed most clearly: an order that rests and a cancel, with 100,000 others open, on four CPUs. The rules are in D139, each written before its run. `steps.py` and `wakes.py 0` print the tables of the files in [`steps`](steps).

| Question | Answer | File |
|---|---|---|
| Which commit is the step? | 0727305, 1.049 times the one before it, with the same code in what runs. In 20 rounds more 1.056 (95%: 1.031 to 1.059) | `first.txt`, `pair.txt` |
| Is it the code? | No. A random layout moves the functions and leaves the global variables where they are. With those moved too in each round it is 1.012 (0.978 to 1.030) | `globals.txt` |
| Which commit is it then? | 19cac37, stop orders in `book`: 1.085 (1.053 to 1.104). In all, 0727305 takes 1.098 times (1.053 to 1.133) as long as 3e9c5d1, and 1.028 (0.992 to 1.062) without the garbage collector | `globals.txt` |
| What is different there? | Threads sleep 1.083 times (1.055 to 1.111) as often. No structure changes its size class, and an operation allocates as much as before | `wakes.txt` |
| Does small work do that? | Yes. A loop in the old code that takes 0.2 µs on one CPU takes 1.1 µs on four, with 1.165 times as many sleeps | `wakes.txt` |
| Is that all of it? | No. Stop orders add 0.05 to 0.2 µs on one CPU in three runs, and 0.7 to 1.0 µs on four | `wakes.txt`, `pointer.txt`, `request.txt` |
| Does it help to copy commands less? | No: 1.012 (0.990 to 1.036) on one CPU. Taken back | `pointer.txt` |
| Does a request of 128 bytes help? | Not that it shows: 0.990 (0.973 to 1.007) on four CPUs. Taken back | `request.txt` |

**What this says of the run above.** Its cases were linked with random layouts that left the global variables in place, so in the engine's benchmarks up to 6% can lie in where those were. 1.098 is the better figure for this case. The other two cases were not measured in this way. At the p50 over HTTP no difference shows. Not looked at: whether fields that two threads write share a cache line since then.

## The tail over HTTP

A reader found in the files of the registered run what its line does not look at: from an order to the push of its trade 100,000 parked orders take 2.21 times (95%: 2.10 to 2.40) as long at p99.9. `tail.sh` runs the load test on 6011711 with nothing beside the load, with 100,000 orders parked, and with 100,000 resting at the same prices, by the rules in D139. [`tail.md`](tail.md) has the tables.

| At p99.9 | None | Parked | Resting | Parked to none | Parked to resting |
|---|---|---|---|---|---|
| 20 rounds ([`tail`](tail)) | 2.36 ms | 5.46 ms | 5.39 ms | 2.24 (2.00 to 2.45) | 1.06 (1.02 to 1.14) |
| 12 rounds with the collector's trace ([`tail-gc`](tail-gc)) | 2.50 ms | 5.99 ms | 5.72 ms | 2.48 (2.25 to 2.77) | 1.15 (0.89 to 1.29) |
| 12 rounds without the collector ([`tail-off`](tail-off)) | 1.84 ms | 1.83 ms | 1.89 ms | 0.98 (0.96 to 1.01) | 0.96 (0.89 to 1.01) |

- **The tail is the work of Go's garbage collector.** It goes through every order that the engine holds, and while it does, some answers wait. With 100,000 orders it marks for about 9 ms at a time, and for 2 ms without them. Without the collector no difference shows.
- **It is the number of orders.** The collector marks no longer for parked orders than for resting ones, 8.9 and 9.4 ms, and the live heap is as large. Whether parked ones are 6% slower than resting ones is not settled: the first run says so, and the interval of the second holds 1.

## Code kept for speed

a05bad3 checks a command by pointer, looks at two stop prices after a match in place of two trees, and has the few lines that follow a match twice, so that a new order does without a call. The core takes 4.6% less time with it at sd=5 (95%: 4.1 to 5.1%) and 3.8% less at sd=50 (3.2 to 4.3%). [`a05bad3.txt`](a05bad3.txt) is from `core.sh 19cac37 a05bad3 20 a05bad3.txt`, where before is the commit before it, also with stop orders.

[`summary.md`](summary.md) has the tables, and [`out`](out) the files that they are made of.

## The rules, fixed before the run

The rule and the line of 1.02 are those of [D139](../../docs/DECISIONS.md), which was pushed before any run. This is how the scripts measure it.

- Four cases: before is 3e9c5d1, the last commit without stop orders. Same is before once more, linked with another layout, and shows how far two runs of one program lie apart. After is the commit with stop orders. Parked is after with 100,000 stop orders, half of them buys 1,000 to 1,999 ticks above the middle of the load and half sells as far below, where no price of the load comes.
- **The core:** `core.sh BEFORE AFTER 20 OUT/core.txt`. The books of all four in one program, linked 20 times.
- **The engine and the load test:** `run.sh BEFORE AFTER 20 OUT`. In each of 20 rounds the benchmarks run three times for each case, by turns, and the median counts. The load test runs once for each, at 10,000 requests/s, 2 s of warm-up and 10 s measured. A run that loadgen calls invalid takes its round out of the load test, and with more than 5 such rounds it has no figure.
- **The engine on one CPU** has no line. On four CPUs a client and the symbol wake each other's threads with each command, and that can hide or make a loss ([`../amend`](../amend/README.md)). On one CPU what is left is the work of the code.
- `cause.sh` parks 100,000 orders for one account, which no commit after D143 allows without its flag. `run.sh` and `tail.sh` set it.
- **Many at once:** `go test -run '^$' -bench '^BenchmarkTriggers$' -benchtime 1x -count 20 ./internal/engine > OUT/many.txt`. The time from the order that makes the trade to the answer to an order that another client sends after it.
- `summary.py OUT` prints the tables, and `many.py FILE` that of many at once.
- Nothing else runs on the machine. If a line fails, the result is published as failed and the cause is looked for once.

## The cause, fixed before its run

`cause.sh BEFORE AFTER 20 OUT/cause.txt` runs the engine's benchmarks once more, with four cases that each change one thing. The two questions and how the answer is read:

- **Why does a stream without stop orders take longer?** The stop price made the request that goes from the caller to the goroutine of the symbol 136 bytes, where it was 128. Between two CPUs that is a third cache line. Wide is before with a request of 136 bytes, and narrow is after with one of 128. If on four CPUs wide is slower than before and narrow faster than after, each with an interval that leaves out 1, the size is the cause. The request is then made to fit 128 bytes again, and all of the run above is done again on that code.
- **Why do parked orders cost so much?** Resting is before with 100,000 limit orders in the places of the stop orders. If it costs as much as parked, the loss is what any 100,000 open orders cost the engine, and no code is changed for it. What is gone without the garbage collector is its work.
