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

## Deliberate breaks

Each diff in `checks/` applies to commit b6e218f and breaks one property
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
