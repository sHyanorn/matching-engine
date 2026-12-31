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

`orders-60/orders.txt`: 60 rounds in turns of `orders.sh` on 2026-12-31, on a
cloud VM with 4 vCPUs. The median over the rounds of the ratio to the engine
before (04e989d), with its range. `same` is a second copy of that engine, and
says how much of a ratio is noise.

| | p50 on one connection | CPU time with 16 |
|---|---|---|
| HTTP, now | 0.994 (0.907 to 1.194) | 0.999 (0.773 to 1.085) |
| HTTP, same | 1.001 (0.935 to 1.075) | 0.992 (0.840 to 1.079) |
| OE1, now | 1.006 (0.917 to 1.218) | 0.996 (0.909 to 1.349) |
| OE1, same | 1.003 (0.920 to 1.166) | 1.000 (0.923 to 1.355) |

All four are within the line of 1.02. An order took 129 µs over HTTP and 56 µs
over OE1. The CPU time was summed over the threads of the engine, which do not
end. `ways` has read the clock of the process since, as stunnel's do.

`orders-30` is the first run. Its four ratios were 1.006, 1.011, 1.014 and
1.020, and that of the second copy for the CPU time over OE1 was 1.019. So the
last one lay on the line and could not be told from noise, and the run of 60
rounds that the rule has for such a case followed. During the first one 16
minutes of quiet connections were measured on the same machine.

## What a removed key can still do (D145)

`attack.txt`: 300 keys, each used in nine ways at once while the operator
removes it (`attack.sh`, `attack/main.go`). After the answer to the reload no
way did anything. Of 4,088,982 orders placed, the engine did 18,183 after the
answer, the last one 2.24 ms after it: they came over OE1 and were in the queue
by then. The operator's cancel of the account's orders, sent right after the
answer, missed none of them.

The same attack on engines with one fault planted in each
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
