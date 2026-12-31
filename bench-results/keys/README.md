# The cost of a key lookup (D060)

`account.txt`: `BenchmarkAccount` of `internal/auth`, the lookup each REST
order request and each OE1 Login makes, with 1, 10 and 100 keys configured,
the key found being the last one listed. It ran once, on 2026-12-13, on a
shared 4-vCPU cloud VM that is not one of the measurement machines, so it
gives the order of the cost only: about 0.1 µs with one key, 0.3 µs with
10 and 2.4 µs with 100, growing with the number of keys because every hash
is compared. No allocation.

`lookup.txt`: the same benchmark with 1, 1,000 and 10,000 keys, before and
after the lookup of [D142](../../docs/DECISIONS.md), in ten rounds in turns
(`lookup.sh OUT 10`). The medians before are 0.086, 9.8 and 97.6 µs, and
after 0.086, 0.091 and 0.091 µs. It ran on 2026-12-27 on a cloud container
with 4 CPUs (Intel Xeon @ 2.30GHz).

## What an order costs once keys can be read again (D147)

`orders-75446d0/orders.txt`: 60 rounds in turns of `orders.sh` on 2026-12-31,
on a cloud VM with 4 vCPUs. The median over the rounds of the ratio to the
engine before (04e989d), with its range. `same` is a second copy of that
engine, and says how much of a ratio is noise.

| | p50 on one connection | CPU time with 16 |
|---|---|---|
| HTTP, now | 1.013 (0.935 to 1.125) | 1.009 (0.722 to 1.235) |
| HTTP, same | 1.001 (0.954 to 1.096) | 0.998 (0.824 to 1.056) |
| OE1, now | 0.994 (0.887 to 1.204) | 1.001 (0.940 to 1.256) |
| OE1, same | 1.007 (0.904 to 1.194) | 1.004 (0.880 to 1.317) |

All four are within the line of 1.02. An order took 130 µs over HTTP and 56 µs
over OE1.

`orders-60` is the same run on commit 17e30e5, before each frame of OE1 used
the pass and before a stream did: 0.994 and 0.999 over HTTP, 1.006 and 0.996
over OE1.

`orders-30` is the first run. Its four ratios were 1.006, 1.011, 1.014 and
1.020, and that of the second copy for the CPU time over OE1 was 1.019. So it
held the line, and the second copy was within its bounds of 0.98 to 1.02: the
rule did not ask for more. `orders-60` was run all the same, because the last
ratio lay on the line and the same engine twice gave as much. During the first
run 16 minutes of quiet connections were measured on the same machine.

## What a removed key can still do (D145)

`attack.txt`: 300 keys, each used in nine ways at once while the operator
removes it (`attack.sh`, `attack/main.go`). Two more ways have the engine cancel
(`attack/cancel.go`), and one takes a session of OE1 from its owner
(`attack/takeover.go`). `attack-caafd10.txt` is the same attack on the version
that a second reader broke. The two files with `delays` have 150 keys, on
engines that pause where a reload could fall between a look at the key and
what is done with it (`delays.py`).

| After the answer to the reload | Now | caafd10 | Now, with pauses | caafd10, with pauses |
|---|---|---|---|---|
| What the nine ways got done | nothing | nothing, but see below | nothing | nothing |
| Orders over OE1 that were in the queue by then | 5,503, the last one 1.10 ms after it | 16,395, 4.17 ms | 0 | 1, 0.30 ms |
| Of them missed by the operator's cancel, sent right after the answer | 0 | 0 | 0 | 0 |
| Orders canceled as a stream broke that had asked for it before | 0 | 17,582, the last one 11.4 ms after it | 0 | 5,055, 5.41 ms |
| Of these, placed after the answer, by 32 clients at once | 0 of 7,200 | 113 of 7,200 | 0 of 3,648 | 294 of 3,648 |
| The same two if nobody read what the stream was sent | 0, and 0 of 7,200 | 11,817, and 288 of 7,200 | 0, and 0 of 3,552 | 2,438, and 179 of 3,552 |
| Orders canceled by clients that took nothing, and asked on their open connections for 15 s | 0 in 26,252 tries | 43,375, the last one 15.0 s after it | 0 in 10,761 tries | 17,790, 15.0 s |
| Sessions of OE1 that the owner lost to 300 clients with the removed key | 0 of 30 | 0 of 30 | 0 of 15 | 4 of 15 |

