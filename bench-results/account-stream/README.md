# What the stream of an account's own orders and fills costs

**The version is faster over HTTP with many keys.** With 1,000 keys and
requests offered as fast as the engine takes them, it answers 1.367 times as
many as before with no stream open, and 1.201 times as many with 1,000 open.
It looks a key up by its hash now. Both lines of
[D134](../../docs/DECISIONS.md) for this load held.

**The streams themselves still cost more than their line.** With the old key
lookup in both engines the ratio is 1.012 without a stream, and 0.862 with
1,000. The line is 0.90. Without HTTP it is 1.013 and 0.982, and both lines
held.

- Before: f0b6a6c, the last commit without the stream.
- Machine: a cloud container with 4 CPUs (Intel Xeon @ 2.30GHz, ext4). The
  engine, loadgen and the clients of the streams share them. `env.txt` beside
  the runs has the details.
- Command: `bench-results/account-stream/run.sh OUT`, then
  `python3 -I bench-results/account-stream/summary.py OUT`. It takes about 80
  minutes, and `run.sh OUT rate` alone about 30.
- All runs are from 2026-12-27. No run stopped with an error.
- Before and Now are medians over the rounds. A ratio is that of a run to the
  run of f0b6a6c in the same round. The engine has 1,000 keys in every load
  test here, also in those without a stream.

## The code of this version

| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |
|---|---|---|---|---|---|---|---|---|
| Requests/s | 0 | 40,021 | 52,913 | 1.367 | 1.212 | 1.667 | 20 | 0.98: held |
| Requests/s | 1,000 | 40,021 | 47,723 | 1.201 | 1.051 | 1.491 | 20 | 0.90: held |

The files are in [`cead3c5`](cead3c5). It looks a key up by its hash (D142),
and f0b6a6c does not. So this table tells how fast the version is, and the
next one what the stream costs.

## What the stream costs

| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |
|---|---|---|---|---|---|---|---|---|
| Requests/s | 0 | 43,415 | 43,717 | 1.012 | 0.883 | 1.159 | 20 | 0.98: held |
| Requests/s | 1,000 | 43,415 | 37,690 | 0.862 | 0.733 | 1.028 | 20 | 0.90: FAILED |
| p50 of order to trade push, µs | 0 | 218 | 216 | 1.004 | 0.908 | 1.081 | 20 | none |
| p50 of order to trade push, µs | 1,000 | 218 | 241 | 1.115 | 1.031 | 1.176 | 20 | none |
| p99 of order to trade push, µs | 0 | 1,448 | 1,406 | 0.993 | 0.946 | 1.064 | 20 | none |
| p99 of order to trade push, µs | 1,000 | 1,448 | 1,670 | 1.159 | 1.070 | 1.432 | 20 | none |

The files are in [`dba3ebf-aligned`](dba3ebf-aligned). Both engines compare
the key of a request with each of the 1,000, and both are built with every
function at a multiple of 64 bytes (`GOFLAGS=-ldflags=-funcalign=64`).

## The run before that, which failed both lines of the load test

| Figure | Streams | Before | Now | Median ratio | Smallest | Largest | Rounds | Line |
|---|---|---|---|---|---|---|---|---|
| Commands/s without HTTP | 0 | 926,014 | 942,660 | 1.013 | 0.954 | 1.055 | 20 | 0.98: held |
| Commands/s without HTTP | 1,000 | 926,014 | 911,002 | 0.982 | 0.909 | 1.082 | 20 | 0.90: held |
| Requests/s | 0 | 42,288 | 32,768 | 0.770 | 0.643 | 0.969 | 20 | 0.98: FAILED |
| Requests/s | 1,000 | 42,288 | 27,943 | 0.672 | 0.587 | 0.795 | 20 | 0.90: FAILED |
| p50 of order to trade push, µs | 0 | 212 | 229 | 1.085 | 1.052 | 1.173 | 20 | none |
| p50 of order to trade push, µs | 1,000 | 212 | 253 | 1.195 | 1.148 | 1.251 | 20 | none |
| p99 of order to trade push, µs | 0 | 1,424 | 1,186 | 0.825 | 0.729 | 1.891 | 20 | none |
| p99 of order to trade push, µs | 1,000 | 1,424 | 1,695 | 1.169 | 0.986 | 1.426 | 20 | none |

The files are in [`ed0dda3`](ed0dda3). Both engines are built as usual. A first
attempt was stopped after two rounds, as its output lay in the repository, and
its files were deleted.

The loss without a stream came from the comparison of the keys. Its function
takes more than twice as long where the linker puts it 32 bytes after a
multiple of 64, and code that no request runs can move it there. Each engine
below ran three times without a stream. The CPU time is the engine's for
1,200,000 requests.

