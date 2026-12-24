# End-to-end sweep on one laptop

The end-to-end sweep of D030 on the laptop of
[`laptop-matrix`](../laptop-matrix/README.md), in WSL2, at commit dea1c10,
from 2026-11-29 04:58:31 to 05:16:47 UTC (D053): `scripts/e2e.sh` at nine
rates from 10,000 to 71,429 requests/s, three runs each. All 27 runs were
valid. The p99 from a new order's due time to its first trade push was under
5 ms in all three runs up to 25,000/s. At 71,429/s, the SPEC's 50,000 orders
per second, it was 98.6, 105 and 138 ms, so the SPEC target is not met on
this machine.

## Results

Latency from order to trade push, in ms, of the run with the median p99 at
each rate, as in [docs/BENCHMARKS.md at v0.3.0](https://github.com/sHyanorn/matching-engine/blob/v0.3.0/docs/BENCHMARKS.md):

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

- **The SPEC target.** D053 calls it met only if the three runs at 71,429/s
  are valid with a p99 under 5 ms each; they are valid with 98.6 to 138 ms.
  The highest rate whose three runs all have a p99 under 5 ms is 25,000/s;
  at 30,000/s one run had 5.75 ms.
- **Where the p99 goes at high rates.** In the median run at 71,429/s the
  lag from a request's due time to its send had a p99 of 104 ms, nearly all
  of the 105 ms, while the median service time was 0.66 ms: each of the 64
  connections carries one request at a time (D030), so requests waited for a
  free one. The send lag p99 of the median run was 0.43 ms at 10,000/s and
  14.7 ms at 50,000/s.
- **The second run at 60,000/s** had a p99 of 216 ms against 33.6 and 33.8 ms
  in the other two, with a send lag p99 of 215 ms and a hiccup of up to
  14.5 ms. It met every validity rule.
- **Engine CPU per request** falls from 120 µs at 10,000/s to 53 µs at
  71,429/s.
- **The host** (`host-runs.txt`): the 4 performance cores were 67.0% to 67.3% busy
  at 10,000/s and 92.6% to 92.8% at 71,429/s, the 4 low-power cores 25.9% to
  32.7% and 79.8% to 80.6%. As the load rose, the performance cores' frequency
  fell from 147.5% to 148.2% of nominal at 10,000/s to 118.1% to 118.7% at
  71,429/s, and the low-power cores' from 165.8% to 168.0% to 141.8% to
  141.9%.

## Method

As [docs/BENCHMARKS.md at v0.3.0](https://github.com/sHyanorn/matching-engine/blob/v0.3.0/docs/BENCHMARKS.md)
describes for the first machine: a fresh engine on an
empty data directory for each run (fsync every 10 ms, one symbol), a 10 s
warmup and 30 s measured, 64 connections, and the validity rules of D030 and
D036. The engine and loadgen ran unpinned on the 8 vCPUs of the WSL2
machine described in [`laptop-matrix`](../laptop-matrix/README.md), from a
copy of the commit, right after the matrix in the same slot. `env.txt` names
the build, `runs.txt` the start and end of each run in UTC.

## Files

- `env.txt`, `runs.txt`.
- `rate-R-N.json` and `.txt`: loadgen's report of run N at R requests/s.
- `rate-R-N.metrics.txt`: the engine's `/metrics` at the end of the run, from
  which the engine CPU per request is its CPU seconds over its orders and
  cancels.
- `host-runs.txt`: the host record of `laptop-matrix/host-cpu.csv` averaged
  over each run (`python scripts/hostcpu.py runs`).

The engines' logs are not published, as in `e2e-review`: the repository
ignores `*.log`.

## Limits

One laptop in one slot. The engine and loadgen share the 8 vCPUs, the host
decides which physical core runs each of them, and Windows shares those
cores; the cores' frequency fell as the load rose. The figures come from a
different machine than the end-to-end table in [docs/BENCHMARKS.md at v0.3.0](https://github.com/sHyanorn/matching-engine/blob/v0.3.0/docs/BENCHMARKS.md), and these
files do not show which of the differences between the machines accounts for
the differences in the figures.
