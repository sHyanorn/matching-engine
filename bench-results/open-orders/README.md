# What open orders take in memory

`run.py` starts the engine with its defaults and one symbol, sends orders of one account over HTTP that rest on 2,000 prices, and then orders that trade nothing until the next snapshot is written. Three rounds. All figures are in [`results.txt`](results.txt).

## With stop orders, of 782aaf1

Parked orders wait at 2,000 stop prices, in turns with resting ones:

| Orders | `client_id` of 16 characters | They | In use, bytes each | Process at rest | Most during the snapshot | Most to in use |
|---|---|---|---|---|---|---|
| 1,000,000 | no | rest | 315 | 0.43 to 0.56 GB | 1.30 to 1.31 GB | 4.13 to 4.15 |
| 1,000,000 | no | are parked | 315 | 0.44 to 0.65 GB | 1.24 to 1.31 GB | 3.93 to 4.16 |
| 1,000,000 | yes | rest | 495 | 0.78 to 0.91 GB | 1.93 to 2.02 GB | 3.91 to 4.08 |
| 1,000,000 | yes | are parked | 495 | 1.01 to 1.43 GB | 2.17 to 2.28 GB | 4.38 to 4.62 |
| 4,000,000 | no | rest | 315 | 1.95 to 2.28 GB | 5.65 to 6.08 GB | 4.49 to 4.83 |
| 4,000,000 | no | are parked | 315 | 3.72 to 3.92 GB | 5.76 to 5.94 GB | 4.57 to 4.72 |
| 4,000,000 | yes | rest | 494 | 3.05 to 6.97 GB | 8.23 to 8.47 GB | 4.16 to 4.28 |
| 4,000,000 | yes | are parked | 494 | 4.07 to 4.84 GB | 8.29 to 8.37 GB | 4.19 to 4.23 |

- **A parked order takes what a resting one does,** and a snapshot with 4 million takes the process no higher.
- **At the most the process takes 3.9 to 4.8 times what is in use.** v0.5.0 had 4.0 to 4.4 on another machine, below.
- **Before 782aaf1 a snapshot with 1,000,000 parked orders took 5.5 times,** as their list grew order by order ([D176](../../docs/DECISIONS.md)). `results.txt` has that run too.
- The process at rest differs most, as Go gives memory back to the system when it sees fit.

## v0.5.0

| Open orders | `client_id` of 16 characters | In use, bytes each | In use | Process at rest | Most during the snapshot |
|---|---|---|---|---|---|
| 1,000,000 | no | 315 | 0.32 GB | 0.50 to 0.61 GB | 1.28 to 1.37 GB |
| 1,000,000 | yes | 494 to 495 | 0.49 GB | 0.67 to 0.85 GB | 1.96 to 1.98 GB |
| 4,000,000 | no | 315 | 1.26 GB | 2.13 to 2.50 GB | 5.26 to 5.59 GB |
| 4,000,000 | yes | 494 | 1.98 GB | 2.67 to 3.10 GB | 8.37 to 8.51 GB |

- **At the most the process takes 4.0 to 4.4 times what is in use,** and 2.1 to 3.2 times what it takes at rest. The snapshotter builds the symbol a second time from its last snapshot and the log, and writes that to a file from memory. Go collects only once the heap has grown by as much as was in use.
- "In use" is the heap after a collection, less that of an empty engine. The other two are the resident memory of the process.
- Again, in 10 minutes for each kind: `go build -o engine ./cmd/engine`, then `python3 -I bench-results/open-orders/run.py ./engine open`, or `open parked` for both kinds. It takes the ports 18080 and 18081.
