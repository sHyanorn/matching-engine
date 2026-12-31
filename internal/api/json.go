package api

import (
	"encoding/json"
	"fmt"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// The JSON shapes of docs/API.md. Prices and quantities are int64, so a
// number with a fraction, or a string, fails to decode.

type orderRequest struct {
	Symbol    string    `json:"symbol"`
	Side      string    `json:"side"`
	Type      string    `json:"type"`
	TIF       string    `json:"tif"`
	Price     int64     `json:"price"`
	StopPrice stopPrice `json:"stop_price"`
	Qty       int64     `json:"qty"`
	ClientID  string    `json:"client_id"`
}

// amendRequest is an engine.Amend of the order the path names.
type amendRequest struct {
	Price     int64     `json:"price"`
	StopPrice stopPrice `json:"stop_price"`
	Qty       int64     `json:"qty"`
	Amend     uint32    `json:"amend"`
}

// stopPrice is the stop price of a request, 0 if it is left out. A 0 or a null
// that is sent becomes -1, which is refused as any price below 1 is: taken for
// one left out, it would have an order trade at once that is meant to wait
// (D160).
type stopPrice int64

func (p *stopPrice) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, (*int64)(p)); err != nil {
		return fmt.Errorf("stop_price: %w", err)
	}
	if *p == 0 {
		*p = -1
	}
	return nil
}

type orderJSON struct {
	OrderID      book.OrderID `json:"order_id"`
	Symbol       string       `json:"symbol"`
	ClientID     string       `json:"client_id"`
	Side         string       `json:"side"`
	Type         string       `json:"type"`
	TIF          string       `json:"tif"`
	Price        int64        `json:"price"`
	StopPrice    int64        `json:"stop_price,omitempty"`
	Triggered    bool         `json:"triggered,omitempty"`
	Qty          int64        `json:"qty"`
	FilledQty    int64        `json:"filled_qty"`
	RemainingQty int64        `json:"remaining_qty"`
	Amends       uint32       `json:"amends"`
	Status       string       `json:"status"`
	Reason       string       `json:"reason"`
	TS           int64        `json:"ts"`
}

type eventJSON struct {
	Seq     uint64       `json:"seq"`
	TS      int64        `json:"ts"`
	Type    string       `json:"type"`
	OrderID book.OrderID `json:"order_id"`
	MakerID book.OrderID `json:"maker_id,omitempty"`
	TradeID uint64       `json:"trade_id,omitempty"`
	Side    string       `json:"side,omitempty"`
	Price   int64        `json:"price,omitempty"`
	Stop    int64        `json:"stop_price,omitempty"`
	Qty     int64        `json:"qty,omitempty"`
	Reason  string       `json:"reason,omitempty"`
	Last    int64        `json:"last_price,omitempty"` // of the last trade, with the reason stop_reached
	*eventAmend
	*eventLevel
}

// eventAmend is what only an amended event has. It is embedded by pointer, as
// eventLevel is.
type eventAmend struct {
	RemainingQty int64 `json:"remaining_qty"`
	Requeued     bool  `json:"requeued"`
}

// eventLevel is the level an event changed. It is embedded by pointer, so
// its fields appear together, zeros included, or not at all.
type eventLevel struct {
	LevelSide   string `json:"level_side"`
	LevelQty    int64  `json:"level_qty"`
	LevelOrders uint32 `json:"level_orders"`
}

type levelJSON struct {
	Price  int64  `json:"price"`
	Qty    int64  `json:"qty"`
	Orders uint32 `json:"orders"`
}

type orderResponse struct {
	Order  orderJSON   `json:"order"`
	Events []eventJSON `json:"events"`
}

type ordersResponse struct {
	Orders []orderJSON `json:"orders"`
	Next   string      `json:"next,omitempty"`
}

type tradesResponse struct {
	Symbol      string      `json:"symbol"`
	Trades      []tradeJSON `json:"trades"`
	LastTradeID uint64      `json:"last_trade_id"`
}

