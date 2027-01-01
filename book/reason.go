package book

// Reason explains an EventRejected or an EventCanceled, and is what
// [Command.Validate] returns. It is [ReasonNone] on every other event.
//
// String gives a stable snake_case code, which the API returns as its error
// string. The numbers are part of the event contract: append new reasons,
// never renumber.
type Reason uint8

// The reasons, grouped by where they come from and which event reports them.
const (
	// ReasonNone means no problem: a valid command, or an event that takes
	// no reason.
	ReasonNone Reason = 0

	// Stateless rejections: returned by Command.Validate, in this order of
	// precedence, and reported by EventRejected. The engine neither logs
	// nor applies such a command, and the API answers it with 400. For a
	// new order the engine itself sets Kind and OrderID, so invalid_command
	// or invalid_order_id there means a server bug (500); for a cancel,
	// invalid_order_id is the client's error (400).
	ReasonInvalidCommand  Reason = 1 // Kind is not a known CommandKind
	ReasonInvalidOrderID  Reason = 2 // OrderID is 0
	ReasonInvalidSide     Reason = 3 // Side is not Buy or Sell
	ReasonInvalidType     Reason = 4 // Type is not Limit or Market
	ReasonInvalidTIF      Reason = 5 // TIF is not GTC, IOC, FOK or PostOnly, or not one that a stop order can have
	ReasonMarketGTC       Reason = 6 // a market order cannot rest, so it needs IOC or FOK
	ReasonInvalidPrice    Reason = 7 // limit price outside [1, MaxPrice], or market price not 0
	ReasonInvalidQty      Reason = 8 // quantity outside [1, MaxQty]
	ReasonUnexpectedField Reason = 9 // a cancel or an amend sets a field that only new orders use

	// Stateful rejections: found by the book against its current state and
	// reported by EventRejected. The command was valid and changed nothing.
	// A new order is checked for a resting duplicate ID before the FOK
	// pre-check, so a FOK that is both gets duplicate_order_id. One that
	// could not fill even with its owner's resting orders gets
	// fok_unfillable, and not self_trade below.
	ReasonDuplicateOrderID Reason = 10 // a new order reuses the ID of a resting order
	ReasonUnknownOrder     Reason = 11 // a cancel or an amend names an ID that is not resting (never existed, filled or canceled)
	ReasonFOKUnfillable    Reason = 12 // a FOK order cannot fill in full right now, so nothing traded

	// Cancellations: reported by EventCanceled, whose Qty left the order
	// without trading.
	ReasonUserCancel   Reason = 13 // a CommandCancel removed a resting order
	ReasonIOCRemainder Reason = 14 // the untraded part of an IOC or market order; it never rested

	// ReasonOperatorCancel: a CommandOperatorCancel removed a resting order.
	ReasonOperatorCancel Reason = 15

	// ReasonSelfTrade: a new order reached a resting order of its own owner
	// (Command.Owner). Reported by EventCanceled for what was left of it,
	// which never rested, and by EventRejected for a FOK order that would
	// have reached one before it was filled, which traded nothing.
	ReasonSelfTrade Reason = 16

	// ReasonAmended: a CommandAmend asked for no more than the order had
	// traded, so what was left of it is canceled.
	ReasonAmended Reason = 17

	// ReasonWouldTrade: a PostOnly order reached a resting order's price.
	// Reported by EventRejected, for a new order or for an amend, which then
	// leaves its order as it was.
	ReasonWouldTrade Reason = 18

	// ReasonInvalidStopPrice, a stateless rejection as those above: StopPrice
	// is below 0 or above MaxPrice.
	ReasonInvalidStopPrice Reason = 19

	// ReasonStopReached: the last trade has reached the stop price already.
	// Reported by EventRejected, whose Price is that of the last trade, for a
	// new order or for an amend, which then leaves its order as it was.
	ReasonStopReached Reason = 20

	// ReasonAmendMismatch: a CommandAmend has a StopPrice and its order is
	// not parked, or the other way round, or it has a Price and its parked
	// order is a Market order, or the other way round. Its order stays as it
	// was.
	ReasonAmendMismatch Reason = 21
)

var reasonNames = [...]string{
	ReasonNone:             "none",
	ReasonInvalidCommand:   "invalid_command",
	ReasonInvalidOrderID:   "invalid_order_id",
	ReasonInvalidSide:      "invalid_side",
	ReasonInvalidType:      "invalid_type",
	ReasonInvalidTIF:       "invalid_tif",
	ReasonMarketGTC:        "market_gtc",
	ReasonInvalidPrice:     "invalid_price",
	ReasonInvalidQty:       "invalid_qty",
	ReasonUnexpectedField:  "unexpected_field",
	ReasonDuplicateOrderID: "duplicate_order_id",
	ReasonUnknownOrder:     "unknown_order",
	ReasonFOKUnfillable:    "fok_unfillable",
	ReasonUserCancel:       "user_cancel",
	ReasonIOCRemainder:     "ioc_remainder",
	ReasonOperatorCancel:   "operator_cancel",
	ReasonSelfTrade:        "self_trade",
	ReasonAmended:          "amended",
	ReasonWouldTrade:       "would_trade",
	ReasonInvalidStopPrice: "invalid_stop_price",
	ReasonStopReached:      "stop_reached",
	ReasonAmendMismatch:    "amend_mismatch",
}

// String returns the snake_case code, such as "invalid_price", or "Reason(n)"
// for an unknown value.
func (r Reason) String() string { return enumString(reasonNames[:], r, "Reason") }
