# Pilot matrix on one laptop, over loopback

The pilot matrix of D050 with both sides on one laptop, in WSL2, at commit
dea1c10855e0b9ef947c4311522df4893ae693c6, from 2026-11-29 04:35:56 to
04:58:27 UTC (D053). The stop rule of D050 ended it after 2 of its 5 rounds:
all 16 OE1 runs failed the send lag rule, with a p99.9 of 87.3 to 636.0 µs
against the bound of 10 µs, so neither F nor R1 could reach 4 valid runs.
Both REST runs were valid. No configuration has the 4 valid runs of 5 that
D053 asks for before a figure is given, so docs/BENCHMARKS.md and the README
take no latency figure from this matrix; the tables below are the runs as
they came out.

## Results

G2 (`g2.json`):

| Condition | Status | Figures |
|---|---|---|
| 1. At least 4 of 5 runs valid in every configuration | fail | every OE1 configuration 0 of 2; REST-10k 2 of 2 |
| 2. R1 reply p99, largest over smallest, at most 2 | open | no valid R1 run |
| 3. R1 median reply p50 at most 100 µs over the floor's | fail | no valid R1 or F run; the gate counts a missing side as a fail once the matrix stops |

Every run, in µs (`runs.jsonl`). The main row is the Pong for F and the
reply for the others; T and REST also time the first trade push.

| Run | Configuration | Round | Valid | Send lag p99 | Send lag p99.9 | Main row p50 / p99 / p99.9 | Trade push p50 / p99 |
|---|---|---|---|---|---|---|---|
| 01 | F | 1 | no | 16.2 | 212.8 | 41.1 / 149.2 / 863.6 | |
| 02 | R1 | 1 | no | 35.2 | 636.0 | 48.8 / 361.7 / 2,278.8 | |
| 03 | R1-gogc-off | 1 | no | 26.5 | 204.0 | 48.8 / 291.2 / 1,059.5 | |
| 04 | R1-spin-pin | 1 | no | 32.8 | 163.2 | 151.6 / 3,432.3 / 5,870.9 | |
| 05 | R2 | 1 | no | 37.8 | 205.8 | 52.0 / 273.0 / 933.8 | |
| 06 | R3-10k | 1 | no | 26.4 | 100.6 | 49.6 / 271.3 / 640.0 | |
| 07 | R3-71k | 1 | no | 81.5 | 345.9 | 106.4 / 588.9 / 4,275.7 | |
| 08 | T-71k | 1 | no | 78.1 | 285.2 | 97.4 / 560.7 / 5,707.4 | 132.7 / 613.0 |
| 09 | REST-10k | 1 | yes | 356.1 | 1,132.8 | 225.3 / 749.3 / 1,990.8 | 231.3 / 767.2 |
| 10 | F | 2 | no | 14.8 | 87.9 | 41.2 / 142.0 / 483.1 | |
| 11 | R1 | 2 | no | 38.1 | 137.9 | 48.5 / 270.1 / 1,108.5 | |
| 12 | R1-gogc-off | 2 | no | 21.0 | 90.3 | 48.3 / 266.0 / 673.1 | |
| 13 | R1-spin-pin | 2 | no | 33.0 | 127.0 | 149.5 / 2,901.1 / 5,555.2 | |
| 14 | R2 | 2 | no | 20.8 | 87.3 | 51.6 / 263.3 / 559.5 | |
| 15 | R3-10k | 2 | no | 43.2 | 471.8 | 50.8 / 334.6 / 1,824.3 | |
| 16 | R3-71k | 2 | no | 74.4 | 143.8 | 104.6 / 468.8 / 3,620.7 | |
| 17 | T-71k | 2 | no | 75.6 | 182.2 | 97.3 / 521.9 / 4,314.8 | 131.9 / 563.5 |
| 18 | REST-10k | 2 | yes | 362.9 | 1,121.5 | 228.6 / 768.2 / 2,201.0 | 236.8 / 782.1 |

The REST mode records send lag but is not bound by it (D050). The
supervisor's own R1 run over loopback, before the matrix, was invalid on
the same rule: send lag p99.9 1,914.2 µs, reply p50 39.9 µs and p99 724.0
µs (`loopback.txt`). G2 did not pass, so the 15-minute R1 run did not run,
and no variant was judged: the adoption rule wants 4 valid runs of R1 and of
the variant.

### What the records show

- **The pacer.** loadgen's hiccup row gives, for each write, the longest time
  its pacing loop did not run since the previous write. In every OE1 run
  below 71,429/s its p90 was 12.0 to 17.1 µs: before one write in ten, the
  loop had been held for longer than the bound on send lag. At 71,429/s,
  with writes 14 µs apart, its p99 was 9.5 to 11.5 µs. The record does not
  show what held it.
