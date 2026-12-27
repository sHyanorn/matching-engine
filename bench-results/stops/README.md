# What stop orders cost (D139)

Three questions: does a stream of orders without a stop price run as fast as before, does it with 100,000 stop orders parked beside it, and how long do stop orders hold up their symbol when one trade reaches many of them?

## The rules, fixed before the run

The rule and the line of 1.02 are those of [D139](../../docs/DECISIONS.md), which was pushed before any run. This is how the scripts measure it.

- Four cases: before is 7c320c8, the last commit without stop orders. Same is before once more, linked with another layout, and shows how far two runs of one program lie apart. After is the commit with stop orders. Parked is after with 100,000 stop orders, half of them buys 1,000 to 1,999 ticks above the middle of the load and half sells as far below, where no price of the load comes.
- **The core:** `core.sh BEFORE AFTER 20 OUT/core.txt`. The books of all four in one program, linked 20 times.
- **The engine and the load test:** `run.sh BEFORE AFTER 20 OUT`. In each of 20 rounds the benchmarks run three times for each case, by turns, and the median counts. The load test runs once for each, at 10,000 requests/s, 2 s of warm-up and 10 s measured. A run that loadgen calls invalid takes its round out of the load test, and with more than 5 such rounds it has no figure.
- **The engine on one CPU** has no line. On four CPUs a client and the symbol wake each other's threads with each command, and that can hide or make a loss ([`../amend`](../amend/README.md)). On one CPU what is left is the work of the code.
- **Many at once:** `go test -run '^$' -bench '^BenchmarkTriggers$' -benchtime 1x -count 20 ./internal/engine > OUT/many.txt`. The time from the order that makes the trade to the answer to an order that another client sends after it.
- `summary.py OUT` prints the tables.
- Nothing else runs on the machine. If a line fails, the result is published as failed and the cause is looked for once.
