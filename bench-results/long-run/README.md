# Twelve hours of trading with kills

Neither 0.5.0 nor 0.7.0 lost an order, a trade or a fill in 12 hours with 64 and 69 kills, and neither placed or traded one twice.

One cloud VM with 4 vCPUs and 16 GB ran both side by side on 2027-01-01: 0.5.0 of commit 04f61c1, and 0.7.0 before its release, of ad5d798. Each had 300 accounts on 20 symbols and about 300 requests/s over HTTP, of which about 205 were new orders. 300 account streams, 3 public clients and an operator loop for each symbol followed. Some clients read slowly and some often broke off. After each restart and every 10 minutes the program compared every open order, trade and fill with a book of its own, which knows only the answers and the streams.

| | 0.5.0 | 0.7.0 |
|---|---|---|
| Hours | 12.03 | 12.18 |
| Orders / trades | 8.96 / 5.51 million | 9.25 / 5.82 million |
| `kill -9` | 64 | 69 |
| of these aimed at a snapshot / within 1 s of a start | 10 / 18 | 9 / 20 |
| SIGTERM / starts | 8 / 82 | 8 / 87 |
| Backups restored and compared | 12 | 12 |
| Process memory: after hour 1, highest, last hour | 0.8, 3.1, 1.2 to 1.7 GiB | 0.8, 2.9, 1.3 to 1.7 GiB |
| Data directory: after hour 1, highest, at the end | 143, 788, 436 MB | 140, 848, 461 MB |
| p50 / p99 / p99.9, first hour | 0.48 / 0.97 / 2.7 ms | 0.46 / 0.96 / 2.8 ms |
| Same, last hour | 0.92 / 10.6 / 27 ms | 0.92 / 9.6 / 26 ms |
| Longest start | 23.6 s | 23.0 s |

Memory, disk and latency are of the rows of `soak-0.5.0.csv` and `soak-0.7.0.csv`, one for each 10 minutes. A latency is the mean of its rows.

- **Memory.** The process took 1.3 times the sum of [the memory table](../../docs/REFERENCE.md#memory-and-open-files) after the first hour and 1.7 to 2.1 times after ten hours. After hour 10 `-client-id-retention=2h` was set. Memory and disk fell by about half, and the process took 1.5 to 2.9 times the sum, which had become small.
- **Snapshots.** A half-written file was left by 9 of the 10 kills aimed at one with 0.5.0, and by 7 of the 9 with 0.7.0.
- **Latency.** The machine was restarted after 1.9 hours and was slower from then on: starts on nearly the same data went from 1.9 to 5.5 s. The last hour shows that too, so it does not say what ten hours of trading cost.
- **Upgrade.** 0.7.0 opened two copies of the directory of 0.5.0, from hours 10.2 and 12.0. Both matched, also after 7 more minutes of trading with one and two kills. 0.5.0 refused the upgraded data (`snapshot version 5, this engine reads 1 to 4`) and left the files as they were.
- **Planted faults.** All four kinds were seen with both versions: a dropped answer, a changed trade, a changed trade on a stream and a cut log.
- **The program itself was wrong twice,** both times on 0.5.0. It compared before a stream had told the cancels of a restart, and it put two commands without a told place in the wrong order. Both were mended, and the same commands then matched. The book at the moment of the second stop was not kept, so the timestamps alone explain that one.

Not tried: power cuts, a full or broken disk, OE1, halts, `reload-keys`, Docker and nginx, the default retention for more than a day, higher rates for hours, and a kill while a cancel on disconnect is under way.

## Run it again

The program needs Linux, as it reads `/proc` and uses inotify, and the `engine` binaries of the versions. All traffic stays on 127.0.0.1.

```bash
go build -o soak .
export WORK=$PWD/work SOAK=$PWD/soak
mkdir -p "$WORK"

# A test of a minute, with a kill every 7 to 14 s:
./soak -dir "$WORK/short" -bin /path/to/0.5.0/engine -ver 050 -port 20000 -piece 75s \
  -check 9 -stat 20 -killmin 7 -killmax 14 -backup 40 -codscale 0.02 -phase "-segment-size=262144"

# The same with a planted fault. It must end with code 3:
#   -fault answer | trade | stream | log

# The long run, in pieces. Each goes on from the last, also after one that was cut:
ENGINE=/path/to/0.5.0/engine ./piece.sh 050 20000 -seed 50 -piece 100m
ENGINE=/path/to/0.7.0/engine ./piece.sh 070 22000 -seed 70 -piece 100m

# 0.7.0 on a copy of the directory that 0.5.0 left, once its last piece has ended:
OLD=/path/to/0.5.0/engine NEW=/path/to/0.7.0/engine \
  ./upgrade.sh "$WORK/night050" "$WORK/up" 26000 -piece 7m -killmin 90 -killmax 150 -check 120
```

- **Ports.** A run takes `-port` and the three after it.
- **Versions.** `-ver` is `050` or `070`. Only `070` sends stop orders.
- **The seed** draws the times of the kills, together with the clock. The orders are random in every run, so a run cannot be repeated exactly. `journal/` holds every request and answer of the last 60 comparisons.
- **Engine flags** follow the hours run: `-segment-size=2097152` to hour 8, the defaults to hour 10, then `-segment-size=2097152 -client-id-retention=2h`. `-phase` sets fixed ones.
- **On a difference** it writes `DIFF.txt`, kills the engine, keeps all files and ends with code 3. It does not start again on that directory. `around.py` shows what the answers say about a place in the log.
- **Files in the directory:** `out.txt` (the log of `piece.sh`), `stats.jsonl` (samples, starts, stops, comparisons), `engine.log`, `data/`, `backup/`.
