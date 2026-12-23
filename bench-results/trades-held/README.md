# What the trades a symbol holds cost (D091)

`go test -run '^$' -bench TradesHeld -count 10 -benchtime 100ms ./internal/engine`, on 2026-12-23 on a shared 4 vCPU cloud VM (Intel Xeon 2.10 GHz, ext4, Go 1.27.5). All runs are in [`runs.txt`](runs.txt). The symbol has trades and no orders. Figures are medians of ten runs.

| Trades held | Snapshot | Build it, write it and fsync it | Restore it | Memory |
|---|---|---|---|---|
| 0 | 83 bytes | 0.3 ms | under 0.01 ms | 0 |
| 25,000 | 1.4 MB | 2.5 ms | 1.6 ms | 1.8 MB |
| 100,000 | 5.7 MB | 8.6 ms | 5.3 ms | 7.2 MB |
| 250,000 | 14.3 MB | 24 ms | 13 ms | 18 MB |
| 1,000,000 | 57 MB | 86 ms | 75 ms | 72 MB |

- **A trade takes 57 bytes in a snapshot and 72 in memory**, and both times grow in proportion.
- **The snapshotter does the first part, after each full segment of the log.** The symbol's own goroutine does none of it. A start does the second.
- **With segments of 64 MiB**, 100,000 trades add 9% to what a symbol writes, and 1,000,000 add 85%.
