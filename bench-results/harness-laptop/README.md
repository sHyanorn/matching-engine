# The book against CppTrader and Kautenja on one laptop

The timed slot of D055 on the laptop of
[`laptop-matrix`](../laptop-matrix/README.md), in WSL2, on 2026-12-06: the
flash1-dev benchmark at 424e4e5 with four engines, this book with messages
in runs and with one message per call, CppTrader 731ea64 and Kautenja
88416a1, 10 rounds of the five scenarios at seed 23, 200 timed runs and 20
state audits. Every engine was VALID on every scenario. CppTrader and
Kautenja each won all 10 pairs of one round and one scenario against the
book in every scenario, so by D055 both are faster than the book on this
laptop. The book's result is 7.871M messages/s, its lowest scenario median
with messages in runs, against 10.556M for CppTrader and 9.585M for
Kautenja. D055 has nothing else run on the machine during the slot; light
work ran on the Windows side during it (see The host).

## What ran

The book was built from main's head bd4c488 with no uncommitted changes and
Go 1.27.4, GOMAXPROCS at its default; the one-message-per-call build is the
same commit with [`no-batch.diff`](../harness/adapter/no-batch.diff) applied
to a temporary copy, which is why `versions.txt` records uncommitted changes
for it. CppTrader and Kautenja ran through the benchmark's own adapters:
CppTrader's takes one message per call
([`cpptrader_adapter.cpp`](https://github.com/flash1-dev/matching-engine-benchmark/blob/424e4e5649652febb5b0c4c80859d74c4654131e/additional_references/cpptrader_adapter/cpptrader_adapter.cpp#L166)),
Kautenja's takes messages in runs through `engine_on_batch`
([`kautenja_adapter.cpp`](https://github.com/flash1-dev/matching-engine-benchmark/blob/424e4e5649652febb5b0c4c80859d74c4654131e/additional_references/kautenja_adapter/kautenja_adapter.cpp#L359)),
and both push each report alone. The C++ adapters were built by the
benchmark's build scripts (`-std=c++20 -O3 -march=native`) and the harness
and the generator by CMake, all with GCC 16.2.0; CppTrader with CppCommon
e140119 and the {fmt} 9.1.0 headers, and the harness's transport with the
Boost 1.92.0 headers (`versions.txt`, with each adapter's SHA-256). Every
run used the harness's default pinning, the matcher on vCPU 2 and the
drainer on vCPU 3, with no nice and no taskset (`env.txt`). In each round
each engine ran each scenario once, and the engine that ran first moved by
one each round (`runs.txt`). A rehearsal of one round ran first and is not
published, as D055 has it.

The check of D053 ran three times, each repeat 5 minutes after a failed
check ended (`precheck.txt`):

| Attempt, UTC | WSL 1-minute load | Mains power | Windows busy over 60 s | Outcome |
|---|---|---|---|---|
| 13:42:44 | 0.60 | True | 11.75% | fail |
| 13:48:46 | 0.00 | True | 23.44% | fail |
| 13:54:51 | 0.08 | True | 9.33% | pass |

After the third: the host record from 13:55:55 UTC, `env.txt` at 13:55:56
(WSL load 0.11), the 20 audits, then the 200 runs from 14:00:41 to 14:10:56
UTC (`runs.txt`, `done.txt`).

## Results

Median of 10 runs, M messages per second (`summary.txt`, which CI computes
again from the runs on every push):

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 9.419 | 5.023 | 11.292 | 13.825 |
| normal | 8.109 | 4.548 | 10.556 | 9.585 |
| swing-25 | 7.871 | 4.476 | 10.677 | 11.475 |
| swing-40 | 8.251 | 4.535 | 11.131 | 11.096 |
| flash-crash | 8.469 | 4.577 | 11.674 | 11.728 |
| Lowest median, the benchmark's result | 7.871 (swing-25) | 4.476 (swing-25) | 10.556 (normal) | 9.585 (normal) |
| Scenarios VALID | 5 of 5 | 5 of 5 | 5 of 5 | 5 of 5 |

Slowest and fastest run of each scenario:

| Scenario | This book, in runs | This book, one per call | CppTrader | Kautenja |
|---|---|---|---|---|
| static | 8.098 to 9.956 | 4.926 to 5.131 | 10.618 to 11.677 | 13.009 to 14.093 |
| normal | 5.659 to 8.401 | 4.016 to 4.678 | 9.628 to 10.826 | 9.346 to 9.965 |
| swing-25 | 6.574 to 8.326 | 4.107 to 4.555 | 10.236 to 11.324 | 11.041 to 11.910 |
| swing-40 | 7.398 to 8.584 | 4.453 to 4.690 | 10.174 to 11.431 | 9.444 to 11.634 |
| flash-crash | 7.590 to 8.884 | 4.226 to 4.762 | 11.103 to 11.942 | 11.081 to 11.938 |

Pairs of one round and one scenario won by a strictly higher throughput,
the book with messages in runs against each engine:

| Scenario | Book won against CppTrader | CppTrader won | Book won against Kautenja | Kautenja won |
|---|---|---|---|---|
| static | 0 of 10 | 10 of 10 | 0 of 10 | 10 of 10 |
| normal | 0 of 10 | 10 of 10 | 0 of 10 | 10 of 10 |
| swing-25 | 0 of 10 | 10 of 10 | 0 of 10 | 10 of 10 |
| swing-40 | 0 of 10 | 10 of 10 | 0 of 10 | 10 of 10 |
| flash-crash | 0 of 10 | 10 of 10 | 0 of 10 | 10 of 10 |

- **The batch rule.** With messages in runs the book's lowest median is
  7.871, with one message per call 4.476; the first beats the second by
  3.394, more than the 0.1 of the benchmark's rule, so 7.871 is the book's
  result. Both builds are VALID on all five scenarios.
- **Runs.** In every scenario the slowest run of CppTrader and of Kautenja
  is faster than the book's fastest. The book's slowest run, 5.659 on
  normal in round 7, is its only run below 6.5.
- **Correctness.** Every run and every audit had the published report hash;
  each of the 20 audits matched Liquibook in 192 state checks and was VALID;
  every run and audit exited 0.

## The host

Windows has 4 performance cores, logical processors 0 to 3 (efficiency
class 1), and 4 low-power cores, 4 to 7 (class 0), one thread each
(`host-cores.txt`). `scripts/hostcpu.py` recorded how busy each logical
processor was and at what share of its nominal frequency, once a second
from 13:55:55 to 14:10:55 UTC, through the audits and the runs
(`host-cpu.csv`); each check of D053 recorded its own 60 s
(`precheck-*.csv`). `host-runs.txt` averages the record over each run: 2
to 4 samples, as each harness call took 2 to 4 s, of which the timed
window was 0.14 to 0.50 s. A run's figure for a class is the mean over its 4
cores; over the 200 runs:

| | Busy, % | Frequency, % of nominal |
|---|---|---|
| Performance cores | 14.5 to 38.1, median 19.5 | 136.8 to 185.4, median 158.9 |
| Low-power cores | 0.3 to 16.8, median 2.3 | 109.3 to 150.2, median 123.8 |
| All 8 | 7.7 to 27.4, median 10.8 | |

The median of the runs' total, which includes the engines' own threads, was
10.7% for the book with messages in runs, 12.4% with one message per call,
10.4% for CppTrader and 10.2% for Kautenja.

Other light work ran on the Windows side during the slot, from the first
check at 13:42:44 to the end at 14:10:56 UTC: reading files and git commands,
and one pytest run on Windows that ended by 13:53:21 UTC, before the
per-second record began. The record covers the audits and the runs; no run
is excluded.

## Files

- `env.txt`: the code, the protocol's commit, the tools, the pinning and
  WSL's load at the start. `versions.txt`: the commits and compilers of
  every build and each adapter's SHA-256.
- `precheck.txt`, `precheck-*.csv`: the three checks and the 60 s of the
  host record each read.
- `runs.txt`: each run's UTC start and end. `runs/ENGINE/SCENARIO/ROUND.txt`
  and `.json`: the harness's output, ended by its exit code, and the result
  JSON whose `throughput_msgs_per_s` is the run's figure.
- `audits/ENGINE-SCENARIO.txt` and `.json`: the 20 state audits.
- `summary.txt`: `scripts/harness.sh summary`, as D055 decides.
- `host-cores.txt`, `host-cpu.csv`, `host-runs.txt`: the host record.
- `done.txt`: written last; a slot without it was interrupted.
- `slot/`: `build.sh` built what the slot ran and times nothing; the slot
  ran from Git Bash on Windows (`slot.sh`, `check.sh`) and in WSL
  (`slot-wsl.sh`, `env.sh`).

The home directory in these files is written as `~`, and the Windows user
as `user`.

## Limits

One laptop in one slot and one seed per scenario. The host decides whether
a performance or a low-power core runs vCPUs 2 and 3 and can move them
during a run (D053), so a run's throughput depends on where the host placed
it; the record gives each logical processor's load and frequency, not which
vCPU ran on it, and corrects nothing. Light work ran on the Windows side
during the slot, which D055 rules out (see The host). The figures rank the
engines on this laptop only; they are not converted to Graviton4 and not
set against the benchmark's published roster.