- The orders in the queue differ from run to run. In other runs of this version
  the last one was done up to 4.27 ms after the answer.
- In caafd10 the engine told the attacker of two events of such orders before it
  had closed the connection. That can happen now too.
- Half of the clients that took nothing had sent so much that the engine was
  closing their streams before the key was removed. The last lines of each file
  have the reasons, `key_removed` and `slow_consumer_bytes`.

The last five rows are what the second reader looked for in caafd10 and found.
Their programs are not in this repository. They also counted what held in
caafd10: a removed key got nothing after the answer in 840 rounds with about
3.07 million answers, nor in 500 rounds and 180,000 aimed requests on an engine
with pauses. None of 85,210 reloads made a request with a good key fail. After
10,000 reloads and 15,000 connections the engine was back at 16 goroutines.
nginx was restarted 12 times and killed 68 times under about 286,000 requests:
no order was done twice, and none that was answered with 200 was lost.

`reloads.txt`: how long a reload takes that has to cancel, five times each. The
new keys are in effect before, and only the answer waits.

| Open orders of the account | 1 symbol | 256 symbols |
|---|---|---|
| 0 | 0.9 to 1.6 ms | 3.0 to 13.4 ms |
| 1,000 | 5.7 to 15.7 ms | 13.7 to 33.8 ms |
| 100,000 | 162 to 192 ms | 147 to 221 ms |

The nine ways on engines with one fault planted in each
(`checks/removed-*.diff` on commit 670b984, and the output beside it), 300 keys
for the last one and 50 for the others:

| Fault | What the attack found | Tests that fail |
|---|---|---|
| `removed-slow-body`: nobody asks again whether the key is still there | All 1,000 orders whose body came after the answer were done, and the cancel missed 1,159 orders | `TestRemovedKeyOnItsWay`, `TestRemovedKeySendsNothing`, `TestReloadUnderLoad` |
| `removed-stream`: a stream does not end with its key | It was told 10,470 more events, and all 50 that were open could subscribe | `TestRemovedKeyEndsItsStreams` |
| `removed-commands`: OE1 does not ask before each command | The cancel missed 2,971 orders | `TestRemovedKeySendsNothing`, `TestReloadUnderLoad` |
| `removed-session`: a session of OE1 does not end with its key | Nothing: its next command ends it | `TestRemovedKeyEndsItsConnections`, with one that sends none |

## Deliberate breaks

Each other diff in `checks/` applies to commit b6e218f and breaks one property
of D060 or of command log version 2. The `.txt` beside it is the output of
the tests the row names, with each exit code, run on 2026-12-13 with Go
1.27.5. Every break failed its tests.

| Break | Property | What caught it |
|---|---|---|
| `rest-no-key-check` | the order routes need a known key | `TestOrderRoutesNeedAKey` (200 without a key, want 401) and `TestOversizedBodyRefusedAtOnce` (413, want 401) |
| `oe-no-key-check` | an OE1 Login needs a known key | `TestLoginRefused` (LoginAccepted, want bad_key) and `TestLoginRefusedWithoutKeys` |
| `oe-resume-any-account` | a session is resumed only by its own account | `TestResumeNeedsTheSameAccount` (LoginAccepted, want unknown_session) |
| `keygen-zero-key` | keygen writes the key whose line it adds | `TestKeygenMakesAKeyAndItsLine` ("the key file holds the zero key") and `TestKeygenPrintsTheLine` |
| `log-v1-accepted` | a version 1 log is refused | `TestLogHeaderMismatch` and `TestEngineRefusesLogV1` |
