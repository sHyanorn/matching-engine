# What the stream of an account's own orders and fills costs

One line of [D134](../../docs/DECISIONS.md) failed. With 1,000 streams open
and requests offered as fast as the engine takes them over HTTP, it answers
0.787 of what it did before. The line is 0.90. The other three held. The cause
is being looked for.

- Before: f0b6a6c, the last commit without the stream. Now: 667e4bd.
- Machine: a cloud container with 4 CPUs (Intel Xeon @ 2.10GHz, ext4). The
  engine, loadgen and the clients of the streams share them. `env.txt` beside
  the runs has the details.
- Command: `bench-results/account-stream/run.sh OUT`, then
  `python3 bench-results/account-stream/summary.py OUT`. It takes about 80
  minutes.
- All runs are from 2026-12-27. No run stopped with an error. An earlier
  attempt was stopped in its fourth round, as the code changed. Its files were
  deleted unread.

## The runs of 667e4bd

| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |
|---|---|---|---|---|---|---|---|---|
| Commands/s without HTTP | 0 | 684,540 | 666,812 | 0.989 | 0.894 | 1.045 | 20 | 0.98: held |
| Commands/s without HTTP | 1,000 | 684,540 | 645,902 | 0.955 | 0.886 | 1.051 | 20 | 0.90: held |
| Requests/s | 0 | 24,658 | 25,145 | 1.007 | 0.640 | 1.169 | 20 | 0.98: held |
| Requests/s | 1,000 | 24,658 | 20,276 | 0.787 | 0.547 | 0.938 | 20 | 0.90: FAILED |
| p50 of order to trade push, µs | 0 | 292 | 291 | 0.988 | 0.886 | 1.213 | 20 | none |
| p50 of order to trade push, µs | 1,000 | 292 | 353 | 1.158 | 1.075 | 1.354 | 20 | none |
| p99 of order to trade push, µs | 0 | 2,031 | 2,029 | 0.990 | 0.696 | 1.879 | 20 | none |
| p99 of order to trade push, µs | 1,000 | 2,031 | 3,962 | 1.828 | 1.307 | 2.992 | 20 | none |

Before and Now are medians over the rounds. A ratio is that of a run to the
run of f0b6a6c in the same round. The files are in [`667e4bd`](667e4bd).

## Memory and snapshots

- `trades-held.txt`: `go test -run '^$' -bench BenchmarkTradesHeld -count 10 ./internal/engine`
- `account-held.txt`: `go test -run '^$' -bench BenchmarkAccountHeld -benchtime 3x -count 3 ./internal/engine`
