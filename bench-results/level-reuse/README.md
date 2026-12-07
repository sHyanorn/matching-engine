# Level nodes reused (D056), reports handed to C as they are (D057)

What was checked before the slot of D058, in WSL2 on the laptop of D053,
with Go 1.27.4 and the flash1-dev harness at 424e4e5 built with GCC 16.2.0
as for D055. All of it ran under nice 19 on vCPUs 4 and 5 with
GOMAXPROCS=2, on a machine doing other work, so no time it printed is a
measurement.

- `allocs.txt`: objects, bytes and GC cycles per run of the in-process
  replay, before and after D056, in all five scenarios of seed 23.
- `hashes.txt`: the report hash of one harness run per scenario for the
  builds L, D and LD of D058's Part B, all 15 with the published hash, and
  the state audits of LD.
- `direct-reports.diff`: D057's code alone, `git diff 42a1ba7 f138e3a --
  cmd/harness-adapter internal/harness`. Applied to ce354a5 it gives the
  build D of D058's Part B.

## Deliberate breaks

Each diff in `checks/` applies to commit f138e3a and breaks one property
the two changes rely on. The `.txt` beside it is the output of the steps
the row names, each with its exit code, from 2026-12-07T00:54:32Z to
00:55:58Z. A harness run is one perf run of normal at seed 23, stopped
after 60 s, against the published hash e9b2e392....

| Break | Property | Steps | What caught it |
|---|---|---|---|
| `l1-no-reuse` | a new level takes a free node | `go test -short ./internal/book` | `TestLevelNodesReused` alone: order 404 rested in a level node that was not free |
| `l2-no-reset` | a freed level node is reset | the book's tests; adapter build; harness run | `CheckInvariants`, in 8 tests among them `TestPropertyRandomCommands` and the seeds of `FuzzBook`: "level free list: node 0 holds level P". The harness run kept the published hash, as it must: `insert` sets every field of a node it reuses, so only the invariant can see a node that was not reset |
| `l3-twice` | a node is on its free list once | the book's tests; adapter build; harness run | `CheckInvariants`, in the same 8 tests: "level free list: node 0 links back into the list", or node 1 where the corruption test released a node twice with another in between. The harness run printed nothing and was stopped after 60 s |
| `d1-swapped` | `harness.Report` has the layout of `me_report_t` | `go test ./internal/harness`; `TestConformance` alone; adapter build; with `d1-unchecked` too, adapter build and harness run | `TestReportLayout` (MakerID at offset 48 and TakerID at 40, want 40 and 48), while `TestConformance` passed; the adapter did not compile. `d1-unchecked` removes the adapter's layout check: then it built, and the harness run gave hash 0589d403..., INVALID |
| `d2-last-lost` | the adapter pushes every buffered report | `go test ./internal/harness`; adapter build; harness run | the harness run, hash fd2d800b..., INVALID. The tests of `internal/harness` passed, as they do not reach the adapter. Two earlier runs of this check, on an earlier commit with the same push, gave two other hashes, 1d8a5c96... and e734adb1..., neither the published one |