- **The engine's threads** waited on a run queue for 0.9% to 2.1% of
  their run time in F, R1, R1-gogc-off, R2 and R3-10k, 2.8% to 3.9% at
  71,429/s, 6.7% and 7.4% in the spin-pin runs and 7.9% and 8.3% in the REST
  runs. Steal was 0 in every run, and no CPU quota was set.
- **The wake meter** on vCPU 3 woke at most 0.4 to 8.0 ms late in the second
  of each run with the largest p99 (`summary.txt`).
- **The spin pool** of `-oe-spin` held 3 cores on the engine's 4 vCPUs. The
  engine serves two symbols, so the market goroutines of BTC-USD and ETH-USD
  took vCPUs 0 and 1, the session's reader vCPU 2, and its writer found no
  free core and ran without spinning (`runs/04-R1-spin-pin-r1.engine.log`,
  `runs/13-R1-spin-pin-r2.engine.log`).
- **The host** (`host-runs.txt`, from `host-cpu.csv`): over each OE1 run in
  the default and gogc-off configurations, the 4 performance cores were
  68.9% to 76.6% busy and the 4 low-power cores 14.8% to 41.4%; in the
  spin-pin runs 91.0% and 91.3% against 50.1% and 50.3%. The performance
  cores ran at 135.7% to 177.9% of their nominal frequency, at 135.7% to
  141.4% in the runs at 71,429/s and in spin-pin, and the low-power cores at
  162.1% to 168.1%.
  Windows' own processes are in these figures too: before the slot, with
  WSL idle, Windows was 3.69% busy over 60 s (`precheck.txt`).

## Machine and method

| | |
|---|---|
| CPU | Intel Core Ultra 7 256V: 4 performance cores (logical processors 0 to 3, efficiency class 1) and 4 low-power cores (4 to 7, class 0), one thread each (`host-cores.txt`) |
| Host | Windows 11 Home 10.0.26300 (`host.txt`), on mains power, in the Balanced plan with the Best performance mode (`precheck.txt`, the two GUIDs) |
| Guest | WSL 3.0.5.0 with NAT networking, Ubuntu 24.04.5 (`host.txt`), Linux 6.18.58.1-microsoft-standard-WSL2, 8 vCPUs, clock source tsc (`env.txt`) |
| Engine side | `pairrun supervise` and its engines on vCPUs 0 to 3 (`engine-env.txt`) |
| Client side | `pairrun client` and loadgen on vCPUs 4 to 7, loadgen's pacer and reader spinning on vCPUs 6 and 7 (`env.txt`, `runs/*.txt`) |
| Clock read | 39.1 ns on the engine side, 36.9 ns on the client side, under the 100 ns of D050 |

`scripts/pair.sh local` ran the matrix from a copy of the commit, with no
PILOT_* override. Before it, the check of D053 passed at its first attempt
(`precheck.txt`, `precheck-cpu.csv`), and a shortened rehearsal ran and is
not published. The host record ran from 04:34:24 to 05:17:01 UTC, through the
matrix and the end-to-end sweep of [`laptop-e2e`](../laptop-e2e/README.md),
and was stopped by hand after the sweep. Which vCPU ran on which core is not
recorded: the host decides, and Windows reports only what each of its
processors did.

## Files

The files of the pilots (see [the first pilot's README](../pair-pilot-1/README.md)
and [the second's](../pair-pilot-2/README.md)), unmasked, as every address in
them is the loopback, and:

- `precheck.txt`, `precheck-cpu.csv`: the check before the slot.
- `precheck-first-slot.txt`: the check of an earlier slot, which failed three
  times on Windows' CPU, so that slot ran nothing.
- `host.txt`: the versions of Windows, WSL and the guest, read after the
  runs.
- `host-cores.txt`: each logical processor's core and efficiency class.
- `host-cpu.csv`: each second, each logical processor's busy share and its
  frequency as a share of nominal, and the machine's busy share, from
  Windows' "% Processor Time" and "% Processor Performance".
- `host-runs.txt`: their means over each run, warmup included, by
  efficiency class (`python scripts/hostcpu.py runs`).

`engine-env.txt` and `env.txt` both describe the same machine, each from its
own 4 vCPUs. The summary's "engine machine" and "client machine" are the
two sides of this one machine, and its counters of the machine (pressure,
steal) are the same machine's, read twice.

## Limits

One laptop in one slot, two rounds. The send lag rule is the one D050 set for
rented Pods. In the loopback runs of both pilots the send lag p99.9 was 9.3
and 2.1 µs, within the bound; here it was 1,914.2 µs, and these files do not
show why. No OE1 figure from this machine is a
claim, and no latency between two machines is claimed (D052).
