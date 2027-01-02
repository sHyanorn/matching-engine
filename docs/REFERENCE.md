# Reference

How the engine works, its flags and files, and what happens to them at a crash, on a full disk and at an upgrade. The [API](API.md) has a page of its own.

## How it works

```mermaid
flowchart LR
    client(["clients"])
    subgraph process["engine"]
        api["HTTP and WebSocket API<br>internal/api"]
        subgraph symbol["each symbol"]
            queue[["bounded queue"]]
            market["market goroutine<br>internal/engine"]
            book["order book<br>book"]
            log[("command log")]
        end
    end
    client -- "orders, cancels, queries" --> api
    api --> queue --> market
    market -- "apply" --> book
    market -- "write ahead" --> log
    market -- "events" --> api
    api -- "snapshots, deltas, trades" --> client
```

- **One goroutine for each symbol** owns its book and its log. Books need no locks, and replaying a symbol's log gives the same book again ([D003](DECISIONS.md), [D016](DECISIONS.md)). Requests reach the goroutine through a bounded queue. When it is full, orders and cancels get `503` at once and queries wait for room ([D020](DECISIONS.md), [D024](DECISIONS.md)).
- **The book** keeps its price levels in a red-black tree, with the orders of each level in the order they came ([D004](DECISIONS.md)). An index by order ID makes a cancel O(1). Prices and quantities are integers ([D002](DECISIONS.md)).
- **The command log** is written before a command is applied and answered. A background goroutine fsyncs it every 10 ms ([D017](DECISIONS.md), [D031](DECISIONS.md)). With more than 100 symbols the logs are fsynced together, in rounds of 32 at once, which [take longer](#after-a-crash) ([D110](DECISIONS.md)).
- **Snapshots.** Each symbol's log is split into segments. After each full segment a background goroutine writes a snapshot of the symbol's state and then removes the segments it covers ([D072](DECISIONS.md), [D073](DECISIONS.md), [D074](DECISIONS.md)).
- **An account's own stream** is made of the trades and finished orders that each symbol holds anyway. It says how far it has come on each symbol by a number that follows from the symbol's log, so a restart changes no place ([D130](DECISIONS.md), [D131](DECISIONS.md)).
- **The stream** sends each subscriber the whole book, then the levels each command changed, numbered without gaps. A client that falls behind is disconnected and subscribes again ([D018](DECISIONS.md), [D026](DECISIONS.md)).

| Path | What it holds |
|---|---|
| [`book`](../book) | The matching core: price levels, matching, events. The one public package, with no I/O, clock or randomness |
| [`internal/engine`](../internal/engine) | The goroutine of each symbol, the command log and replay, order IDs, subscriptions |
| [`internal/api`](../internal/api) | REST, WebSocket, metrics and the order book page |
| [`cmd/engine`](../cmd/engine) | The service |
| [`cmd/loadgen`](../cmd/loadgen) | A load generator that sends at a fixed rate and measures latency |
| [`internal/flow`](../internal/flow) | The reproducible order flow the benchmarks use |

## Commands and flags

| Command | What it does |
|---|---|
| `engine -keys FILE [flags]` | Serves |
| `engine keygen -keys FILE ACCOUNT KEYFILE` | Writes a new key for ACCOUNT to KEYFILE and its hash to FILE. With `operator` as ACCOUNT the key is one of [the operator's](API.md#the-operator). A KEYFILE that is there already stays as it is, and one whose key FILE does not list is [refused](#a-leaked-key) |
| `engine backup -data DIR TO` | Copies the data directory of a running engine to the new directory TO ([how](#backup-and-restore)) |
| `engine healthcheck [-addr ADDR]` | Asks a running engine for `/healthz`, for container health checks. Exits with 0 also when the answer is `degraded` ([why](#on-a-full-disk)) |
| `engine -version` | Prints the version, which also stands in the start log and in `matching_engine_build_info` of `/metrics` |

| Flag of `engine` | Default | Meaning |
|---|---|---|
| `-addr` | `:8080` | Address of REST, WebSocket and the page |
| `-keys` | none, required | The keys file. It is read at the start and when [the operator asks for it](API.md#post-v1operatorreload-keys) |
| `-data` | `data` | The data directory |
| `-symbols` | `BTC-USD,ETH-USD` | The symbols, separated by commas. Their order must not change between runs; add new ones at the end. Leaving out one that the data directory holds [stops the start](#leaving-out-a-symbol) |
| `-symbols-file` | none | A file with one symbol on each line, in place of `-symbols` |
| `-limits-file` | none | [Limits](#limits-on-price-and-quantity) on the price and quantity of new orders and amends, for each symbol |
| `-sync-interval` | `10ms` | How often the logs are fsynced, [less often with many symbols](#after-a-crash). Negative: after every batch, before its answers |
| `-segment-size` | 64 MiB, above 16 symbols 1 GiB divided among them | Size at which a log segment ends and a snapshot follows |
| `-client-id-retention` | `24h` | How long after an order has ended its `client_id` still names it. 0: for ever. A longer time set later does not bring back names already dropped |
| `-queue-size` | 4,096, above 256 symbols 1,048,576 divided among them | Requests that can wait for one symbol |
| `-allow-self-trade` | off | Lets an account's orders trade with each other, for a load test or a simulation with one key. Without it a new order [stops at one of its own account](API.md#orders-of-one-account) |
| `-trades` | 100,000, above 64 symbols 6,400,000 divided among them | How many trades each symbol holds, for clients and for the operator after a break ([how many you need](API.md#the-operator)) |
| `-max-stops` | 500 | How many [stop orders](API.md#stop-orders) an account can have parked on each symbol. A lower number leaves those that are parked ([D143](DECISIONS.md)). One trade can reach those of all accounts, and [holds the symbol up](BENCHMARKS.md#stop-orders) meanwhile |
| `-operator-addr` | off | Address of [the operator's routes](API.md#the-operator). Needs a key of the operator's in `-keys` |
| `-shutdown-timeout` | `10s` | How long a shutdown waits for requests in flight |
| `-oe-addr` | off | Address of the [binary order entry](API.md#binary-order-entry-oe1), for at most 256 symbols |
| `-oe-spin` | off | Gives the binary path CPUs of its own that poll, on Linux |
| `-pprof` | off | Address of Go's profiler |

`make help` lists the test, benchmark, fuzz and load-test targets. `go run ./cmd/loadgen -key-file keys/client.key -rate 2000 -warmup 0s -duration 60s` sends order flow to an engine started with `make run`, which has `-allow-self-trade`, as all of the flow is one account's, and with Docker `docker compose run --rm loadgen -rate 2000 -warmup 0s -duration 60s` does.

## The data directory

One engine at a time can use a data directory ([D028](DECISIONS.md)). It holds:

| File | What it is |
|---|---|
| `SYMBOL.log` | A header that names the symbol and its place in `-symbols` |
| `SYMBOL.<number>.seg` | A segment of the log, named by its first record |
| `SYMBOL.<number>.snap` | The newest snapshot, named by the records it covers |
| `SYMBOL.next` | The next segment, made ahead |
| `ids` | The highest order ID reserved |
| `disconnect` | The accounts whose open orders the next start cancels, because their stream [asked for it](API.md#cancel-on-disconnect) and was open when the engine ended, or broke just before. Then it also says up to which order. It is there once an account has asked |

- The size of a symbol's files has no fixed bound. The snapshot grows with the open orders and the `client_id`s still held. While snapshots fail, every segment is kept. A segment can grow past its size until the next one is ready.
- Building a snapshot applies the commands of the segment a second time. At full load that takes processor time from the engine, and requests wait longer while it runs ([figures](BENCHMARKS.md#with-segments-and-snapshots)).
- A damaged snapshot or segment stops the engine at the start. The segments a snapshot covered are gone, so starting from less would lose orders ([D074](DECISIONS.md)).
- A damaged `disconnect` stops it too, as accounts can count on it ([D132](DECISIONS.md)). Restore the file from a backup, or remove it. Without it the orders of those accounts stay open: tell their owners, or [cancel them](API.md#post-v1operatorcancel) yourself.

### An incomplete copy

A copy made with `cp` while the engine runs can lack files, as the engine renames and removes some. [`engine backup`](#backup-and-restore) makes one that is always whole. What a start does with a copy that lacks files of a symbol ([D081](DECISIONS.md)):

| What is missing | What the start does |
|---|---|
| Every segment, with or without the snapshot | Refuses: `holds files of ZETA and no segment of its log` |
| The snapshot, or a segment that others follow | Refuses, and names the records between which some are missing |
| `SYMBOL.log` | Starts with the right books and writes the file again |
| `ids` | Starts with the right books and warns. An order ID given out after the copy can be given out again |
| The newest segment, or its last records | **Starts without the commands in it.** This is how the directory looked a while before, or after a power failure |
| Every file of the symbol | **Starts with an empty book for it** and one warning, as for a symbol you have just added |

No start can tell the last two from a right directory. Compare the `recovered` line of the log, the open orders and the last trades with what you expect before you let clients in.

### Leaving out a symbol

The engine refuses to start while the directory holds files of a symbol that is not configured. It names the symbol and its index, counted from 0, and changes nothing ([D080](DECISIONS.md)). There are two ways on:

- **Serve it.** Add it to `-symbols` at that index.
- **Stop serving it for good.** Move its `.log`, `.seg`, `.snap` and `.next` files out of the directory, and leave `ids` where it is. Every other symbol keeps its index, so if the symbol was not the last, put a new one in its place. Order IDs are not given out again. The `client_id`s of its orders are free again.

If a symbol was once started at the index of another, both cannot be served from one directory. Move the files of one of them out.

## Limits on price and quantity

Without limits the engine takes any price and quantity from 1 to 1,000,000,000, so a slip of a few zeros rests or trades. `-limits-file FILE` holds the prices, stop prices and quantities of new orders and [amends](API.md#patch-v1ordersid) to a range for each symbol ([D094](DECISIONS.md)):

```text
# symbol, then price in ticks and quantity in lots, both ends included
ACME price=8000:12000 qty=1:5000
ZETA qty=1:100
```

- An order or an amend outside gets `400 invalid_price`, `400 invalid_stop_price` or `400 invalid_qty`, and the message gives the range. Nothing is applied.
- A market order has no price, so only its quantity is limited, and its stop price if it has one. It trades at whatever prices rest in the book.
- A [stop order](API.md#stop-orders) is looked at when it is sent, and not again when it is triggered.
- A range left out, and a symbol without a line, is as wide as the engine allows. The start log names the symbols without limits.
- The engine does not start if a line names a symbol it does not serve, names one again, or has a range that is not two whole numbers with the lower first. The error gives the number of every such line.
- The file is read at the start only, so a change takes a restart. **Orders already open stay, also outside the new limits, and can trade.** [Cancel them](API.md#post-v1operatorcancel) if they should not. A retry of an order that was taken still gets that order.

## Backup and restore

`engine backup` copies the directory while the engine runs. It needs version 0.3.0 or later:

```bash
docker run --rm --volumes-from matching-engine:ro -v me-backup:/backup --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 backup -data=/data /backup/monday
```

`--volumes-from` takes the data of the running engine, whatever its volume is called. The command prints what the copy holds:

```text
backup in /backup/monday: symbol_count 2, open_orders 14, commands_replayed 5120
```

- **What is in it.** For every symbol, each order, cancel and trade that was answered before the command began. It may hold later ones. `open_orders` counts the parked [stop orders](API.md#stop-orders) too, which `matching_engine_open_orders` leaves out. Each symbol is saved at a moment of its own, and one that is [halted](API.md#post-v1operatorhalt-and-post-v1operatorresume) stays halted after a restore.
- **Whose orders a start from it cancels.** Those of the accounts whose streams had [asked for it](API.md#cancel-on-disconnect) when the command began, as those streams are not connected to the restored engine.
- **What is not in it.** The keys file, which is in another volume, and the file of `-limits-file` if you use one. Keep a copy of both: `docker cp matching-engine:/keys/keys keys/keys`. An account whose key is lost gets a new one from `keygen` under its old number and has its orders again.
- **It is checked.** The command reads every record of the copy and builds the books from it, as a start does. Until that is done the directory is named `monday.partial`. If the command was killed, delete that directory.
- **What it costs.** About the work of one snapshot of every symbol, the memory of the largest symbol's state, and the disk space of the data directory. The command refuses a disk without room for twice the copy, or for the copy and 64 MiB if that is more, as the data can grow meanwhile.
- **Put backups on another disk** than the data: a full disk stops the symbols whose logs it holds until a restart, and a broken one takes the backups with it.
- **Where it runs.** On the machine of the engine. Then [copy the backup to another](#to-another-machine). A copy inside the data directory is not counted in `matching_engine_data_dir_bytes`.

To restore, put the copy into a new volume and start the engine on it with the flags it had, the same `-symbols` above all. [On another machine](#to-another-machine) it needs the volumes `me-backup` and `me-keys` first:

```bash
docker run --rm -v me-backup:/from:ro -v me-data-2:/to alpine \
  sh -c 'test -z "$(ls -A /to)" && cp -a /from/monday/. /to || { echo "not restored"; exit 1; }' && {
  docker stop -t 35 matching-engine
  docker rm matching-engine
  docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
    -v me-keys:/keys:ro -v me-data-2:/data \
    ghcr.io/shyanorn/matching-engine:0.7.0 -keys=/keys/keys -symbols=ACME,ZETA
}
```

The old engine is stopped only once the copy is in place, and its volume `me-data` stays as it is. On another machine `docker stop` and `docker rm` find no container, which does no harm. If the block says `not restored`, the old engine still runs and nothing was started. When `me-data-2` holds files already, as after an earlier restore, take a new name for the volume, in both places.

```bash
docker logs matching-engine 2>&1 | grep recovered
```

The `recovered` line comes once the start is done, and must show the three numbers that the backup printed.

**From now on the data is in `me-data-2`.** The commands of this manual find it there, as they take the volumes that the engine has. Do not start the engine with the command of the README again: on `me-data` it would go on with the orders from before the restore.

To try a backup beside the running engine, leave out `docker stop` and `docker rm`, and give this one another name, port and volume.

What was answered after the backup is gone. Its trade numbers can be given out again, and its `client_id`s are free. Its order IDs are not given out again: a start from the copy leaves out the next 4,294,967,296 of them ([D153](DECISIONS.md)), and they stay exact in JavaScript for 31 restores one after the other. Tell your clients of the restore. Their streams break, and they do [what every break asks for](API.md#follow-your-position) before they send new orders. A client without a stream reads its open orders again first.

**The [position](API.md#follow-your-position) that the engine tells an account is that of the history it has now.** If you have settled trades that are gone from it, tell each account whether they count. An account that adds [a difference from before v0.5.0](API.md#your-own-orders-and-fills) finds it anew if the backup was made before the upgrade.

**Three copies can give out an old order ID again:** one made with `cp`, one made by v0.4.0 or earlier, and one that you start after another engine had started from it, or from another backup of the same engine, and had taken orders. So make a new backup of a restored engine at once, and never go back to one from before the restore. With one of these an old ID can be another order's, also in a trade. Tell your clients that an order is their own only if it has the `client_id` or, without one, the `ts` that they know. The position that the engine tells is right all the same, as it is counted by account.

**Store the trades yourself,** with [the loop](API.md#get-v1operatortradessymbolafter117wait30) that runs from the first start on. An account that traded before v0.5.0 [asks you for its position](API.md#your-own-orders-and-fills), which is what it has bought less what it has sold in all of them. One that was away too long asks for its fills.

**If the operator reads the trades to settle them,** the last of them are settled and no longer in the engine, and new trades take their numbers. Look back through your stored trades of each symbol for the last one that the engine has too, with the same `ts` and the same two order IDs, and go on after it, or from 0 if it has none of them. The stored ones behind it stay settled. Whoever goes on after the old number gets `404 unknown_trade` at first, and then misses the new trades up to it. Whoever goes on after the engine's `last_trade_id` misses those that clients have made since the start.

### To another machine

This copies all backups and all keys to the machine `OTHER`, with the owner of each file:

```bash
for v in me-backup me-keys; do
  docker run --rm -v $v:/from:ro alpine tar -C /from -c . | ssh OTHER docker run --rm -i -v $v:/to alpine tar -C /to -x
done
```

The engine runs as user 65532 and has to own its files. After a copy that loses the owner, as `cp -r` does, it ends with `open /data/LOCK: permission denied`.

## After a crash

| What crashed | What is lost |
|---|---|
| The engine process | Nothing that was answered. Every batch is given to the operating system before it is applied |
| The machine, or its power | The commands taken since the last finished fsync began. One begins every 10 ms, once the one before has ended, and takes longer with many symbols, as the table below shows. With a negative `-sync-interval` nothing that was answered |
| The disk: it fails to write what the system had taken | Nothing that the system still has in memory, if you [copy the data in time](#after-a-failed-disk). The rest as with the power |

99% of the commands of a run were on disk within this time, in the median run and, in brackets, in the worst one, on ext4 on a cloud VM with 4 vCPUs ([`many-symbols`](../bench-results/many-symbols/README.md#the-code-of-d110)):

| Symbols | At 20,000 commands/s | At full load |
|---|---|---|
| 1 | 12 ms (57) | 12 ms (196) |
| 100 | 11 ms (169) | 25 ms (69) |
| 1,000 | 13 ms (14) | 322 ms (332) |
| 9,950 | 27 ms (34) | 1.4 s (1.5) |

There were 20 runs with 1 and 100 symbols, 60 with 100 at full load, and 5 with more. The worst of so few is no upper limit: on [a second machine](../bench-results/many-symbols/second-machine.md#off-the-disk) with a slower disk it was 212 ms with 1,000 symbols at 20,000 commands/s, and 2 of 31 runs took over 100 ms.

- **In simulated power cuts** with 1,000 symbols the oldest answered command lost was 9.7 ms old in 20 cuts at 20,000 commands/s, and 289 ms in 5 at full load.
- **Another program that writes hard to the same disk** makes it 0.4 s with one symbol and 0.6 s with 1,000, at 20,000 commands/s.
- **At full load a power cut takes more commands than with v0.3.0,** as more are answered: about 37,000 in the median of 5 cuts with 1,000 symbols, against 146.
- **A single fsync can stall.** With one symbol, the slowest command of 68 runs waited 263 ms. With more than 100 symbols, one that stalls holds up the halts, the operator's cancels and the trades on the operator's port of all symbols. Answers to orders can wait too, as a write to the log can need what the disk is busy with: with a disk stopped for 3 s the longest took 3.0 s, with 20 symbols on ext4 and with 101 on ext4 and on XFS.

`sudo scripts/power-cut.sh` repeats the power cuts on a disk of your own machine: it works in the directory `TMPDIR` names.

An order ID given out before a crash is never given out again. A trade number can be: the trades of lost commands are gone, and the next trades take their numbers.

If an answer did not arrive, send the order again with its `client_id` ([how](API.md#sending-an-order-again)). An order sent over OE1 has none, so look for it with `GET /v1/orders`. If it has traded in full it is not in that list, and [the stream](API.md#your-own-orders-and-fills) tells of its fills.

## On a full disk

| What cannot be written | What happens | How it ends |
|---|---|---|
| A symbol's log | The symbol answers orders and cancels with `500 log_failed` until a restart. Its book and orders can still be read | Free some space, then restart |
| The `ids` file, about every 65,536 orders | New orders get `500 internal` on every symbol. Cancels and queries are served | By itself, with the first order after there is space |
| A snapshot | The symbol serves as before and keeps the log | By itself, with the snapshot after the next full segment |

`/healthz` says `degraded` in each case and names the symbols, and `/metrics` has a gauge for each ([operations](API.md#operations)).

- **Free the space before you restart.** A start writes to the data directory too. On a full disk it fails, and then the books cannot be read either.
- **Alert before it is full.** [`alerts.yml`](prometheus/alerts.yml) holds rules for Prometheus: refused orders, a restart, a large data directory, a log that is no longer cut, slow orders and a clock that jumped. Set the size to about half of your disk. The latency is the time an order spends in the engine, not on the network or waiting for a processor.
- **`degraded` counts as healthy.** `engine healthcheck` still exits with 0, so that an orchestrator does not restart an engine whose books can be read.

An order that got `log_failed` with `order` in the answer took effect but may not last. Without `order` it was not placed. If the engine could not read its log back after the failure, the log can hold it all the same and the restart brings it: sent again with its `client_id`, it is placed only once, and without one there can be two.

### After a failed disk

A disk can also fail after it took the data: it breaks, a network volume goes away, or a thin volume has no room left. The symbols answer `500 log_failed`, and the log says `command log failed` with the cause. The commands answered since the last fsync that succeeded may then be in the system's memory only. A reboot and a new mount lose them, and so does the system once it needs the memory for something else. So be quick, and run nothing on the machine that takes much memory.

1. **Leave the machine and the mount as they are.** The engine still serves the books.
2. **Copy the data to another disk first,** with [`engine backup`](#backup-and-restore). It reads what the system has in memory. It can also hold a command that got `log_failed` at the moment the disk failed.
3. **Give the volume room or mend the disk, and restart the engine.** On Linux the start compares the log with the disk. What the disk lacks and memory still has it writes again, with the warning `the disk did not give back what the system held of this file in memory`. While the disk still fails, the start is refused and loses nothing, so you can try again.
4. **If the start says `read-only file system`, go on with the copy.** The engine cannot start on this directory before a new mount, and that loses what is in memory. [Restore the copy](#backup-and-restore) on another disk. Do the same if the disk is beyond repair, and where a start does not compare: on macOS, on Windows and on ext4 mounted with `data=journal`.

If the machine was restarted before that, the engine goes on from what is on the disk. The warning `dropped a torn tail from the command log` says how many bytes at the end were not whole, and a gap before later records stops the start with `corrupt command log` and the name of the file. Then restore a backup. No start knows how many commands were answered before, so compare the open orders and the last trades with those of your clients.

## How long a restart takes

A start restores each symbol's snapshot and replays the log after it, one symbol after the other, and answers nothing until it is done. With the default settings, 200,000 open orders and a `client_id` on every order, on a cloud VM with 4 vCPUs ([runs](../bench-results/restart-default/results.txt)):

| The data directory holds | 1 symbol | 10 symbols |
|---|---|---|
| Snapshots just taken, with 5.8 million `client_id`s | 9 s | 8 s |
| The same and a full segment after each, 1 million commands for each symbol | 12 s | 34 s |
| A full segment for each symbol, no snapshot yet | 3 s | 26 s |

Count about 1.5 s for each million `client_id`s held and 2.5 to 3.5 s for each full segment. The `recovered` line of the log says how long a start took, and `matching_engine_client_ids` how many are held. Two settings shorten it:

- **`-segment-size`** bounds the log that is replayed. A quarter of the default, `16777216`, took the last row for 10 symbols from 26 s to 6 s. Snapshots are then taken four times as often, and each takes processor time from the engine.
- **`-client-id-retention`** bounds the `client_id`s, and with them how long a request can be sent again.

## From source

With Go 1.27.5 or later, this builds the main branch, makes the keys of the [README](../README.md#run-it) and serves its two symbols:

```bash
git clone https://github.com/sHyanorn/matching-engine && cd matching-engine
go build -o bin/ ./cmd/engine
mkdir -p keys
bin/engine keygen -keys keys/keys 1 keys/alice.key
bin/engine keygen -keys keys/keys 2 keys/bob.key
bin/engine -keys keys/keys -symbols ACME,ZETA
```

In a clone, `docker compose up -d --wait` builds the image and serves BTC-USD and ETH-USD, and `docker compose cp keys:/keys/client.key client.key` copies out the key of account 1, which can trade with itself there.

## In a container

- **A directory of the host** mounted at `/data`, `/keys` or `/backup` must belong to user 65532, as whom the image runs: `sudo chown 65532:65532 data`. A named volume does from the start.
- **Health.** The image checks `/healthz` every 10 seconds, and a start that is still replaying shows as `starting` for up to 5 minutes. `--health-cmd` runs a shell, which the image does not have. Leave the engine on port 8080 inside the container, which the check asks.
- **`--restart unless-stopped`** brings the engine back after a crash and after the machine starts. It also repeats a start that is refused: `docker logs matching-engine` says why.
- **Another account** needs a key, and the engine has to read the keys file again. With the names of the [README](../README.md#run-it), and the operator's port open as below:

```bash
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 keygen -keys=/keys/keys 3 /keys/carol.key
curl -s -X POST localhost:8081/v1/operator/reload-keys -H "Authorization: Bearer $(cat keys/operator.key)"
docker cp matching-engine:/keys/carol.key keys/carol.key
```

  The answer has `"added":1`. Without the operator's port `docker restart -t 35 matching-engine` does it in place of `curl`.

- **New flags need a new container,** started with all the old flags too. The commands below rename the old one to `engine-before` and take over its volumes with `--volumes-from`, whatever they are called. If docker cannot start the new one, `docker rm -f matching-engine`, `docker rename engine-before matching-engine` and `docker start matching-engine` go on with the old one. If the engine itself refuses a flag, its log says so, and the same commands with the right flags put it straight.
- **Another symbol** goes at the end of `-symbols`. The log warns once that the symbol has no files yet. If the operator's port is open, the command also needs `-p 127.0.0.1:8081:8081` and `-operator-addr=:8081` as below. Without them the port is closed again.

```bash
docker stop -t 35 matching-engine && docker rename matching-engine engine-before &&
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
  --volumes-from engine-before \
  ghcr.io/shyanorn/matching-engine:0.7.0 -keys=/keys/keys -symbols=ACME,ZETA,NEW &&
docker rm engine-before
```

- **[The operator](API.md#the-operator)** needs a key and a second port, here open to this machine only. Open it before you need it: without it the end of [a leaked key](#a-leaked-key) takes a restart.

```bash
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 keygen -keys=/keys/keys operator /keys/operator.key
docker stop -t 35 matching-engine && docker rename matching-engine engine-before &&
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
  -p 127.0.0.1:8081:8081 --volumes-from engine-before \
  ghcr.io/shyanorn/matching-engine:0.7.0 -keys=/keys/keys -symbols=ACME,ZETA -operator-addr=:8081 &&
docker rm engine-before
docker cp matching-engine:/keys/operator.key keys/operator.key
```

- **[Limits](#limits-on-price-and-quantity)** in a file `limits` of the host: add `-v "$PWD/limits:/limits:ro"` before the image and `-limits-file=/limits` after it.

### A leaked key

Three commands end it while the engine runs, if [the operator's port](#in-a-container) is open. For account 2:

```bash
docker run --rm --user 65532 -v me-keys:/keys alpine sh -c "sed -i '/^2 /d' /keys/keys && rm /keys/bob.key"
docker run --rm -v me-keys:/keys --entrypoint /usr/local/bin/engine \
  ghcr.io/shyanorn/matching-engine:0.7.0 keygen -keys=/keys/keys 2 /keys/bob.key
curl -s -X POST localhost:8081/v1/operator/reload-keys -H "Authorization: Bearer $(cat keys/operator.key)"
```

1. The first takes every key of account 2 out of the keys file and deletes the old key file. If the account has other keys that are safe, take out only the line that `engine keygen 2 KEYFILE` prints for the leaked one.
2. The second makes a new key.
3. The third puts both into effect. The answer is `{"keys":3,"added":1,"removed":1,"accounts_without_key":[]}`, where `keys` counts those of all accounts and of the operator. From then on nothing more is taken from the old key ([what you can still see of it](API.md#post-v1operatorreload-keys)).

**Without the operator's port** the old key works until `docker restart -t 35 matching-engine`, in place of the third command. That breaks the connections of all accounts, and cancels the open orders of those that asked for [cancel on disconnect](API.md#cancel-on-disconnect). Open the port before you need it.

Orders placed with the old key are still open. If its user had a stream that asked for [cancel on disconnect](API.md#cancel-on-disconnect), and no other stream of the account had, all orders of the account have been canceled instead. Take the new key out, list what is open and cancel what the account does not know:

```bash
docker cp matching-engine:/keys/bob.key keys/bob.key
curl -s localhost:8080/v1/orders -H "Authorization: Bearer $(cat keys/bob.key)"
```

For a key of the operator's write `operator` in place of the 2, and the name of its key file in place of `bob.key`. The third command then takes the old key, which it ends.

- **If the answer says `"added":0,"removed":0`,** the engine has not seen the change. Its container has the keys file itself mounted, and `sed -i` and `mv` put a new file in the place of the old one, which stays mounted. Mount the directory that holds it, as the commands here do.
- **Change the file in one step,** with `sed -i`, or write a new one beside it and `mv` it into place. If the engine is restarted or asked while a file is half written, it can miss keys.

A key file left behind cannot bring the key back: from version 0.3.0 `keygen` refuses one whose key the keys file does not list ([D083](DECISIONS.md)).

## TLS

The engine has no TLS of its own. nginx does it in front of the engine, for HTTP and the streams on port 443 and for OE1 on port 9443 ([D146](DECISIONS.md)). [`compose.yaml`](tls/compose.yaml) and [`nginx.conf`](tls/nginx.conf) are ready to use. They begin with an empty market. [An engine that runs already](#with-the-orders-that-you-have) keeps its orders and keys with two lines changed. From an empty directory:

```bash
for f in compose.yaml nginx.conf; do
  curl -fsSLO "https://raw.githubusercontent.com/sHyanorn/matching-engine/v0.7.0/docs/tls/$f"
done
mkdir certs
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 90 -subj /CN=localhost \
  -addext subjectAltName=DNS:localhost -keyout certs/key.pem -out certs/cert.pem
docker compose run --rm keygen operator /keys/operator.key
docker compose run --rm keygen 1 /keys/alice.key
docker compose up -d --wait
docker compose cp engine:/keys/operator.key operator.key
docker compose cp engine:/keys/alice.key alice.key
curl -s --cacert certs/cert.pem https://localhost/v1/orders -H "Authorization: Bearer $(cat alice.key)" \
  -d '{"symbol":"ACME","side":"sell","type":"limit","price":10000,"qty":5,"client_id":"a-1"}'
```

- **The certificate** that `openssl` makes here is for a try on this machine. For a name of your own, [certbot](https://certbot.eff.org/) gets one that every client trusts: its `fullchain.pem` becomes `certs/cert.pem`, and its `privkey.pem` `certs/key.pem`.
- **What is open to the network:** 443 and 9443. The engine's own ports are not, and the operator's port 8081 only to this machine. nginx answers `/metrics` with 403, so have Prometheus ask the engine from within the network of the compose file.
- **What it costs:** an order over HTTP takes about 112 µs longer than without nginx, and one over OE1 66 µs, on one connection from the same machine ([measured](../bench-results/tls/README.md#what-the-files-of-docstls-add) with these files on a cloud VM with 4 vCPUs, Intel Xeon at 2.1 GHz). Through `localhost` it is 178 and 128 µs, as Docker passes that on by a program of its own.
- **A client without TLS** gets `400 Bad Request` over HTTP, with `The plain HTTP request was sent to HTTPS port`. On port 9443 its connection is closed without an answer.
- **Behind nginx all clients have one address.** The engine limits nothing by address. It writes the address to its log when an OE1 connection ends.
- **To end a leaked key,** the [three commands](#a-leaked-key) work here too, with two other names. The volume is `venue_keys` in place of `me-keys`, unless you kept your own, and the operator's key is in `operator.key`.

### With the orders that you have

Your engine has run in a container of its own, by the commands of the [README](../README.md#run-it). Do this in an empty directory:

1. Take the two files and a certificate as above, and leave out the two lines with `keygen`, as your keys go along.
2. Ask the engine for its volumes:

   ```bash
   docker inspect -f '{{range .Mounts}}{{.Name}} {{.Destination}}{{"\n"}}{{end}}' matching-engine
   ```

3. Write their names at the end of `compose.yaml`, in place of `data:` and `keys:`. With these lines `docker compose down -v` does not delete them either:

   ```yaml
   volumes:
     data: {external: true, name: me-data}
     keys: {external: true, name: me-keys}
   ```

   The engine needs a key of the operator's now. `docker compose run --rm keygen operator /keys/operator.key` makes one, and changes nothing if that file is there.

4. In the line `command` give the engine the flags that it had, the same `-symbols` above all. If a symbol is missing, it does not start and says which.
5. Exchange the containers:

   ```bash
   docker stop -t 35 matching-engine && docker rename matching-engine engine-before &&
   docker compose up -d --wait
   ```

6. Look at the `recovered` line of `docker compose logs engine`, which counts your open orders. If it is right, `docker rm engine-before` ends the move. If not, `docker compose down`, `docker rename engine-before matching-engine` and `docker start matching-engine` go back.

**All clients change their address at that moment,** to `https://` and `wss://`, as port 8080 is no longer open. Programs on this machine can change one by one: add `"127.0.0.1:8080:8080"` to the engine's `ports` and take it out when the last one has changed.

From then on the engine's container is called `venue-engine-1`. Write that in place of `matching-engine` in the commands that look, copy or restart, such as `docker logs`, `docker cp` and [the one for a backup](#backup-and-restore). **Do not use those that start a new container.** `compose.yaml` does that here:

- **New flags or a newer version:** change `command` or `image` and run `docker compose up -d --wait`. Where the version [needs a copy of the data](#upgrading) first, run `docker stop -t 35 venue-engine-1` and the `docker run` with `cp` before you change the file.
- **To restore a backup or go back to a copy:** run only the `docker run` with `cp` of [a restore](#backup-and-restore), and nothing if you have the copy already. Then write the volume that has the data in `compose.yaml`, such as `data: {external: true, name: me-data-2}`, and for an older version its image, and run `docker compose up -d --wait`. If the old name stays there, the engine starts on the old orders again, without a warning.

### While it runs

**A new certificate** goes in the place of the old one, and then nginx reads it again:

```bash
docker compose exec nginx nginx -s reload
```

No connection ends. Do not restart nginx for it. What each step does to those who are connected ([tried](../bench-results/tls/README.md#what-nginx-does-to-connections)):

| What happens | Streams and OE1 connections | Orders of an account that asked for cancel on disconnect | New requests |
|---|---|---|---|
| `nginx -s reload`, also with a new certificate | Stay open | Stay | Go on |
| `docker compose restart nginx` | End | Are canceled | Fail for 11 s: nginx waits 10 s for the streams to end by themselves |
| nginx crashes, or its process is killed | End | Are canceled | Fail for 1.5 s, until Docker has started it again |
| `docker compose restart engine` | End | Are canceled, as [without nginx](API.md#cancel-on-disconnect) | Fail until the engine has loaded its books |
| A new container of the engine, also with another address | End | Are canceled | Fail until then too. nginx finds the new address |

After `docker compose kill nginx` Docker does not start it again. `docker compose up -d nginx` does.

When the engine has been stopped for some seconds, nginx refuses requests for 0.1 to 1.6 s longer than the engine: it asks for its address each second.

A session of OE1 can be [resumed](API.md#disconnects) after all of these but a restart of the engine.

**Quiet connections stay open.** The `nginx.conf` lets a stream be quiet for a day. A stream of the channel `orders` is never quiet for longer than 5 s, as the engine pings it, and neither is a session of OE1, whose heartbeats come every second. In a file of your own set `proxy_read_timeout` too: without it nginx ends a stream after 60 s without a trade.

**If you write a file of your own,** keep the lines with `Host` and its `map`. Without it the engine takes a page that it has served itself for a foreign one, and refuses its stream with 403.

**A client that loses its power** is found as soon as without nginx. Its open orders were canceled after 11 to 15 s either way, if it had asked for that.

## Upgrading

In a container: stop the engine, copy its data, and start the new image on the volumes of the old container, with the same flags, `-symbols` above all. The copy is named after the version that made it, here 0.5.0. If you run another, write that one here and in the commands to go back. The engine stands still for as long as the copy takes.

```bash
docker stop -t 35 matching-engine
docker run --rm --volumes-from matching-engine:ro -v me-data-0.5.0:/to alpine \
  sh -c 'test -z "$(ls -A /to)" && cp -a /data/. /to || { echo "not copied"; exit 1; }' &&
docker rename matching-engine engine-before &&
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
  --volumes-from engine-before \
  ghcr.io/shyanorn/matching-engine:0.7.0 -keys=/keys/keys -symbols=ACME,ZETA &&
docker rm engine-before
```

If the block says `not copied`, the new version was not started, and `docker start matching-engine` goes on with the old one. Look at the line above it first:

- **`No space left on device`:** the copy is not whole and takes the room that the engine needs. Delete it with `docker volume rm me-data-0.5.0` before you start the old one.
- **Nothing:** `me-data-0.5.0` holds files already, as after an earlier try, or is the volume with your data. Keep it and take a new name for the copy, also in the commands to go back: an engine started on an older copy goes on from there without a warning.

If docker cannot start the new one, [the old container comes back](#in-a-container) as after any change of flags. If the engine itself refuses a flag, its log says so. Then run the block again with the right flags and a new name for the copy.

**To go back to v0.6.0,** start its image on the volumes that the engine has. No order and no trade is lost, but as with every restart the orders of accounts that asked for [cancel on disconnect](API.md#cancel-on-disconnect) are canceled:

```bash
docker stop -t 35 matching-engine && docker rename matching-engine engine-before &&
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
  --volumes-from engine-before \
  ghcr.io/shyanorn/matching-engine:0.6.0 -keys=/keys/keys -symbols=ACME,ZETA &&
docker rm engine-before
```

To go back to an older version, start the old image on the copy. What happened after the copy is not in it, and [its order IDs can be given out again](#backup-and-restore):

```bash
docker stop -t 35 matching-engine
docker rm matching-engine
docker run -d --name matching-engine --restart unless-stopped -p 127.0.0.1:8080:8080 \
  -v me-keys:/keys:ro -v me-data-0.5.0:/data \
  ghcr.io/shyanorn/matching-engine:0.5.0 -keys=/keys/keys -symbols=ACME,ZETA
```

**From now on the data is in `me-data-0.5.0`.** The commands of this manual find it there, also when you upgrade again, with a new name for the copy. Keep that volume, and start nothing on `me-data`, which holds what the newer version did.

**Do what [a restore](#backup-and-restore) asks for too:** tell your clients, and let a program that stores the trades to settle them go on after the last one that the engine has too. Otherwise it misses new ones without an error.

**Only to go back to v0.2.1 or earlier,** and only if you have made a key of the operator's, take it out of the keys file before you start the old image. Those versions do not start with it (`account "operator": want a number`), and every later one needs it for `-operator-addr`:

```bash
docker run --rm --user 65532 -v me-keys:/keys alpine sed -i '/^operator /d' /keys/keys
```

- **From v0.6.0.** The directory opens as it is, and v0.6.0 opens it again afterwards. Clients need no change.
- **From v0.5.0.**
  - **The directory** opens as it is, with its orders, books, trades and positions. The first start begins a new file for each symbol, and from then on no earlier version opens the directory, as they do not know stop orders. v0.5.0 ends with `command log version 7, this engine reads 2 to 6`, or `snapshot version 5, this engine reads 1 to 4` once there is a new snapshot, and changes nothing. So the only way back is the copy made before, which has no stop orders. A first start that fails leaves the directory as it was ([D137](DECISIONS.md)).
  - **Clients** need no change if they skip fields and events they do not know. [The release notes](releases/v0.6.0.md#what-clients-can-meet) list all that is new to them.
- **From v0.4.0,** and the same from v0.3.0 and v0.3.1. What is said of v0.5.0 holds here too, and three things more:
  - **The way back** is the copy alone here too. These versions end with `command log version 7, this engine reads 2 to 5`, or `snapshot version 5, this engine reads 1 to 3`.
  - **Clients** must send a valid key, or none, when they open `/v1/stream`. [The notes of v0.5.0](releases/v0.5.0.md#what-clients-can-meet) list what else it brought them.
  - **Afterwards** make a new backup, as a restored one of v0.4.0 [can give out old order IDs again](#backup-and-restore).
- **From v0.2.0 and v0.2.1.** The data directory opens as it is, with its orders, books and trades. The first start leaves the files with orders in them as they are and begins a new file for each symbol, which those versions refuse. So there is no way back to them except with a copy made before. A first start that fails leaves the directory as it was ([D092](DECISIONS.md)). An account no longer trades with itself, nor with an order it left open before; `-allow-self-trade` allows it as before.
- **From v0.1.0.** The data directory opens as it is, with its open orders, order IDs and `client_id`s. Its order IDs keep the symbol in 8 bits, so it serves at most 256 symbols. Started with more, the engine refuses and leaves the directory as it was. More symbols need a new directory ([D070](DECISIONS.md)).
- **`client_id`s** whose orders ended more than the retention before the last command in the log are dropped at the first start. `-client-id-retention 0` keeps them.
- **There is no way back to v0.1.0** except with a copy made before: it refuses a directory that a later engine has started on. A start that fails leaves it as it was.
- **Orders of accounts that asked for [cancel on disconnect](API.md#cancel-on-disconnect)** are canceled by a restart, also by one for an upgrade.
- **A crash during the first start** leaves a directory that an older engine reads as before or refuses. On a file system without hard links, such as FAT, it can leave a symbol without its log, and an older engine then starts that symbol with an empty book. Copy the directory first ([D072](DECISIONS.md)).

## If the clock jumps

The system clock stamps every command, and a `client_id` is held for 24 hours of those stamps. If the clock is set ahead by a day, an order that had ended can be placed a second time when its request is sent again. For each move of more than two seconds the engine logs `the system clock moved ahead of the time that passed` or `the system clock moved back`, with the `step`, and counts it in `matching_engine_clock_steps_total` ([D086](DECISIONS.md)). Then:

1. **Set the clock right.** The engine uses it at once and needs no restart. This does not bring back the `client_id`s that the step has ended.
2. **After a step ahead,** an order that had ended before it can be placed a second time if its request is sent again, also once the clock is right. Tell clients to read their open orders and the trades before they send an order from before the step again, and to cancel what was placed twice.
3. Commands taken meanwhile keep their wrong times, and the `client_id`s of orders that ended meanwhile are held longer by the step.

A machine that slept or a virtual machine that was paused can log the same line. Its clock is right then, and nothing is to be done. A clock that is already wrong at the start is not noticed, so keep it synchronised.

## Memory and open files

| What is held | Size |
|---|---|
| Open orders, the parked [stop orders](API.md#stop-orders) too | 315 bytes each, and the `client_id` below ([measured](../bench-results/open-orders/README.md)) |
| Finished orders | The last 100,000 of each symbol, 157 bytes each. Above 256 symbols 25,600,000 divided among them ([D067](DECISIONS.md)) |
| Trades | The last 100,000 of each symbol, 88 bytes each. Above 64 symbols 6,400,000 divided among them ([D091](DECISIONS.md)) |
| Triggered [stop orders](API.md#stop-orders) | As many as finished orders, 32 bytes each ([D137](DECISIONS.md)) |
| Accounts | 102 bytes for each symbol on which an account ever had an order that traded or ended ([D131](DECISIONS.md)) |
| `client_id`s (`matching_engine_client_ids`) | 145 to 179 bytes each with 16 characters, until the retention after their order has ended ([D079](DECISIONS.md)) |

**The process takes more than the sum:** 1.3 times after an hour of trading and 1.7 to 2.1 times after ten hours ([measured](../bench-results/long-run/README.md)).

**Leave room for a snapshot.** The engine builds the state of the symbol a second time for it, one symbol after the other. With 4 million open orders on one symbol the process rose to 6.1 GB, and to 8.5 GB with a `client_id` on each. That is up to 4.8 times what the table says, and up to 3.1 times what it took at rest.

Each trade held takes 73 bytes in every snapshot too. 100,000 of them add 7.3 MB and 17 ms to a snapshot and 9 ms to a start, 1,000,000 add 73 MB, 0.12 s and 0.11 s ([`bench-results/account-stream`](../bench-results/account-stream/README.md)).

Each symbol holds up to two files open. 10,000 symbols need 20,060 open files with the process's own, and the engine leaves room for at least 32 network connections, 20,092 in all. Where the system limits open files, the engine refuses to start below that: raise the limit with `ulimit -n` or `LimitNOFILE`. The engine closes any connection beyond the room the limit leaves, so that none takes a file a symbol's log needs ([D072](DECISIONS.md)).
