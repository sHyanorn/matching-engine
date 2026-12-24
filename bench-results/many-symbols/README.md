# Speed with many symbols, and what holds it back

What v0.3.0 (1397d8c) does with 1 to 9,950 symbols, and how fast other ways to write its log are. The figures are for choosing between them. They come from a shared VM, with 1 to 6 runs of a case, and 20 to 64 of those that send one command at a time.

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

## What the figures leave out

- Everything but v0.3.0 is a stand-in that times the writes. It cannot be recovered from: snapshots, replay and the change of format are not in it.
- No run is long enough to fill a segment, so no snapshot is in any figure.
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
