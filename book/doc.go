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
//	           |  Accepted(X) Trade(taker=X)* [ Rested(X) | Canceled(X, ioc_remainder or self_trade) ] stops
//	           |  Accepted(X) Parked(X)
//	cancel X:     Rejected(X)
//	           |  Canceled(X, user_cancel), or operator_cancel for the operator's cancel
//	amend X:      none, if X has those prices and that quantity
//	           |  Rejected(X)
//	           |  Canceled(X, amended)
//	           |  Amended(X)
//	           |  Amended(X) Dequeued(X) Trade(taker=X)* [ Rested(X) | Canceled(X, self_trade) ] stops
//	           |  Amended(X) Parked(X)
//	any other X:  Rejected(X, invalid_command)
//	stops:        ( Triggered(Y) Trade(taker=Y)* [ Rested(Y) | Canceled(Y, ioc_remainder or self_trade) ] )*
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
// # Stop orders
//
// A new order with a [Command.StopPrice] is parked: it stands beside the
// book, where no depth shows it and nobody trades with it, until a trade
// reaches its stop price. A trade at that price or above it reaches a buy, and
// one at that price or below it a sell. An order whose stop price the last
// trade of the book has reached already is Rejected(stop_reached).
//
// The orders that the trades of a command reach are triggered at its end, one
// by one: a buy and a sell in turns, a buy first, and among the buys the one
// with the lowest stop price, among the sells the one with the highest, and
// the one that was parked first at each. Each is matched as a new order would
// be, at the time the command was applied, but with the Timestamp of its own
// command, and with the command's AllowSelfTrade. Those that its trades reach
// join the others. So once a command is done, no order is parked that a trade
// has reached since it was parked.
//
// An amend of a parked order names its stop price, its limit price if it is
// not a Market order, and its quantity. With less quantity and the same prices
// it keeps its place at its stop price, and otherwise it is parked behind the
// others there. An amend that names a stop price for an order in the book, or
// none for a parked one, is Rejected(amend_mismatch).
//
// With N orders in the book and S parked before it, a command has at most
// N + 3S + 4 events.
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
// without one, and Remaining(X) is the order's Remaining while it rests or is
// parked, and 0 once it has left the book. Events that change the resting book also carry the new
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
