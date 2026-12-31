# What open orders take in memory

`run.py` starts the engine with its defaults and one symbol, sends orders of one account over HTTP that rest on 2,000 prices, and then orders that trade nothing until the next snapshot is written. Three rounds. All figures are in [`results.txt`](results.txt).

| Open orders | `client_id` of 16 characters | In use, bytes each | In use | Process at rest | Most during the snapshot |
|---|---|---|---|---|---|
| 1,000,000 | no | 315 | 0.32 GB | 0.50 to 0.61 GB | 1.28 to 1.37 GB |
| 1,000,000 | yes | 494 to 495 | 0.49 GB | 0.67 to 0.85 GB | 1.96 to 1.98 GB |
| 4,000,000 | no | 315 | 1.26 GB | 2.13 to 2.50 GB | 5.26 to 5.59 GB |
| 4,000,000 | yes | 494 | 1.98 GB | 2.67 to 3.10 GB | 8.37 to 8.51 GB |

- **At the most the process takes 4.0 to 4.4 times what is in use,** and 2.1 to 3.2 times what it takes at rest. The snapshotter builds the symbol a second time from its last snapshot and the log, and writes that to a file from memory. Go collects only once the heap has grown by as much as was in use.
- "In use" is the heap after a collection, less that of an empty engine. The other two are the resident memory of the process.
- Again, in 10 minutes: `go build -o engine ./cmd/engine`, then `python3 -I bench-results/open-orders/run.py ./engine`. It takes the ports 18080 and 18081.
