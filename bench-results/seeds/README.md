# The book on the benchmark's published seeds

The flash1-dev benchmark publishes, besides the canonical seed 23, the
SHA-256 of the agreed report stream for 10,000 more seeds of each of its
five scenarios (`reference/correctness_hash.txt` at 424e4e5). A cell, one
seed and one scenario (1,000,000 orders, about 2M messages), passes when the
book's report stream has the published hash (D054). Every run here was made
on the laptop of [`laptop-matrix`](../laptop-matrix/README.md), in WSL2, with
the tools in `toolchain.txt`; unless a section says otherwise, at nice 19
with 2 jobs while other jobs shared the machine.
The home directory in the paths of the logs and reports is written as `~`,
and the owner in `ls -l` output and the Windows user in `/mnt/c` paths as
`user`.
Commits that held the home directory in these files were rewritten, which
changed their hashes and those of later commits; the logs and
`all/night.sh` keep the old ones: c742063 is now db706ee and a0f4e57 is
now fc10944.

## 100 seeds

`scripts/harness.sh seeds DIR OUT 100` with ENGINES=matching-engine and
`--sample-seed 20261205`, at commit 88f5c94, from 2026-12-05 12:42:48 UTC,
43.7 minutes: **500 of 500 cells passed**, and the harness called all 500
runs VALID (the hash alone decides a cell). The 20 lowest of the 100 seeds
(`controls.txt`) ran with CppTrader and Kautenja as controls from 13:26:41
UTC: 100 of 100 cells passed for each, and the harness called every run
VALID.

- `matching-engine-100.json`, `.xml`: validate_seeds' JSON and JUnit
  reports: the seeds, and per cell the expected and computed hash, the
  harness's verdict and the time it took.
- `controls.txt`, `cpptrader-controls.*`, `kautenja-controls.*`: the
  controls.
- `estimate.json`: `validate_seeds.py --estimate --jobs 2 --sample-seed
  20261205`, a calibration sample of 2 seeds (10 cells, all passed) at
  13:37:15 UTC. It projected 36.4 hours for all 10,000 seeds at 2 jobs at
  that machine's load; the cells of the 100 took a median of 7.7 s each
  with 2 in parallel. Neither is a figure for a machine with nothing else
  running.
- `regression_seeds.txt`: seeds that ever failed, which CI runs on each
  push. None so far.

## Checks

`checks/setup-gcc16.txt`: `scripts/harness.sh setup` with GCC 16.2.0 and
ENGINES="matching-engine matching-engine-single cpptrader kautenja", from
2026-12-05 12:41:25 UTC, then the state audit of this engine on normal at
seed 23: hash PASS, 192 state checks matched Liquibook, VALID.

The checks of the scripts and of the CI job, in `checks/`, built with
Ubuntu's g++ 13.3.0 (`toolchain.txt`):

- `report-break.diff` makes the 1,000th trade of a run one too large. Run
  with the CI job's command (`--seeds 20 --fail-fast --jobs 2`), it failed
  two cells with their computed and published hashes and a command to
  reproduce each, and exited 1 (`report-break.txt`, `.json`). One cell
  passed, on static, whose workloads have few trades (827 at seed 23), so
  the change need not reach it.
- `audit-break.diff` adds 1 to the depth the adapter reports at the best
  bid. The state audit on normal at seed 23: hash PASS, state audit FAIL
  (11 of 192 checks), verdict INVALID, exit 1 (`audit-break.txt`).
- `resume/`: `scripts/harness.sh seeds` on 4 seeds (20 cells), stopped by
  SIGTERM after 25 s with 6 cells done (`run-1.txt`, `run-1.json`: 6
  cells, 14 not run, not passed); run again, all 20 cells ran once each
  and passed (`run-2.txt`, `seeds/matching-engine-four.json`); a third
  time, the run that passed was skipped (`run-3.txt`).
- `ci-commands.txt`, `ci-seeds.*`: the commands of the CI job `seeds` on a
  fresh clone of the benchmark, from 2026-12-05 11:06:55 to 11:23:13 UTC:
  100 of 100 cells passed; the regression list was empty, so its step ran
  nothing.

`checks/fixes-drill.txt`: the scripts at c742063, from 2026-12-05 13:49:22
to 14:13:32 UTC, with Ubuntu's g++ 13.3.0:

- summary: `bench-results/harness/summary.txt` and the fixture unchanged;
  the broken fixture exits 1 naming its file.
- cases: with ENGINES=matching-engine every case says "references none";
  with CppTrader and Kautenja, "references agree" in all 34.
