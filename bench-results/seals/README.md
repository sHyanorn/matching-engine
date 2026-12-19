# Seal times and first starts (D072)

`bash bench-results/seals/run.sh`, from a clone of this repository with its history, builds the test binary of `./internal/engine` at each commit and runs `BenchmarkEngineSymbols` with a uniform flow, one pass per process (`-test.benchtime 1x`), the two commits of a case in turns, the first of each round moving on by one. [`runs.txt`](runs.txt) holds every run: its case, commit, start and the load averages before and after it, then the benchmark's line.

- **Seals.** e618c6e, whose seal waits for the helper's fsyncs, then fsyncs the segment, creates the next one and fsyncs the directory on the symbol's goroutine, against 7fd23d1, whose fsync helper creates the next segment ahead: 1 symbol with segments of 2^14 records (`-segment-size 802816`), 5 rounds, and 10,000 symbols with segments of 32 records (`-segment-size 1568`), 3 rounds. A seal's time is how long it held its symbol's goroutine.
- **Start.** A brand-new data directory of 10,000 symbols with the default segments, 3 rounds: 6edb26b, the commit before segments, against 7fd23d1. The start is the time New took.

Intel Xeon 2.30 GHz (KVM), 4 vCPUs, Linux 6.18.44-fc-v3140, Go 1.27.5, from 2026-12-19T21:34:07Z to 22:02:13Z, in a shared cloud container. The load column is the 1-minute load average.

At the median a seal held its goroutine 0.013 to 0.017 ms, against 2.9 to 8.2 ms, on 1 symbol, and 0.007 to 0.010 ms, against 2.8 to 6.3 s, on 10,000 symbols, where the most was 0.22 to 1.4 s, against 11.5 to 17.8 s. On 10,000 symbols the 32 fsync places were all busy, and a segment whose next was not ready grew until it was: 13,443 to 20,311 seals, against 28,334 to 28,340. The brand-new data directory took 4.2 to 4.9 s to start, against 4.2 to 5.1 s.

## Seals, 1 symbol

With 63 seals a run, its 99th percentile is its most.

| run | commit | began (UTC) | load before / after | seal p50 ms | seal p99 ms | seal max ms | seals | cmds/s |
|---|---|---|---|---|---|---|---|---|
| 1 | e618c6e | 21:34:07 | 19.12 / 19.03 | 5.137 | 29.67 | 29.67 | 63.00 | 196631 |
| 2 | 7fd23d1 | 21:34:14 | 19.03 / 20.41 | 0.01709 | 8.518 | 8.518 | 63.00 | 145025 |
| 3 | 7fd23d1 | 21:34:24 | 20.41 / 23.41 | 0.01472 | 0.1398 | 0.1398 | 62.00 | 141852 |
| 4 | e618c6e | 21:34:34 | 23.41 / 24.66 | 8.162 | 53.91 | 53.91 | 63.00 | 123483 |
| 5 | e618c6e | 21:34:44 | 24.66 / 24.53 | 2.941 | 38.80 | 38.80 | 63.00 | 167576 |
| 6 | 7fd23d1 | 21:34:53 | 24.53 / 23.39 | 0.01338 | 0.2121 | 0.2121 | 63.00 | 181151 |
| 7 | 7fd23d1 | 21:35:01 | 23.39 / 24.34 | 0.01275 | 1.720 | 1.720 | 63.00 | 133581 |
| 8 | e618c6e | 21:35:11 | 24.34 / 23.97 | 4.877 | 165.9 | 165.9 | 63.00 | 132062 |
| 9 | e618c6e | 21:35:21 | 23.97 / 22.94 | 3.542 | 30.93 | 30.93 | 63.00 | 260482 |
| 10 | 7fd23d1 | 21:35:26 | 22.94 / 22.38 | 0.01495 | 18.45 | 18.45 | 63.00 | 204541 |

## Seals, 10,000 symbols

| run | commit | began (UTC) | load before / after | seal p50 ms | seal p99 ms | seal max ms | seals | cmds/s |
|---|---|---|---|---|---|---|---|---|
| 1 | e618c6e | 21:35:33 | 22.38 / 23.01 | 4354 | 9237 | 11523 | 28340 | 7991 |
| 2 | 7fd23d1 | 21:38:18 | 23.01 / 27.78 | 0.009754 | 0.05784 | 1398 | 13624 | 9728 |
| 3 | 7fd23d1 | 21:40:32 | 27.78 / 22.49 | 0.006836 | 0.04494 | 224.7 | 20311 | 21049 |
| 4 | e618c6e | 21:41:33 | 22.49 / 28.53 | 2761 | 10306 | 12135 | 28334 | 9949 |
| 5 | e618c6e | 21:43:49 | 28.53 / 33.31 | 6329 | 14823 | 17780 | 28334 | 5698 |
| 6 | 7fd23d1 | 21:47:26 | 33.31 / 43.36 | 0.007970 | 0.04794 | 445.8 | 13443 | 9381 |

## Start of a brand-new data directory, 10,000 symbols

| run | commit | began (UTC) | load before / after | start s |
|---|---|---|---|---|
| 1 | 6edb26b | 21:49:46 | 43.36 / 47.08 | 4.163 |
| 2 | 7fd23d1 | 21:52:12 | 47.08 / 37.11 | 4.876 |
| 3 | 7fd23d1 | 21:54:55 | 37.11 / 24.40 | 4.232 |
| 4 | 6edb26b | 21:57:05 | 24.40 / 22.59 | 4.773 |
| 5 | 6edb26b | 21:59:02 | 22.59 / 23.74 | 5.068 |
| 6 | 7fd23d1 | 22:00:25 | 23.74 / 28.87 | 4.774 |
