# Amends and post-only orders, before and after (D125 to D128)

Two questions: does a stream without the new commands run as fast as before,
and what does an amend cost beside a cancel and a new order?

- **A stream without them, one line failed.** With the stream of D130 merged, a command through the engine takes 4.0 to 6.0% longer than in 0.4.0. The line is 2%. On one CPU no difference shows, so the loss lies in how the client's and the symbol's threads wake each other. In the load test no difference shows. The core takes 0.9% longer at sd=5 (95%: 0.4% to 1.4%), and at sd=50 no difference shows.
- **An amend** takes 38 to 73% of the time of a cancel and a new order.

There were three runs, all from 2026-12-27. `summary.py DIR` prints the tables.

| Run | After | The engine, on four CPUs | Tables |
|---|---|---|---|
| [`out`](out) | 51f991c, amends without the stream | one benchmark faster, no difference in two | [`summary.md`](summary.md) |
| [`merged`](merged) | bf28e70, with the stream | 4.6 to 7.0% slower: failed | [`merged.md`](merged.md) |
| [`final`](final) | d12b279, with later fixes of both | 4.0 to 6.0% slower: failed | [`final.md`](final.md) |

No Go file but tests changed after d12b279.

## The rules, fixed before the first run

- Before is f0b6a6c, version 0.4.0. After is the commit that `env.txt` beside the runs names. Both run on one cloud VM with nothing else running, by `run.sh`, in 20 rounds.
- A round runs three cases by turns: before, after, and same, which is before once more. Same shows how far two runs of one program lie apart. The benchmark programs are linked anew each round with a random layout, as where the linker puts the code moves the time by 1 to 3% (`../self-trade`).
- In each round a benchmark runs three times for each case, by turns, and the median counts, as other machines on the host can hold one run up. The load test runs once for each case.
- Three loads, none with an amend or a post-only order:
  - the core: `BenchmarkApply`, the flow of SPEC §9 at sd=5 and sd=50, on one CPU;
  - the engine: `BenchmarkPlaceOrder` and `BenchmarkRestAndCancel`, each command answered before the next, on four CPUs;
  - the load test: `cmd/engine` and `cmd/loadgen` of 0.4.0 at 10,000 requests/s, 2 s of warm-up and 10 s measured, from an order to the push of its trade.
- The figure is the median over the rounds of the ratio to before in the same round, with its 95% bootstrap interval and its range.
- A difference shows if the interval of after leaves out 1 and its median lies outside the interval of same. Then the code after is slower or faster by that median. Without both, no difference shows, which is what "within the noise" means here.
- If after is slower by more than 2%, the cause is looked for in the code, and changed code runs all rounds again. A smaller loss is published as one.
- A run that loadgen calls invalid takes its round out of the load test. With more than 5 such rounds the load test has no figure.
- An amend has no line to meet: `BenchmarkAmend` runs three times a round, on after, and each way to change an order is compared with the cancel and the new order of the same round.

### The core once more, fixed before its run

The 20 rounds show no difference in the core, but their intervals reach from -8% to +9%, so they cannot tell a small loss. `core.sh` can: it holds the book of before, of after and of before again in one program, which applies the flow with each by turns, 50 times, and is linked 20 times with another layout (the method of `../self-trade`).

- The figure is the mean over the links of the median ratio to before, with its 95% bootstrap interval over the links, at sd=5 and at sd=50.
- The rule is the one above: a difference shows if the interval of after leaves out 1 and its mean lies outside the interval of same, and the cause of a loss above 2% is looked for in the code.

### With the account stream, fixed before its run

The stream of an account's own orders and fills (D130 to D133) was merged after these runs. `run.sh` and `core.sh` run once more, over the same rounds and links and by the same rules. Before is f0b6a6c again, and after is the merged commit that `merged/env.txt` names. No stream is open: what 1,000 of them cost is D134's question.

**Its first run failed the line.** On bf28e70 a command through the engine takes 4.6 to 7.0% longer than in 0.4.0 ([`merged.md`](merged.md)). The core and the load test stay under it.

### The engine on one CPU, fixed before its run

In these benchmarks a client and the symbol wait for each other with every command. On four CPUs they wake each other's threads, and that is where most of the time goes. On one CPU one thread does both, and what is left is the work of the code. So `run.sh` and `core.sh` run once more, on the merged code with the later commits of the stream, and `run.sh` now runs the engine's benchmarks on one CPU too.

- Four CPUs are judged as before. If the line fails again, it is published as failed.
- If one CPU shows a loss above 2% too, the work of the new code is the cause, and the search goes on there. If it does not, the loss lies in how the threads wake each other.

**What it showed.** Four CPUs failed the line again. On one CPU the three benchmarks are at -2.7%, +0.9% and +1.8%, and none of them shows a difference. The code with amends alone had no loss either, so it came with the stream. No code was changed for it.
