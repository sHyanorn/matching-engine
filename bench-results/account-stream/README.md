# What the stream of an account's own orders and fills costs

One line of [D134](../../docs/DECISIONS.md) failed. With 1,000 streams open
and requests offered as fast as the engine takes them over HTTP, it answers
0.870 of what it did before. The line is 0.90. The other three held. With no
stream open the ratios are 0.999 over HTTP and 0.988 without it.

- Before: f0b6a6c, the last commit without the stream. Now: ce28b1f.
- Machine: a cloud container with 4 CPUs (Intel Xeon @ 2.10GHz, ext4). The
  engine, loadgen and the clients of the streams share them. `env.txt` beside
  the runs has the details.
- Command: `bench-results/account-stream/run.sh OUT`, then
  `python3 bench-results/account-stream/summary.py OUT`. It takes about 80
  minutes.
- All runs are from 2026-12-27. No run stopped with an error.

## The runs of ce28b1f

| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |
|---|---|---|---|---|---|---|---|---|
| Commands/s without HTTP | 0 | 863,224 | 856,662 | 0.988 | 0.925 | 1.067 | 20 | 0.98: held |
| Commands/s without HTTP | 1,000 | 863,224 | 840,284 | 0.979 | 0.913 | 1.039 | 20 | 0.90: held |
| Requests/s | 0 | 36,026 | 35,732 | 0.999 | 0.849 | 1.151 | 20 | 0.98: held |
| Requests/s | 1,000 | 36,026 | 30,753 | 0.870 | 0.782 | 0.996 | 20 | 0.90: FAILED |
| p50 of order to trade push, µs | 0 | 241 | 240 | 1.014 | 0.857 | 1.119 | 20 | none |
| p50 of order to trade push, µs | 1,000 | 241 | 268 | 1.113 | 1.046 | 1.213 | 20 | none |
| p99 of order to trade push, µs | 0 | 1,605 | 1,569 | 1.029 | 0.804 | 1.228 | 20 | none |
| p99 of order to trade push, µs | 1,000 | 1,605 | 2,461 | 1.528 | 1.245 | 2.237 | 20 | none |

Before and Now are medians over the rounds. A ratio is that of a run to the
run of f0b6a6c in the same round. The files are in [`ce28b1f`](ce28b1f).

## Where it goes

Most of it goes to one stream, that of the account that loadgen trades for.
It gets every event. The other 999 have nothing to tell. Their ratio of 0.983
is within the scatter of ten rounds.

| Streams | Requests/s | Median ratio | Smallest | Largest | CPU s: engine | their client | loadgen |
|---|---|---|---|---|---|---|---|
| none | 35,668 | 1.000 | 1.000 | 1.000 | 5.17 | 0.00 | 3.29 |
| idle | 34,120 | 0.983 | 0.865 | 1.110 | 5.27 | 0.03 | 3.34 |
| one | 31,134 | 0.887 | 0.734 | 0.952 | 5.70 | 0.29 | 3.35 |
| all | 30,450 | 0.849 | 0.774 | 0.909 | 5.70 | 0.34 | 3.33 |
| each | 28,052 | 0.781 | 0.724 | 0.830 | 6.02 | 0.60 | 3.38 |

- none: no stream. idle: the 999 streams of accounts without orders. one: the
  stream of the account that trades. all: both. each: both, with 502d867, which
  sent each event in a message of its own.
- Ten rounds. A ratio is that to the run without a stream in the same round.
  The CPU seconds are for 100,000 requests.
- With all streams, 100,000 requests take 0.91 s more CPU time than the 8.46 s
  without one. The engine uses 0.53 s of that and the client of the streams
  0.34 s. This would leave 0.90 of the requests, and 0.849 are measured. Where
  the rest goes is not known.
- Again: `bench-results/account-stream/cause.sh OUT 10`, then
  `python3 bench-results/account-stream/cause.py OUT`. It takes about 11
  minutes, builds the engine from the checkout, here ce28b1f, and needs the
  history back to 502d867. The runs above are in `cause.txt`.

The latencies have no line. Why the p99 is longer with 1,000 streams has not
been measured part by part.

## The first runs, of 667e4bd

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

These failed the same line, with 0.787. After them, events that come together
were put in one message. The two sets of runs were hours apart, so only the
table above, with `all` beside `each`, compares the two forms. The files are in
[`667e4bd`](667e4bd). An attempt before that was stopped in its fourth round,
as the code changed, and its files were deleted unread.

## Memory and snapshots

- `trades-held.txt`: `go test -run '^$' -bench BenchmarkTradesHeld -count 10 ./internal/engine`
- `account-held.txt`: `go test -run '^$' -bench BenchmarkAccountHeld -benchtime 3x -count 3 ./internal/engine`
