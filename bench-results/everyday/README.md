# Speed with the list of open orders, trade numbers and expiring client_ids

`bash bench-results/everyday/run.sh 22b96e9 510ea79 40 OUT`, from a clone of this repository with its history, compares the commit before D077 to D079 with the one that holds them. Each round runs both, one after the other, in a process each. `summary.py` takes the ratio of each round.

Intel Xeon 2.30 GHz (KVM), 4 vCPUs, Linux 6.18.44-fc-v4990, Go 1.27.5, on 2026-12-22, in a shared cloud container with nothing else running in it. Orders have no `client_id`, and all are of one account. `BenchmarkPlaceOrder` is the plain path: the flow of SPEC §9, one command at a time. `BenchmarkRestAndCancel` places an order that rests and cancels a random one, beside 0 or 100,000 open orders, and its time is for both commands.

| Benchmark | CPUs | ns/op before | ns/op now | Median ratio | 95% | Rounds |
|---|---|---|---|---|---|---|
| `BenchmarkPlaceOrder` | 1 | 2476 | 2488 | +2.2% | -2.1% to +5.1% | 40 |
| `BenchmarkRestAndCancel/open=0` | 1 | 3753 | 3744 | +0.6% | -2.9% to +3.0% | 40 |
| `BenchmarkRestAndCancel/open=100000` | 1 | 6790 | 7112 | +2.6% | -0.0% to +5.7% | 40 |
| `BenchmarkPlaceOrder` | 4 | 4317 | 4291 | +0.0% | -4.8% to +6.5% | 40 |
| `BenchmarkRestAndCancel/open=0` | 4 | 5848 | 5626 | -1.1% | -7.2% to +6.0% | 40 |
| `BenchmarkRestAndCancel/open=100000` | 4 | 11422 | 11714 | +3.5% | -1.2% to +9.4% | 40 |

- **Every interval reaches 0.** The machine is noisy: the same benchmark took up to 1.77 times as long in one round as in another. The medians of the ratios lie between -1.1% and +3.5%.
- **Where time goes.** With the numbering of trades taken out, the plain path on one CPU was 1.8% faster in 30 rounds (95%: 3.4% faster to 0.1% slower). Without the list of open orders it was 0.3% faster (2.9% faster to 1.9% slower). These runs are not kept here.
- **Reading a page** of an account's 100,000 open orders ([`open-orders.txt`](open-orders.txt)): the symbol's goroutine spends about 4 µs on a page of 100 and about 40 µs on one of 1,000.
