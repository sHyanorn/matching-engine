# End to end with segments and snapshots

The end-to-end method of docs/BENCHMARKS.md on 2026-12-22, at commit
648e01c, whose command logs have segments and snapshots (D072, D073), and
at 84d1662, the last commit without them. Both ran on one cloud VM: Intel
Xeon 2.30 GHz, 4 vCPUs shared by the engine and loadgen, Linux 6.18, ext4,
Go 1.27.5 (`env.txt` in each directory). Nothing else ran.

At 10,000 requests/s the window is 300 s in place of 30 s, so that it holds
two seals at the default segment size, 64 MiB. The runs alternated: 84d1662,
648e01c, 648e01c, 84d1662, 84d1662, 648e01c, each from a clean clone:

    WARMUP=10s DURATION=300s REPEATS=1 scripts/e2e.sh OUT 10000

`648e01c/files.txt` lists when each segment and snapshot appeared, looked
for once a second: every run had two seals and two snapshots in its window.

Latency from order to trade push, in ms, of the run with the median p99:

| Commit | Valid runs | p50 | p90 | p99 | p99.9 | max | p99 of each run | Largest of each run | Engine CPU per request |
|---|---|---|---|---|---|---|---|---|---|
| 84d1662 | 3 of 3 | 0.28 | 0.49 | 3.64 | 9.37 | 71.5 | 3.64, 3.77, 2.50 | 71.5, 25.2, 44.0 | 132 µs |
| 648e01c | 3 of 3 | 0.28 | 0.51 | 4.20 | 14.9 | 105 | 4.20, 4.35, 3.82 | 105, 31.1, 67.2 | 133 µs |

At 50,000 requests/s, with the usual 30 s, this VM did not carry the load.
The sweep stopped at its first run, on 648e01c, which sent 44.8k/s. Four
more runs, in the order 84d1662, 648e01c, 648e01c, 84d1662, tell whether the
commit or the VM is the reason. 84d1662 was valid once, with a p99 of
398 ms, and sent 48.0k/s the other time; 648e01c sent 42.7k/s and 47.5k/s.

## What requests wait for while a snapshot is built

One run of 648e01c at 10,000 requests/s, on a log that held 60.75 MB at the
start, with an execution trace (`-pprof`, `/debug/pprof/trace?seconds=4`)
around its seal. The snapshot was built and written in 1.35 s. During it,
against the 0.79 s of the trace before it:

- the goroutines that answer requests waited up to 4.5 ms for a processor,
  0.75 ms at the 99th percentile, against 0.4 and 0.09 ms;
- the symbol's goroutine waited up to 0.6 ms for a processor, against
  0.06 ms, and only for requests otherwise: no lock and no fsync held it;
- the log's fsyncs took up to 8.0 ms beside the snapshot's own, which took
  29 ms with its write, against 2.4 ms. They run on the helper.

The trace is not in the repository; at 4 s it shows one snapshot.
