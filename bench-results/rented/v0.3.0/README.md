# v0.3.0 on one rented machine, 2026-12-24

What `bash bench-results/rented/run.sh` measured under the rules of [D100](../../../docs/DECISIONS.md), from 2026-12-23 23:33 to 2026-12-24 03:09 UTC. The results are in [`docs/BENCHMARKS.md`](../../../docs/BENCHMARKS.md).

An AMD EPYC 9655 with 8 vCPUs, both threads of 4 cores, and 16 GB: a Runpod `cpu3c` in Europe, Linux 6.8. The gate passed at its first attempt ([`gate.txt`](gate.txt)). All six parts ran in one call, none of the 557 runs is void, and 556 exited with 0. The other is a run of 0.2.1 at 71,429 requests/s, which loadgen calls invalid.

| File | What |
|---|---|
| [`summary.txt`](summary.txt) | The results as `summary.py` printed them on the machine |
| [`symbols/summary.txt`](symbols/summary.txt) | The same for D069, printed afterwards from the files here, with `benchstat.txt` |
| [`env-1.txt`](env-1.txt), [`host.jsonl`](host.jsonl) | The machine, and what others took of it during each run |
| `latency/`, `sweep/` | loadgen's report and the engine's CPU and GC metrics, by round and version |
| `core/`, `symbols/`, `restart/`, `harness/` | Every run of the other four parts |

`python3 -I bench-results/rented/summary.py bench-results/rented/v0.3.0` prints `summary.txt` again.

The files name the commit cd91c80, which the machine ran and which is on the branch `pm-me-speed`. On main its scripts are those of commit 3fdbe9e, byte for byte.

- **An earlier run**, on a first machine, was lost before a file was fetched ([D100](../../../docs/DECISIONS.md)). This is the second and complete one.
- **Left out:** build logs, and outputs whose figures stand in another file. The boot ID, the data centre and the container's layers are cut from the three `env-1.txt`. Everything else is as it came.
- **The archive** the machine packed is `rented.tar.xz`, 153,404 bytes, SHA-256 `4b08cbfaa07c20ef994ce0a6d4989134390266524f845ed4e1ee8d0eb2dceec3`. [`SHA256SUMS`](SHA256SUMS) has it with the files that lay beside it.
- **"On this laptop"** in `summary.txt` and `harness/summary.txt` is a fixed text of the script. It means this machine.
- **`GOMAXPROCS` "192 here"** in two of the `env-1.txt` is the CPU count of the host. Go ran with 8, as the names of the benchmarks end in `-8`.
