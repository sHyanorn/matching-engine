package book

// CommandKind says what a Command asks the book to do. The zero value is
// invalid.
type CommandKind uint8

// The command kinds. The numbers are stored in the command log: append new
// kinds, never renumber.
const (
	// CommandNewOrder submits a new order.
	CommandNewOrder CommandKind = 1
	// CommandCancel removes a resting order and its remaining quantity.
	CommandCancel CommandKind = 2
	// CommandOperatorCancel is CommandCancel, asked for by the operator of
	// the venue and not by the order's owner. Only the reason of its event
	// differs.
	CommandOperatorCancel CommandKind = 3
	// CommandAmend gives a resting order another price, another quantity or
	// both.
	CommandAmend CommandKind = 4
)

var commandKindNames = [...]string{CommandNewOrder: "new_order", CommandCancel: "cancel", CommandOperatorCancel: "operator_cancel", CommandAmend: "amend"}

// String returns the snake_case name, such as "new_order", or
// "CommandKind(n)" for an invalid value.
func (k CommandKind) String() string {
	return enumString(commandKindNames[:], k, "CommandKind")
}

// Command is the only input to the book. The engine logs each Command it
// applies verbatim, with OrderID and Timestamp already filled in, next to
// what the engine itself needs to route it, such as the symbol. It is a
// fixed-size value of integers and a boolean (no pointers, strings or
// interfaces), so it goes through a channel and into the log without
// allocating, compares with ==, and is easy to build field by field from fuzz
// input.
//
// Fields used by each Kind:
//
//	Kind             OrderID  Side  Type  TIF                 Price                       Qty
//	CommandNewOrder  new ID   set   set   limit: any          limit: [1, MaxPrice]        [1, MaxQty]
//	                                      market: IOC or FOK  market: 0
//	CommandCancel    target   0     0     0                   0                           0
//	CommandAmend     target   0     0     0                   [1, MaxPrice]               [1, MaxQty]
//
// CommandOperatorCancel uses the fields of CommandCancel. The Qty of an
// amend is the order's new quantity in all, what has traded included. Only a
// new order has an Owner, only it and an amend have AllowSelfTrade, and both
// fields may be left 0. A new order that is a Limit order with GTC or a
// Market order with IOC may have a StopPrice, and so may an amend, for an
// order that is parked: its Price is then 0 if that is a Market order. Every kind uses Timestamp. Every field a Kind does
// not use must be zero, so each valid command has exactly one
// representation, and a later feature can give such a field a meaning
// without changing how old logs replay.
//
// Symbol and client_id are deliberately absent: routing (the symbol) belongs
// to the engine, which records it alongside the Command, and client data to
// the engine and API, which keeps Command free of strings.
type Command struct {
	Kind CommandKind
	Side Side
	Type OrderType
	TIF  TIF

	// Owner is who places the new order, as a number of the caller's, or 0
	// for nobody. An order with an owner does not trade with a resting
	// order of the same owner: when it reaches one it stops, and what is
	// left of it is canceled with [ReasonSelfTrade]. The resting order
	// stays as it is.
	Owner uint32
	// AllowSelfTrade lets the new or amended order, and those it triggers,
	// trade with their owners' too.
	AllowSelfTrade bool

	OrderID OrderID
	Price   Price
	Qty     Qty
	// StopPrice, if it is not 0, parks the new order beside the book until a
	// trade is made at this price or beyond: at or above it for a buy, at or
	// below it for a sell.
	StopPrice Price

	// Timestamp is supplied by the caller (the engine uses Unix nanoseconds)
	// and copied verbatim into the resulting events and Order. The book never
	// reads a clock and never compares timestamps: time priority is the
	// order in which commands are applied, so any value, even a negative or
	// repeated one, is valid.
	Timestamp int64
}

// Validate returns the first stateless problem with c, or [ReasonNone] if c
// is well formed. Checks run in a fixed order, so a command with several
// problems always gets the same reason:
//
//	new order:  kind, order ID, side, type, TIF, market that would rest, TIF of an order with a stop price, price, qty, stop price
//	cancel:     kind, order ID, unexpected field
//	amend:      kind, order ID, unexpected field, price, qty, stop price
//
// Validate knows nothing about book state: a valid new order can still be
// rejected with [ReasonDuplicateOrderID], [ReasonFOKUnfillable],
// [ReasonSelfTrade], [ReasonWouldTrade] or [ReasonStopReached], a valid
// cancel with [ReasonUnknownOrder], and a valid amend with that,
// [ReasonWouldTrade], [ReasonStopReached] or [ReasonAmendMismatch]. The
// engine calls Validate after it has assigned the OrderID (see [OrderID]) and
// neither logs nor applies a command that fails, which the API answers with
// 400. The book calls it again for every command, so the outcome never
// depends on who called it and arbitrary (fuzz) input is safe.
func (c Command) Validate() Reason { return c.validate() }

// validate and those below take c by pointer, for the reason that
// Book.Apply gives.
func (c *Command) validate() Reason {
	switch c.Kind {
	case CommandNewOrder:
		return c.validateNewOrder()
	case CommandCancel, CommandOperatorCancel:
		return c.validateCancel()
	case CommandAmend:
		return c.validateAmend()
	default:
		return ReasonInvalidCommand
	}
}

func (c *Command) validateNewOrder() Reason {
	switch {
	case c.OrderID == 0:
		return ReasonInvalidOrderID
	case !c.Side.Valid():
		return ReasonInvalidSide
	case !c.Type.Valid():
		return ReasonInvalidType
	case !c.TIF.Valid():
		return ReasonInvalidTIF
	case c.Type == Market && c.TIF.rests():
		return ReasonMarketGTC
	case c.StopPrice != 0 && c.TIF != GTC && (c.Type == Limit || c.TIF != IOC):
		return ReasonInvalidTIF
	case c.Type == Limit && (c.Price < 1 || c.Price > MaxPrice),
		c.Type == Market && c.Price != 0:
		return ReasonInvalidPrice
	case c.Qty < 1 || c.Qty > MaxQty:
		return ReasonInvalidQty
	case c.StopPrice < 0 || c.StopPrice > MaxPrice:
		return ReasonInvalidStopPrice
	default:
		return ReasonNone
	}
}

func (c *Command) validateCancel() Reason {
	switch {
	case c.OrderID == 0:
		return ReasonInvalidOrderID
	case c.Side != 0 || c.Type != 0 || c.TIF != 0 || c.Owner != 0 || c.AllowSelfTrade || c.Price != 0 || c.Qty != 0 || c.StopPrice != 0:
		return ReasonUnexpectedField
	default:
		return ReasonNone
	}
}

func (c *Command) validateAmend() Reason {
	switch {
	case c.OrderID == 0:
		return ReasonInvalidOrderID
	case c.Side != 0 || c.Type != 0 || c.TIF != 0 || c.Owner != 0:
		return ReasonUnexpectedField
	case (c.Price < 1 && (c.Price != 0 || c.StopPrice == 0)) || c.Price > MaxPrice:
		return ReasonInvalidPrice
	case c.Qty < 1 || c.Qty > MaxQty:
		return ReasonInvalidQty
	case c.StopPrice < 0 || c.StopPrice > MaxPrice:
		return ReasonInvalidStopPrice
	default:
		return ReasonNone
	}
}
