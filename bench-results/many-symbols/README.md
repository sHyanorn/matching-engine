# Speed with many symbols, and what holds it back

What v0.3.0 (1397d8c) does with 1 to 9,950 symbols, how fast other ways to write its log are, and what the way taken does ([D110](#the-code-of-d110)). The figures are for choosing between them. They come from a shared VM, with 1 to 6 runs of a case, and 20 to 64 of those that send one command at a time.

- **The disk holds it back.** 1,000 symbols take 42,000 commands/s on ext4 and 580,000 in memory. The engine then uses 0.7 of 4 CPUs. Each symbol fsyncs a file of its own, 6 commands at a time, and the `write` of every other symbol waits for the file system's journal, 0.16 ms on average (`do_get_write_access` and `wait_transaction_locked` in the stacks of the waiting threads).
- **Answered commands stay off the disk for seconds.** At 9,950 symbols 1% of them reach it after 3.6 s or more, where the documents said about 10 ms: each symbol has a log of its own to fsync, and at most 32 fsync at once (D068).
- **One log for all symbols removes both.** With 16 goroutines writing it, 1,000 symbols take 631,000 commands/s and 9,950 take 523,000, about as many as in memory.
- **One symbol is as fast as before.** One command at a time, 24 pairs of runs: the median answer takes 1.005 times as long on ext4 and 1.014 in memory, the p99 0.99 and 1.005.

## Today

Medians on ext4, as fast as the answers allow, with up to 2,048 commands unanswered:

| Symbols | Commands/s | In memory | Commands per fsync | Answer p50 / p99, ms | Mean `write`, ms | fsyncs running | CPUs | Off disk p99, ms | Open files |
|---|---|---|---|---|---|---|---|---|---|
| 1 | 688,000 | 678,000 | 5,274 | 2.8 / 7.0 | 0.011 | 0.14 | 1.6 | 12 | 10 |
| 10 | 672,000 | 1,084,000 | 598 | 1.3 / 9.1 | 0.023 | 2.0 | 2.2 | 20 | 18 |
| 100 | 237,000 | 988,000 | 36 | 3.9 / 25 | 0.17 | 12 | 1.5 | 36 | 108 |
| 1,000 | 42,000 | 580,000 | 6.3 | 13 / 224 | 0.16 | 6.9 | 0.7 | 349 | 1,008 |
| 9,950 | 12,000 | 233,000 | 1.6 | 40 / 647 | 0.14 | 5.4 | 0.7 | 3,576 | 9,958 |

"Off disk" is the time from a command's `write` to the end of the fsync that covers it. "fsyncs running" is the time in fsync divided by the time of the run. At 20,000 commands/s over 1,000 symbols the median answer took 570 ms, and with one log 0.5 ms.

## Other ways to write the log

Commands/s and the p99 of the time off disk, on ext4:

| | 1,000 symbols | Off disk, ms | 9,950 symbols | Off disk, ms |
|---|---|---|---|---|
| v0.3.0 | 42,000 | 349 | 12,000 | 3,576 |
| An idle symbol waits 10 ms before its fsync | 70,000 | 374 | 20,000 | 2,045 |
| The same, with 4 fsyncs at once in place of 32 | 309,000 | 1,569 | 66,000 | 8,613 |
| `GOMAXPROCS=32` | 239,000 | 147 | 79,000 | 2,454 |
| One `syncfs` in place of the fsyncs | 426,000 | 180 | 254,000 | 1,094 |
| 16 goroutines, a log each | 397,000 | 24 | 310,000 | 29 |
| 4 goroutines, a log each | 534,000 | 21 | 422,000 | 26 |
| One log, a goroutine for each symbol | 504,000 | 14 | 277,000 | 32 |
| One log, 16 goroutines | 631,000 | 18 | 523,000 | 18 |

With an fsync before every answer (`-sync-interval=-1ns`):

| | 1 symbol | 1,000 symbols | 9,950 symbols |
|---|---|---|---|
| v0.3.0 | 227,000 | 17,000 | 28,000 |
| One log, 16 goroutines | 208,000 | 405,000 | 265,000 |

The 9% less at one symbol is to be looked at: the stand-in hands each fsync to another goroutine.

[`summary.md`](summary.md) has every case and column, [`runs.jsonl`](runs.jsonl) every run, and [`repository-benchmark.txt`](repository-benchmark.txt) one run each of the unchanged `BenchmarkEngineSymbols`: 790,000, 35,000 and 18,000 commands/s at 1, 1,000 and 3,000 symbols.

## All logs in rounds

Every 10 ms, once the round before is done, a few goroutines fsync each log written to since, and what is written meanwhile waits for the next round ([`rounds.diff`](rounds.diff)). Logs, format and recovery stay as they are. "Written ahead" has the system start to write all files of a round (`sync_file_range`) before the first fsync.

Medians on ext4, 2026-12-24, in turns with v0.3.0. 5 rounds chose the number of fsyncs at once ([`rounds-choose.jsonl`](rounds-choose.jsonl)) and 5 more gave these figures, 10 with one symbol ([`rounds-judge.jsonl`](rounds-judge.jsonl), [`rounds.md`](rounds.md)):

| Symbols, load | | v0.3.0 | 4 at once | 4, written ahead | 32, written ahead |
|---|---|---|---|---|---|
| 1, full | commands/s | 863,000 | | | 860,000 |
| 1, 20,000/s | answer p50 / p99, ms | 0.46 / 1.15 | | | 0.45 / 1.15 |
| 100, full | commands/s | 310,000 | 651,000 | 654,000 | 570,000 |
| | off disk p99, ms | 32 | 128 | 112 | 42 |
| 100, 20,000/s | answer p50 / p99, ms | 0.21 / 2.2 | 0.88 / 6.1 | 0.59 / 3.0 | 0.62 / 3.2 |
| | off disk p99, ms | 11.1 | 11.4 | 11.9 | 11.7 |
| 1,000, full | commands/s | 90,000 | 475,000 | 466,000 | 353,000 |
| | off disk p99, ms | 268 | 1,660 | 1,740 | 320 |
| 1,000, 20,000/s | answer p50 / p99, ms | 86 / 227 | 0.41 / 4.6 | 0.79 / 3.9 | 0.86 / 4.1 |
| | off disk p99, ms | 96 | 19 | 14 | 14 |
| 1,000, 20,000/s by Zipf | answer p50 / p99, ms | 0.90 / 15 | 0.92 / 6.1 | 0.58 / 2.8 | 0.62 / 3.1 |
| 9,950, full | commands/s | 10,000 | 201,000 | 202,000 | 165,000 |
| | off disk p99, ms | 433 | 1,440 | 1,450 | 1,560 |
| 9,950, 20,000/s | commands/s | 11,000 | 20,000 | 20,000 | 20,000 |
| | answer p50 / p99, ms | 2,461 / 3,898 | 0.48 / 6.2 | 0.93 / 7.2 | 0.99 / 8.1 |
| | off disk p99, ms | 414 | 147 | 47 | 29 |

- With 1,000 symbols and more it takes 4 to 19 times as many commands. At 20,000/s, symbols drawn uniformly, the median answer takes 1 ms or less where it took 86 ms and more.
- At full load a command stays off the disk no shorter than before.
- With 100 symbols at 20,000/s an answer takes longer, 0.62 ms in the median against 0.21.

With one symbol every variant is the same, as one log is fsynced by one goroutine.

v0.3.0 varies from run to run at 1,000 symbols and full load: the medians of its two sets of 5 rounds were 27,000 and 90,000 commands/s.

Between 100 and 1,000 symbols, medians of 5 rounds ([`rounds-threshold.jsonl`](rounds-threshold.jsonl)), v0.3.0 first and then rounds of 32, written ahead:

| Symbols | 20,000/s: answer p50, ms | p99, ms | off disk p99, ms | By Zipf: answer p50, ms | p99, ms | Full load: commands/s |
|---|---|---|---|---|---|---|
| 200 | 17 / 0.72 | 48 / 3.7 | 19 / 13 | 0.28 / 0.57 | 5.5 / 2.7 | 137,000 / 463,000 |
| 300 | 30 / 0.76 | 73 / 3.9 | 25 / 13 | 0.39 / 0.58 | 7.2 / 2.8 | 81,000 / 416,000 |
| 500 | 50 / 0.82 | 101 / 4.0 | 36 / 14 | 0.56 / 0.59 | 9.2 / 2.8 | 156,000 / 393,000 |

Rounds are the better way from 200 symbols on, which sets the threshold of D110 at 100.

## The code of D110

Up to 100 symbols each log is fsynced on its own as in v0.3.0, above that all logs in rounds of 32, written ahead. Medians of all rounds in turns with v0.3.0, v0.3.0 first, 20 with 1 and 100 symbols and 5 with more ([`d110.jsonl`](d110.jsonl), [`d110.md`](d110.md)):

| Symbols, load | Commands/s | Answer p50, ms | Answer p99, ms | Off disk p99, ms |
|---|---|---|---|---|
| 1, full | 934,000 / 931,000 | 2.1 / 2.0 | 4.5 / 4.4 | 11.4 / 11.9 |
| 1, 20,000/s | | 0.46 / 0.46 | 1.15 / 1.15 | 11.8 / 11.8 |
| 100, full | 394,000 / 324,000 | 2.5 / 2.8 | 16 / 17 | 27 / 25 |
| 100, 20,000/s | | 0.35 / 0.32 | 3.1 / 3.2 | 10.9 / 11.0 |
| 100, 20,000/s by Zipf | | 0.24 / 0.23 | 2.2 / 2.2 | 10.8 / 10.9 |
| 1,000, full | 34,000 / 375,000 | 17 / 2.4 | 179 / 23 | 204 / 322 |
| 1,000, 20,000/s | 19,600 / 20,000 | 79 / 0.79 | 187 / 3.6 | 82 / 13 |
| 1,000, 20,000/s by Zipf | | 0.33 / 0.59 | 10.7 / 2.6 | 10.6 / 12.0 |
| 9,950, full | 11,000 / 188,000 | 58 / 1.5 | 520 / 75 | 408 / 1,420 |
| 9,950, 20,000/s | 11,000 / 20,000 | 2,080 / 0.97 | 4,030 / 8.2 | 371 / 27 |
| 9,950, 20,000/s by Zipf | 19,900 / 20,000 | 27 / 0.66 | 69 / 4.4 | 26 / 15 |

- **1 symbol keeps the bar set before,** 98% of the commands/s of v0.3.0: 99.7% over 20 rounds. The first 5 gave 96.9%.
- **With 100 these runs can tell no difference.** Runs at full load fall into a slow state, about 270,000 commands/s, or a fast one, about 450,000, in both versions. Over 60 pairs, 40 of them in [`d110-100.jsonl`](d110-100.jsonl), the ratio of the medians is 0.82, that of the means 0.96, and the code of D110 was the faster in 31.
- **On [a second machine](second-machine.md) with a slower disk** it takes 6.3 times the commands of v0.3.1 at 1,000 symbols and 14 times at 9,950.

**Power cuts** (`scripts/power-cut.sh`, [`power-cuts.txt`](power-cuts.txt)): age of the oldest answered command that was gone, median and most.

| | Cuts | v0.3.0 | D110 |
|---|---|---|---|
| 1,000 symbols, 20,000/s | 20 | 153 / 400 ms | 5.6 / 9.7 ms |
| 9,950 symbols, 20,000/s | 5 | 329 / 948 ms | 6.2 / 9.3 ms |
| 1,000 symbols, full load | 5 | 255 / 463 ms | 226 / 289 ms |
| 1,000 symbols, 20,000/s, XFS | 5 | 54 / 85 ms | 8.4 / 13 ms |
| 1,000 symbols, 20,000/s, `dd` rewriting 3 GB beside it | 10 | 230 / 560 ms | 214 / 295 ms |

At full load D110 loses more commands in one cut, 37,000 in the median against 146, as it answers 21 times as many. A cut stops the kernel's writes. What a disk loses from a cache of its own is not tested.

**Elsewhere** ([`d110-other.jsonl`](d110-other.jsonl), medians, v0.3.0 first):

| | Commands/s at full load | Answer p99 at 20,000/s, ms | Off disk p99 at 20,000/s, ms |
|---|---|---|---|
| 1 symbol, `dd` rewriting 2 GB beside it | 285,000 / 332,000 | 164 / 176 | 450 / 403 |
| 1,000 symbols, the same | 190,000 / 238,000 | 67 / 45 | 529 / 575 |
| 1,000 symbols, XFS | 26,000 / 381,000 | 137 / 5.0 | 66 / 14 |
| 1,000 symbols, overlayfs | 34,000 / 366,000 | 178 / 11 | 86 / 17 |
| 1,000 symbols, tmpfs | 721,000 / 764,000 | 1.4 / 1.2 | 9.7 / 10.8 |

**Ten minutes at full load** with 1,000 symbols and an fsync every 10 ms ([`soak.txt`](soak.txt)): 182 million commands, 303,000/s, with an answer p99 of 22 to 31 ms in each 20 s and none failed. Every symbol sealed segments and took snapshots, the heap stayed between 5 and 9 GiB, and a restart took 11 s and found the same trades.

## What the figures leave out

- Everything but v0.3.0 and the code of D110 is a stand-in that times the writes. It cannot be recovered from: snapshots, replay and the change of format are not in it. The stand-in for rounds can be recovered from, but a symbol takes up a failed fsync only with its next command.
- No run but the one of ten minutes is long enough to fill a segment, so no snapshot is in the other figures.
- The disk is a loop device on a VM. No figure comes from a disk of a venue's machine.

## How it was measured

`TestProbe` sends the commands of `BenchmarkEngineSymbols` (D069): 1,048,576 of the SPEC §9 flow, a symbol drawn uniformly for each (or by Zipf), from two senders. Every run is a process of its own, one after another.

Intel Xeon 2.10 GHz (KVM), 4 vCPUs, 15 GB, Linux 6.18.44, Go 1.27.5, on 2026-12-23, a cloud container with nothing else running in it. 9,950 symbols stand for 10,000, for which v0.3.0 needs 20,092 open files: the container allows 20,000.

| Name | Directory on | One fsync of 64 bytes, median ([`fsync.go.txt`](fsync.go.txt)) |
|---|---|---|
| ext4 | ext4 with a journal of 1 GiB and flushes, on a loop device over the VM's disk with direct I/O | 0.60 ms |
| nojournal | the VM's own disk: ext4 without a journal, mounted `nobarrier` | 0.09 ms |
| tmpfs | memory, where an fsync does nothing: the engine alone | 0 |

The VM's own disk writes no journal and flushes no cache at an fsync, so it flatters the engine: 160,000 commands/s at 1,000 symbols.

| In `summary.md` | What it is |
|---|---|
| own | v0.3.0, with a goroutine, a queue and a log for each symbol |
| delayed, N places | [`delay.diff`](delay.diff), and N in place of the 32 fsyncs at once |
| one log | All symbols write to one file, with one fsync every 10 ms. Records that come while a `write` runs go together in the next one |
| N goroutines | [`shards.diff`](shards.diff): goroutine i mod N handles symbol i, with one queue and one log for its symbols |
| on a beat | [`beat.diff`](beat.diff): the same, and all logs fsync at the same moments |

```bash
git worktree add ../me-probe 1397d8c        # and one more for each .diff, with git apply
cd bench-results/many-symbols
for f in probe_internal probe_linux probe; do cp ${f}_test.go.txt ../../../me-probe/internal/engine/${f}_test.go; done
(cd ../../../me-probe && go test -c -o "$BINDIR/probe" ./internal/engine)   # delay, shards and beat likewise
EXT4=... NOJOURNAL=... TMPFS=... bash cases.sh saturated > cases.txt
bash run.sh "$BINDIR" runs.jsonl cases.txt 3
python3 summary.py runs.jsonl
```

[`rounds.py`](rounds.py) runs the cases of the rounds, with the test binaries `probe` and `round` in `$BIN` and a directory on the ext4 in `$DIR`. At 9,950 symbols and full load they send 262,144 commands.

For the code of D110 apply [`probe-d110.diff`](probe-d110.diff) to [`probe_internal_test.go.txt`](probe_internal_test.go.txt) with `patch -p1`, and leave out `ways_test.go`, which runs every test twice. A run with shared rounds then ends in a panic if no write was started ahead. [`soak_test.go.txt`](soak_test.go.txt) is the run of ten minutes.

### Was every write started ahead?

Yes, in every figure given here for the code of D110 on ext4. The probe stands between the engine and its files, and the engine starts no write ahead for a file that lacks a method it asks for. It says nothing of it. The runs in `d110.jsonl` and `d110-other.jsonl` are older than commit 7111ce9: until then the engine asked for `Fd()` alone, which the probe had. Since then it asks for `Name()` too, which an earlier description of the probe left out. Built that way it measures shared rounds without `sync_file_range`. `probe-d110.diff` adds the method.

The runs show it. At 20,000 commands/s with more than 100 symbols the median fsync of a run took 0.05 to 0.06 ms in all 20 of `d110.jsonl` and in all 100 written ahead of `rounds-choose.jsonl` and `rounds-judge.jsonl`, and 0.15 to 0.35 ms in the 80 that were not. `d110-100.jsonl` has 100 symbols only, where no write is started ahead.

[`syncfs.md`](syncfs.md) says why one `syncfs` for all logs was turned down.