| Engine | Built | The function begins at | Requests/s | CPU time, s |
|---|---|---|---|---|
| f0b6a6c | as usual | a multiple of 64 | 50,874 to 53,265 | 47.5 to 49.1 |
| 7c320c8 | as usual | a multiple of 64 | 49,209 to 54,261 | 47.6 to 49.1 |
| 4d1bc0b | as usual | a multiple of 64 | 49,576 to 56,745 | 46.8 to 48.4 |
| 2ec4f49 | as usual | 32 bytes after one | 40,513 to 42,080 | 63.5 to 63.6 |
| ed0dda3 | as usual | 32 bytes after one | 39,402 to 40,623 | 63.1 to 64.5 |
| f0b6a6c | all functions at a multiple of 64 | a multiple of 64 | 51,276 to 54,789 | 47.1 to 48.1 |
| 7c320c8 | all functions at a multiple of 64 | a multiple of 64 | 49,752 to 56,651 | 46.5 to 48.2 |
| 4d1bc0b | all functions at a multiple of 64 | a multiple of 64 | 50,145 to 55,436 | 47.5 to 48.4 |
| 2ec4f49 | all functions at a multiple of 64 | a multiple of 64 | 48,588 to 53,696 | 47.9 to 48.4 |
| ed0dda3 | all functions at a multiple of 64 | a multiple of 64 | 48,107 to 52,169 | 48.5 to 49.2 |

The runs are in [`layout.txt`](layout.txt). Again:
`bench-results/account-stream/layout.sh OUT 3 f0b6a6c 7c320c8 4d1bc0b 2ec4f49 ed0dda3`.

## Where the cost of 1,000 streams goes

These runs are of ce28b1f, before the ones above. In all the engines that they
compare, the function lay at a multiple of 64 bytes. Most of the cost goes to
one stream, that of the account that loadgen trades for. It gets every event.
The other 999 have nothing to tell. Their ratio of 0.983 is within the scatter
of ten rounds.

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

Two earlier sets of 20 rounds, of 667e4bd and ce28b1f, gave 0.787 and 0.870
with 1,000 streams. Their files are in the history of this repository, at
7c320c8.

## Many streams of one account

1,000 connections ask for the stream of one account, and all but four of them
read nothing. That account and another trade with each other as fast as 8
clients can send. The lines of D134 are 700 MB of memory, a p99 of 100 ms until
the other account is told of its fills, and no stream closed that reads. An
account has 16 streams at most, so 984 are refused.

| Engine | Round | Orders/s | p50, ms | p99, ms | Memory, MB | Readers closed | Refused | Lines |
|---|---|---|---|---|---|---|---|---|
| 7c320c8 | 1 | 17,452 | 3,714.3 | 4,983.3 | 2,977 | 4 | 0 | FAILED |
| ed0dda3 | 1 | 31,288 | 0.1 | 3.5 | 175 | 0 | 984 | held |
| ed0dda3 | 2 | 30,527 | 0.2 | 4.0 | 173 | 0 | 984 | held |
| ed0dda3 | 3 | 31,469 | 0.2 | 3.8 | 178 | 0 | 984 | held |
| ed0dda3 | 4 | 31,464 | 0.2 | 4.5 | 175 | 0 | 984 | held |
| ed0dda3 | 5 | 31,738 | 0.1 | 5.0 | 176 | 0 | 984 | held |

Without that limit no round of 36a82f9 held:

| Engine | Round | Orders/s | p50, ms | p99, ms | Memory, MB | Readers closed | Refused | Lines |
|---|---|---|---|---|---|---|---|---|
| 7c320c8 | 1 | 14,266 | 4,831.3 | 5,076.8 | 2,973 | 5 | 0 | FAILED |
| 36a82f9 | 1 | 22,505 | 341.0 | 1,319.1 | 1,857 | 0 | 0 | FAILED |
| 36a82f9 | 2 | 23,760 | 288.8 | 2,075.2 | 1,927 | 0 | 0 | FAILED |
| 36a82f9 | 3 | 25,168 | 328.6 | 2,136.8 | 2,352 | 0 | 0 | FAILED |
| 36a82f9 | 4 | 25,364 | 291.1 | 2,038.3 | 2,192 | 0 | 0 | FAILED |
| 36a82f9 | 5 | 24,238 | 290.0 | 1,483.9 | 1,831 | 0 | 0 | FAILED |

For a client that keeps up, the time from an order to its event at 10,000
orders/s, in turns:

| At 10,000 orders/s | 7c320c8, µs | ed0dda3, µs | Median ratio | Smallest | Largest | Rounds |
|---|---|---|---|---|---|---|
| p50 | 56 | 58 | 1.035 | 0.949 | 1.073 | 10 |
| p99 | 340 | 337 | 0.997 | 0.957 | 1.090 | 10 |

A client is sent 16 messages at most before it answers a ping (D130). So one
with a round trip of 200 ms takes 12.4 s for 60,000 events, and 0.5 s with
7c320c8. The network of this run delays everything by 100 ms each way and
carries any amount at once. Each engine ran once.

- Again: `bench-results/account-stream/crowd.sh OUT`, then
  `python3 -I bench-results/account-stream/crowd.py OUT`. It takes 4 minutes.
- The files are in [`ed0dda3/crowd`](ed0dda3/crowd) and [`36a82f9`](36a82f9).
- The program ran a few times while it was written, before its lines were
  pushed, which are older than it. With the limit, 0b9eb28 held them too in a
  trial. Its files were deleted, as the code changed.

## Memory and snapshots

- `trades-held.txt`: `go test -run '^$' -bench BenchmarkTradesHeld -count 10 ./internal/engine`
- `account-held.txt`: `go test -run '^$' -bench BenchmarkAccountHeld -benchtime 3x -count 3 ./internal/engine`