// tradeJSON has the fields of a trade message on the stream.
type tradeJSON struct {
	TradeID      uint64       `json:"trade_id"`
	BookSeq      uint64       `json:"book_seq"`
	Price        int64        `json:"price"`
	Qty          int64        `json:"qty"`
	TakerSide    string       `json:"taker_side"`
	TakerOrderID book.OrderID `json:"taker_order_id"`
	MakerOrderID book.OrderID `json:"maker_order_id"`
	TS           int64        `json:"ts"`
}

func toTradeJSON(t engine.Trade) tradeJSON {
	return tradeJSON{
		TradeID: t.ID, BookSeq: t.Seq, Price: int64(t.Price), Qty: int64(t.Qty),
		TakerSide: t.TakerSide.String(), TakerOrderID: t.Taker, MakerOrderID: t.Maker, TS: t.Timestamp,
	}
}

// tradesDropped answers a request for trades no longer held.
type tradesDropped struct {
	Error struct {
		Code          string `json:"code"`
		Message       string `json:"message"`
		OldestTradeID uint64 `json:"oldest_trade_id"`
	} `json:"error"`
}

// appliedFailure answers a command that took effect although writing or
// syncing its log record failed: the error, then the order (if any) and
// the events, so the client learns what happened to its order.
type appliedFailure struct {
	errorBody
	Order  *orderJSON  `json:"order,omitempty"`
	Events []eventJSON `json:"events"`
}

type bookResponse struct {
	Symbol string      `json:"symbol"`
	Seq    uint64      `json:"seq"`
	Halted bool        `json:"halted,omitempty"`
	Bids   []levelJSON `json:"bids"`
	Asks   []levelJSON `json:"asks"`
}

// reasonName is r's code, or "" for ReasonNone.
func reasonName(r book.Reason) string {
	if r == book.ReasonNone {
		return ""
	}
	return r.String()
}

// sideName is s's wire name, or "" for no side.
func sideName(s book.Side) string {
	if !s.Valid() {
		return ""
	}
	return s.String()
}

func toOrderJSON(s engine.OrderStatus) orderJSON {
	return orderJSON{
		OrderID: s.ID, Symbol: s.Symbol, ClientID: s.ClientID,
		Side: s.Side.String(), Type: s.Type.String(), TIF: s.TIF.String(),
		Price: int64(s.Price), StopPrice: int64(s.StopPrice), Triggered: s.Triggered, Qty: int64(s.Qty),
		FilledQty: int64(s.Filled), RemainingQty: int64(s.Remaining), Amends: s.Amends,
		Status: s.State.String(), Reason: reasonName(s.Reason), TS: s.Timestamp,
	}
}

// toEventsJSON numbers the trades among evs from firstTrade.
func toEventsJSON(evs []book.Event, firstTrade uint64) []eventJSON {
	trade := firstTrade
	out := make([]eventJSON, len(evs))
	for i, e := range evs {
		out[i] = eventJSON{
			Seq: e.Seq, TS: e.Timestamp, Type: e.Kind.String(), OrderID: e.OrderID, MakerID: e.MakerID,
			Side: sideName(e.Side), Price: int64(e.Price), Stop: int64(e.StopPrice()), Qty: int64(e.Qty), Reason: reasonName(e.Reason),
		}
		switch e.Kind {
		case book.EventTrade:
			out[i].TradeID = trade
			trade++
		case book.EventAmended:
			out[i].MakerID = 0
			out[i].eventAmend = &eventAmend{RemainingQty: int64(e.Remaining()), Requeued: e.Requeued()}
		case book.EventRejected:
			out[i].Price, out[i].Last = 0, int64(e.Price)
		default:
		}
		if e.LevelSide.Valid() {
			out[i].eventLevel = &eventLevel{LevelSide: e.LevelSide.String(), LevelQty: int64(e.LevelQty), LevelOrders: e.LevelOrders}
		}
	}
	return out
}

func toLevelsJSON(lv []book.Level) []levelJSON {
	out := make([]levelJSON, len(lv)) // [] rather than null for an empty side
	for i, l := range lv {
		out[i] = levelJSON{Price: int64(l.Price), Qty: int64(l.Qty), Orders: l.Orders}
	}
	return out
}
