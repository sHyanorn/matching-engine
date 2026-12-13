# Only the owner cancels or looks up an order (D061)

## Deliberate breaks

Each diff in `checks/` applies to commit c94332b and breaks one property
of D061. The `.txt` beside it is the output of the tests the row names,
with each exit code, run on 2026-12-13 with Go 1.27.5. Every break failed
its tests.

| Break | Property | What caught it |
|---|---|---|
| `owner-not-checked` | a cancel reaches the book only for the requester's own resting order | `TestCancelNeedsTheOwner` (B's cancel of A's order 200, Seq moved, want 404 and the book unchanged) |
| `replay-applies-directly` | replay makes the same decision as live processing | `TestCancelNeedsTheOwner` (after a restart A's order is canceled by B's logged cancel, want open with 6) |
| `get-other-account` | another account's order is looked up as one that does not exist | `TestCancelNeedsTheOwner` (B's GET of A's order 200, want 404) |
| `other-finished-409` | another account's finished order answers as one that does not exist | `TestCancelNeedsTheOwner` (A's cancel of B's filled order 409, want 404) and `TestInvalidAndUnknownRequests` |
| `oe-refusal-internal` | over OE1 a refused cancel gets the Done of an unknown order | `TestCancelNeedsTheOwner` (Done internal, want unknown_order) and `TestDoneMapping` |