- seeds: a run on a list of one seed (5 cells) is skipped when called
  again; with a second seed added to the list, 10 cells run; called again,
  skipped; with the adapter replaced by another build, all 10 run again.
  `seeds 1` with SAMPLE_SEED=1 runs, is skipped when called again, and
  runs another seed with SAMPLE_SEED=2. `seeds/versions.txt` names the
  compiler from CMake's cache and each adapter's SHA-256.
- seed-audits on one seed: normal, swing-25, swing-40 and flash-crash
  VALID; static stopped by the harness's 120 s limit on Liquibook's replay
  (at nice 19, on a loaded machine), so the call exited 1; called again it
  kept the four and ran static again, which stopped again. With the
  adapter of `audit-break.diff`, the four that finished were hash PASS,
  state audit FAIL, INVALID, and the call exited 1.

## On the idle machine

`idle-check/`: in a slot in which nothing else ran in WSL (1-minute load
0.07 at the start), with GCC 16.2.0, without nice, on 2026-12-05:

- The state audit on static, the scenario whose Liquibook replay the
  harness stops after 120 s: seed 23 from 15:39:17 to 15:40:05 UTC (47.9 s
  for the whole run) and seed 16590072, which had stopped at that limit at
  nice 19 on the loaded machine, from 15:40:05 to 15:40:55 UTC (50.4 s).
  Both hash PASS, 192 state checks matched Liquibook, VALID; at most 505
  MB resident (`/usr/bin/time -v`, `*.time`).
- `validate_seeds.py --estimate --jobs 4 --sample-seed 20261205` with
  GOMAXPROCS=2 at 15:40:55 UTC: 10 calibration cells passed, 3.5 to 4.1 s
  per cell, projecting 13.2 hours for all 10,000 seeds at 4 jobs
  (`estimate-jobs4.json`).

## 10,000 seeds

The pool is every seed with a published hash for all five scenarios,
10,001 seeds, without the canonical seed 23: 10,000 seeds in ascending
order, cut into 20 chunks of 500 (`all/chunks/NN.txt`). `all/night.sh` ran
them as `scripts/harness.sh seeds DIR OUT @all/chunks/NN.txt`, one chunk
per call, with ENGINES=matching-engine and JOBS=4, without nice; then
`scripts/harness.sh seed-audits` on the 100
seeds of `matching-engine-100.json`. The scripts were at a0f4e57; the
adapter was built from 88f5c94 with no uncommitted changes, SHA-256
9bac29ca3ec25ed3ac723d16892d369abd64edd5f6a7a38ff1898030601b6616, with GCC
16.2.0 (`all/versions.txt`).

**50,000 of 50,000 cells passed**, and the harness called all 50,000 runs
VALID. The state audits of the 100 seeds: **500 of 500 VALID**, each with
hash PASS and 192 state checks matching Liquibook.

- First run from 2026-12-05 16:14:22 UTC: chunks 01 to 15 passed by
  2026-12-06 04:01:15 UTC. Chunk 16 started then, and the job was stopped
  from outside when WSL restarted; the log has nothing after that start.
- Second run, the same script, from 2026-12-06 04:12:19 UTC: the harness
  skipped chunks 01 to 15, whose reports had passed with the same adapter,
  arguments and seed list (`.key`); chunk 16 ran again from its start;
  chunks 16 to 20 passed by 07:18:48 UTC; the audits ran from 07:18:48 to
  09:11:04 UTC, and the script exited 0.
- A chunk took a median of 45.7 minutes, from 37.2 to 51.1: chunks 01 to
  15 took 41.3 to 51.1 minutes, chunks 16 to 20 37.2 to 37.4. In the first
  run other jobs ran beside it at nice 19 (1-minute load 4.3 to 11.3 at
  the starts of chunks 02 to 15); in the second nothing else ran (2.0 to
  2.2 at the starts of chunks 17 to 20).

- `all/matching-engine-NN.json`, `.xml`, `.key`: validate_seeds' reports
  of each chunk and the harness's key for it.
- `all/cells.tsv.gz`: the 50,000 cells from those reports, one per row:
  seed, scenario, expected and computed hash, outcome, the harness's
  verdict, seconds (`gzip -n`).
- `seed-audits/matching-engine/SEED-SCENARIO.txt`: the harness's output of
  each audit; `key` holds the SHA-256 of the adapter, Liquibook's adapter
  and the harness that made them.
- `all/night.log`: what `night.sh` printed in both runs.

No seed failed, so `regression_seeds.txt` is unchanged.

## Limits

The state audit, which checks the book itself and not only its reports,
has run on the 100 seeds; the other 9,900 are checked by their hashes
alone (D054).
