// Package book implements the limit order book for one symbol: price levels,
// FIFO queues and the price-time priority matching algorithm. The
// [specification] sets out what it must do.
//
// The book is a deterministic state machine. It consumes [Command] values and
// emits [Event] values; it never reads a clock, never draws random numbers
// and never does I/O. CI guards against accidental dependencies by forbidding
// imports of time, math/rand, crypto/rand, net and os ([D005]). Everything
// that is not deterministic happens in the [engine] before a Command reaches
// the book, so replaying the command log into a fresh book yields exactly
// the same events, Seq for Seq.
//
// # What lives where
//
// This package is the matching core of the engine in the same repository,
// whose other packages are internal.
//
//   - book: the domain types and their wire names, stateless validation
//     ([Command.Validate]), matching, the meaning, order and numbering of
//     events, and a book's snapshot ([Book.Orders], [Restore]).
//   - [engine]: OrderID allocation (one counter shared by all symbols, called
//     by the API before it validates a new order), timestamps, the command
//     log with its format version and replay, client_id, order history and
//     status after an order leaves the book, and the sequence numbers of
//     WebSocket channels.
//   - [api]: JSON shapes, parsing wire names with [ParseSide], [ParseOrderType]
//     and [ParseTIF], and mapping [Reason] codes to HTTP status codes.
//
// # Event grammar
//
// Every command produces exactly one of these event sequences:
//
//	new order X:  Rejected(X)
//	           |  Accepted(X) Trade(taker=X)* [ Rested(X) | Canceled(X, ioc_remainder or self_trade) ]
//	cancel X:     Rejected(X)
//	           |  Canceled(X, user_cancel), or operator_cancel for the operator's cancel
//	amend X:      none, if X has that price and quantity
//	           |  Rejected(X)
//	           |  Canceled(X, amended)
//	           |  Amended(X)
//	           |  Amended(X) Dequeued(X) Trade(taker=X)* [ Rested(X) | Canceled(X, self_trade) ]
//	any other X:  Rejected(X, invalid_command)
//
// Rejected means the command changed nothing. After Accepted, trades come
// best price first and, within one price, in time priority (arrival order).
// What is left then rests (a GTC limit order) or is canceled (an IOC limit
// order or a market order); a fully filled order ends with its last Trade. A
// FOK order that cannot fill in full is Rejected(fok_unfillable) with no
// Accepted, so it never trades partially (SPEC §6.4). A PostOnly order that
// reaches a resting order's price is Rejected(would_trade), whoever owns
// that order, and rests otherwise.
//
// An amend names a price and a total quantity, what has traded included. If
// the total is not above what has traded, whatever the price, the order is
// Canceled(amended). With less quantity at the same price it keeps its
// place. With more quantity or at another price it queues again: it leaves
// its level, and what is open of the new total goes through matching as a
// new order would, and rests behind the orders that are there. A PostOnly
// order that would trade then is Rejected(would_trade) and keeps price,
// quantity and place.
//
// An order that names its owner ([Command.Owner]) does not trade with a
// resting order of the same owner, unless [Command.AllowSelfTrade] is set.
// The trades with orders ahead of that one stand, what is left is
// Canceled(self_trade) whatever the order's type, and the resting order keeps
// its place. A FOK order that would reach one before it is filled is
// Rejected(self_trade).
//
// # Quantity conservation
//
// Every quantity movement is an explicit event field, so for every accepted
// order X, after the last event of every command (inside a command, a
// taker's Remaining is not visible in the stream):
//
//	Total(X) = Σ Trade.Qty with X as taker or maker
//	         + Canceled.Qty of X
//	         + Remaining(X)
//
// where Total(X) is the Qty of its last Amended event, or of its Accepted
// without one, and Remaining(X) is the order's Remaining while it rests and 0
// once it has left the book. Events that change the resting book also carry the new
// total of the level they changed ([Event.LevelUpdate]), so L2 depth can be
// followed from the event stream alone.
//
// # Sequence numbers
//
// Event.Seq is per book: 1, 2, 3, ... with no gaps, rejections included. A
// trade's Seq is its trade number (SPEC §6.5), and a snapshot records the
// last Seq it reflects. Seq is reproducible because the engine logs every
// command that reaches a symbol's queue before it handles it, applies the
// logged commands in log order, and decides from the log alone which of
// them reach the book: it never logs a command that fails
// [Command.Validate] (the API answers such a command with 400), and a
// cancel of an order that does not rest, or that another account placed,
// is logged but never applied, so it takes no Seq ([D061]).
// WebSocket channels carry their own gap-free counters and quote Seq only
// for snapshot alignment, because a channel sees only some of the book's
// events.
//
// # Output buffer
//
// Book.Apply appends a command's events to a slice the caller owns, in
// the style of strconv.AppendInt:
//
//	buf = b.Apply(cmd, buf[:0])
//
// Once buf has grown, emitting an event allocates nothing. The next call
// overwrites buf, so a caller that hands events to another goroutine must
// copy them first.
//
// # Wire values
//
// Every enum's zero value is invalid (Reason's zero is [ReasonNone]), and
// every numeric value is written out and pinned by tests: CommandKind, Side,
// OrderType and TIF are stored in the command log, and EventKind and Reason
// are part of the output contract. Append new values; never renumber.
//
// [specification]: https://github.com/sHyanorn/matching-engine/blob/main/docs/SPEC.md
// [D005]: https://github.com/sHyanorn/matching-engine/blob/main/docs/DECISIONS.md#d005-golangci-lint-for-all-static-analysis
// [D061]: https://github.com/sHyanorn/matching-engine/blob/main/docs/DECISIONS.md#d061-an-order-is-canceled-and-looked-up-only-by-the-account-that-placed-it
// [engine]: https://github.com/sHyanorn/matching-engine/tree/main/internal/engine
// [api]: https://github.com/sHyanorn/matching-engine/tree/main/internal/api
package book
