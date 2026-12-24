# v0.4.0 beside v0.3.0 on one rented machine, 2026-12-24

What `bash bench-results/rented/run.sh` measured at commit ef320fa, under the rules of [D124](../../../docs/DECISIONS.md) and D100, from 12:00 to 15:32 UTC. The results are in [`docs/BENCHMARKS.md`](../../../docs/BENCHMARKS.md).

An AMD EPYC 9655P with 8 vCPUs, both threads of 4 cores, and 16 GB: a Runpod `cpu3c` in Europe, Linux 6.8. The gate failed at its first attempt, as others took 2.00% of the CPUs and the rule asks for under 2%. It passed at the second, with 1.31% ([`gate.txt`](gate.txt)). All four parts ran in one call and none of the 656 runs is void.

| File | What |
|---|---|
| [`summary.txt`](summary.txt) | The results as `summary.py` printed them on the machine |
| [`symbols/summary.txt`](symbols/summary.txt) | More of the many symbols for v0.4.0, with memory and idle CPU, printed afterwards from the files here, with `benchstat.txt` |
| [`env-1.txt`](env-1.txt), [`host.jsonl`](host.jsonl) | The machine, and what others took of it during each run. They name the commit 0d69aca, whose files are those of ef320fa |
| `latency/`, `sweep/` | loadgen's report and the engine's CPU and GC metrics, by round and version |
| `symbols/`, `restart/` | Every run of the other two parts. `symbols/engine-old/` is v0.3.0 |

`python3 -I bench-results/rented/summary.py bench-results/rented/v0.4.0` prints `summary.txt` again. In the table by rate of `docs/BENCHMARKS.md`, "due to sent" is the median of `send_lag` in the reports, and "sent to reply" that of `service`.

- **Invalid runs.** Eight runs of loadgen exited with 1: one of v0.4.0 at 50,000 requests/s, and three of v0.4.0 and four of v0.3.0 at 71,429. Six sent under 99% of the rate. In three, one of them among these six, loadgen fell behind on the trade stream and was disconnected as a slow consumer.
- **Left out:** build logs, and outputs whose figures stand in another file. The boot ID, the data centre and the container's layers are cut from the three `env-1.txt`. Everything else is as it came.
- **The archive** the machine packed is `rented.tar.xz`, 136,644 bytes, SHA-256 `b0c3d66c053e039a00e12185083519e4770dcac96de9b20617a2d922390b0c76`. [`SHA256SUMS`](SHA256SUMS) has it with the files that lay beside it.
- **`GOMAXPROCS`** in two of the `env-1.txt` is the CPU count of the host. Go ran with 8, as the names of the benchmarks end in `-8`.
