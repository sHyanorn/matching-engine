# The same on a second machine

With 1,000 symbols the code of D110 takes 6.3 times as many commands at full load as v0.3.1, and with 9,950 it takes 14 times as many. With 100, where each log is fsynced on its own, shared rounds would take 2.4 times as many on this machine.

A second reader measured it on a cloud container of their own with 4 vCPUs and a slower disk, in 31 rounds: 961 runs, none of which failed. It compares v0.3.1 with commit bb14e28, whose logs reach the disk as those of v0.4.0 do. The figures of the first machine are those of [the README](README.md#the-code-of-d110).

**The raw runs are not in this repository.** The tables here are all there is of them.

## At full load

Commands/s, with the median and the p99 of the answers in ms:

| Symbols | v0.3.0, first machine | v0.3.1, second | D110, first machine | D110, second | D110 / v0.3.1 on the second |
|---|---|---|---|---|---|
| 1 | 934,000; 2.1 / 4.5 | 730,000; 2.5 / 5.9 | 931,000; 2.0 / 4.4 | 734,000; 2.5 / 5.9 | 1.01 (0.98 to 1.06) |
| 100 | 394,000; 2.5 / 16 | 178,000; 5.0 / 31 | 324,000; 2.8 / 17 | 195,000; 4.2 / 29 | 1.10 (0.90 to 1.31) |
| 101 | not measured | 189,000; 4.7 / 30 | not measured | 461,000; 2.2 / 15 | 2.44 (2.07 to 2.63) |
| 1,000 | 34,000; 17 / 179 | 45,000; 6.5 / 226 | 375,000; 2.4 / 23 | 288,000; 3.2 / 28 | 6.33 (3.96 to 7.79) |
| 9,950 | 11,000; 58 / 520 | 10,000; 50 / 695 | 188,000; 1.5 / 75 | 147,000; 2.3 / 95 | 14.0 (11.6 to 15.2) |

With 100 symbols v0.3.1 too reaches only 45% of what v0.3.0 did on the first machine. The machine is slower there, whichever the version.

## At 20,000 commands/s

The median and the p99 of the answers in ms, and the ratio of the p99:

| Symbols | v0.3.0, first machine | v0.3.1, second | D110, first machine | D110, second | p99 of D110 / v0.3.1 on the second |
|---|---|---|---|---|---|
| 1 | 0.46 / 1.15 | 0.41 / 1.2 | 0.46 / 1.15 | 0.40 / 1.2 | 0.99 (0.98 to 1.00) |
| 100 | 0.35 / 3.1 | 1.1 / 24 | 0.32 / 3.2 | 0.65 / 15 | 0.64 (0.52 to 0.88) |
| 101 | not measured | 1.2 / 24 | not measured | 0.64 / 3.9 | 0.16 (0.14 to 0.19) |
| 1,000 | 79 / 187 | 407 / 937 | 0.79 / 3.6 | 1.1 / 5.4 | 0.006 (0.005 to 0.010) |
| 9,950 | 2,080 / 4,030 | 3,116 / 5,739 | 0.97 / 8.2 | 1.2 / 11 | 0.002 (0.002 to 0.002) |
| 100, by Zipf | 0.24 / 2.2 | 0.40 / 10 | 0.23 / 2.2 | 0.36 / 6.6 | 0.65 (0.48 to 1.01) |
| 101, by Zipf | not measured | 0.42 / 9.2 | not measured | 0.54 / 2.7 | 0.29 (0.22 to 0.37) |
| 1,000, by Zipf | 0.33 / 10.7 | 22 / 85 | 0.59 / 2.6 | 0.65 / 3.6 | 0.043 (0.039 to 0.050) |
| 9,950, by Zipf | 27 / 69 | 258 / 956 | 0.66 / 4.4 | 0.79 / 6.2 | 0.006 (0.005 to 0.014) |

## 100 symbols, each way

The same commit built once more with a threshold of 99 in place of 100 (`maxOwnRounds`), so that 100 symbols share their rounds. Both builds ran in the same rounds:

| | Each log on its own, as released | Shared rounds | Ratio |
|---|---|---|---|
| Full load, commands/s | 195,000 | 468,000 | 2.40 (2.01 to 2.64) |
| Full load, answer p50, ms | 4.2 | 2.2 | 0.54 (0.47 to 0.65) |
| Full load, answer p99, ms | 29 | 15 | 0.51 (0.47 to 0.55) |
| Full load, off disk p99, ms | 35 | 48 | 1.39 (1.18 to 1.58) |
| 20,000/s, answer p50, ms | 0.65 | 0.64 | 0.99 (0.89 to 1.24) |
| 20,000/s, answer p99, ms | 15 | 4.0 | 0.26 (0.22 to 0.40) |
| 20,000/s by Zipf, answer p50, ms | 0.36 | 0.54 | 1.51 (1.41 to 1.67) |
| 20,000/s by Zipf, answer p99, ms | 6.6 | 2.7 | 0.42 (0.35 to 0.50) |

At full load shared rounds took more commands in each of the 31 rounds. Fewer than 100 symbols were not measured, so this does not say where the threshold would be best on such a disk. [D110](../../docs/DECISIONS.md) says why it stays at 100.

## Off the disk

The time within which 99% of the commands were on disk with the code of D110, in ms: the median run and, in brackets, the worst one.

| Symbols | 20,000/s, first machine | 20,000/s, second | Full load, first machine | Full load, second |
|---|---|---|---|---|
| 1 | 12 (57) | 12 (161) | 12 (196) | 13 (16) |
| 100 | 11 (169) | 13 (85) | 25 (69) | 35 (64) |
| 101 | not measured | 12 (248) | not measured | 49 (106) |
| 1,000 | 13 (14) | 17 (212) | 322 (332) | 390 (490) |
| 9,950 | 27 (34) | 51 (100) | 1,400 (1,500) | 1,823 (2,029) |

With 1,000 symbols at 20,000/s two of the 31 runs took over 100 ms. The first machine had 5 runs there, so its worst is no bound.

## How it was measured

- **The way to sum up was set before the first round.** A figure is the median over the rounds and a ratio is that of two medians. The range after a ratio is its 95% interval, from drawing whole rounds anew.
- **The runs are those of `TestProbe`,** as in [the README](README.md#how-it-was-measured), with one difference. `probeFile` in [`probe_internal_test.go.txt`](probe_internal_test.go.txt) got a method `Name()`, as `startWrites` leaves out a file without one, and then no `sync_file_range` runs. [`probe-d110.diff`](probe-d110.diff) adds the same method. [The README](README.md#was-every-write-started-ahead) says why the published runs did not need it.
- **v0.3.1 stands for v0.3.0 here.** The two versions were not compared with each other.
- **A small difference would not show.** With 100 symbols the interval against v0.3.1 is 0.90 to 1.31. What reading the log back after a failed write costs ([D122](../../docs/DECISIONS.md)) was not measured on its own.
