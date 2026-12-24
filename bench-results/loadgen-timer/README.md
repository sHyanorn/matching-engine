# The wait in loadgen's timer

At low rates most of the median latency that loadgen reports is a wait in loadgen, before the request is sent. On the machine of [v0.3.0's figures](../rented/v0.3.0) at 10,000 requests/s, where the p50 is 0.58 ms, a request leaves 0.47 ms after it was due at the median, and its reply comes 0.09 ms after it was sent.

**Why.** loadgen sleeps until the next request is due, 0.1 ms at that rate. When no other goroutine is running, Go waits in `epoll_wait`, whose timeout is in whole milliseconds, and `netpoll` in Go's `runtime/netpoll_epoll.go` rounds a shorter one up to 1 ms. So loadgen wakes about once a millisecond and sends all the requests that came due since. Their waits spread evenly from 0 to 1 ms: 0.47 ms at the median, 0.96 at the 90th percentile and 1.07 at the 99th. From about 25,000 requests/s on it is seldom idle, and the wait is 0.02 ms at the median.

**The sleep alone** ([`sleep.go.txt`](sleep.go.txt), [`sleep.txt`](sleep.txt)): `time.Sleep` of 0.1 ms takes 1.09 ms at the median, and the system call `nanosleep` 0.11 ms.

**The same engine with another sleep.** [`nanosleep.diff`](nanosleep.diff) makes loadgen's sender call `nanosleep` on a thread of its own and changes nothing else. Medians of the runs, in ms ([`runs.jsonl`](runs.jsonl)):

| Requests/s | loadgen | Runs | Order to trade push p50 | p99 | Due to sent p50 | p99 | Sent to reply p50 |
|---|---|---|---|---|---|---|---|
| 2,000 | as released | 3 | 0.64 | 1.42 | 0.39 | 1.11 | 0.20 |
| 2,000 | `nanosleep` | 3 | 0.25 | 0.62 | 0.05 | 0.20 | 0.17 |
| 5,000 | as released | 3 | 0.64 | 1.69 | 0.35 | 1.22 | 0.20 |
| 5,000 | `nanosleep` | 3 | 0.14 | 0.72 | 0.03 | 0.31 | 0.10 |
| 10,000 | as released | 5 | 0.19 | 1.60 | 0.04 | 1.14 | 0.13 |
| 10,000 | `nanosleep` | 5 | 0.15 | 1.08 | 0.03 | 0.58 | 0.11 |
| 25,000 | as released | 5 | 0.16 | 2.72 | 0.01 | 0.86 | 0.12 |
| 25,000 | `nanosleep` | 5 | 0.21 | 3.48 | 0.07 | 1.40 | 0.11 |

This VM is slower than the rented machine, so loadgen is busy enough at 10,000 requests/s that the median hardly waits. At 25,000 `nanosleep` is worse here, with 2 CPUs for loadgen.

**How.** v0.3.0's engine on CPUs 0 and 1 and loadgen on 2 and 3 of a cloud VM with 4 vCPUs (Intel Xeon 2.10 GHz, Linux 6.18, Go 1.27.5), 2026-12-24, by `scripts/e2e.sh`. The two loadgens took turns. Runs measured 5 s after 1 s of warm-up at 2,000 and 5,000 requests/s, with nothing else running, and 15 s after 3 s at the other two, beside light work in the same VM.
