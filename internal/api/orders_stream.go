package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// The channel orders of a stream whose handshake presented a key: the fills
// of the account's orders, the triggers of those that were parked and the ends
// of them, on every symbol (D130, D137).

const ordersChannel = "orders"

// maxKeyedMessage is the longest message of a client that presented a key:
// it can come back with a place on each of 10,000 symbols.
const maxKeyedMessage = 1 << 20

// ordersMessage is a message of the channel orders. An error comes as a
// serverMessage.
type ordersMessage struct {
	Type    string         `json:"type"` // subscribed, events, reset, halted or resumed
	Channel string         `json:"channel"`
	Symbol  string         `json:"symbol,omitempty"`
	Place   string         `json:"place,omitempty"` // after all of Events, or where a reset goes on
	Events  []ownEventJSON `json:"events,omitempty"`
	Reason  string         `json:"reason,omitempty"` // of a reset
	// subscribed
	After              *map[string]string `json:"after,omitempty"` // a pointer: no places are {}, not omitted
	HaltedSymbols      []string           `json:"halted_symbols,omitempty"`
	CancelOnDisconnect bool               `json:"cancel_on_disconnect,omitempty"`
}

type ownEventJSON struct {
	Type    string       `json:"type"`               // fill, triggered or order
	TradeID uint64       `json:"trade_id,omitempty"` // of a fill
	OrderID book.OrderID `json:"order_id,omitempty"` // of a fill or a trigger
	*fillJSON
	Order *orderJSON `json:"order,omitempty"`
	TS    int64      `json:"ts"`
}

type fillJSON struct {
	Side      string `json:"side"`
	Price     int64  `json:"price"`
	Qty       int64  `json:"qty"`
	FilledQty int64  `json:"filled_qty"`
	Maker     bool   `json:"maker"`
}

// ordersPump is the channel orders of one stream.
type ordersPump struct {
	follower *engine.Follower
	stop     context.CancelFunc
	done     chan struct{} // closed when the pump has stopped
}

// streamAccount returns the account of the key that the handshake r
// presents, 0 if it presents none, and false if the engine does not have it.
func (s *Server) streamAccount(r *http.Request) (engine.Account, bool) {
	if r.Header.Get("Authorization") == "" {
		return 0, true
	}
	key, ok := bearerKey(r)
	if !ok || s.opts.Keys == nil {
		return 0, false
	}
	return s.opts.Keys.Account(key)
}

// subscribeOrders starts the channel orders as m asks.
func (st *stream) subscribeOrders(m clientMessage) {
	switch {
	case st.account == 0:
		st.sendError("unauthorized", "the channel orders needs a key in the Authorization header of the handshake")
		return
	case st.orders != nil:
		st.sendError("already_subscribed", fmt.Sprintf("already subscribed to %q", ordersChannel))
		return
	}
	var after map[string]engine.Place
	if m.After != nil {
		var err error
		if after, err = parsePlaces(m.After); err != nil {
			st.sendError("invalid_after", err.Error())
			return
		}
	}
	f, err := st.srv.eng.Follow(st.ctx, st.account, after, m.CancelOnDisconnect)
	if err != nil {
		_, code, msg := st.srv.describe(err)
		st.sendError(code, msg)
		return
	}
	ack := ordersMessage{Type: "subscribed", Channel: ordersChannel, CancelOnDisconnect: m.CancelOnDisconnect}
	places, halted := f.Places()
	ack.HaltedSymbols = halted
	if after == nil {
		written := make(map[string]string, len(places))
		for symbol, p := range places {
			written[symbol] = formatPlace(p)
		}
		ack.After = &written
	}
	ctx, stop := context.WithCancel(st.ctx)
	st.orders = &ordersPump{follower: f, stop: stop, done: make(chan struct{})}
	st.send(ack)
	go st.pumpOrders(ctx, st.orders)
	go st.pingUntil(ctx)
}

// unsubscribeOrders ends the channel orders as its client asks, so its open
// orders stay.
func (st *stream) unsubscribeOrders() {
	if st.orders == nil {
		st.sendError("not_subscribed", fmt.Sprintf("not subscribed to %q", ordersChannel))
		return
	}
	if err := st.orders.follower.Close(); err != nil {
		_, code, msg := st.srv.describe(err)
		st.sendError(code, msg)
		return
	}
	st.orders.stop()
	<-st.orders.done
	st.orders = nil
	st.send(serverMessage{Type: "unsubscribed", Channel: ordersChannel})
}

// pumpOrders sends what p's follower tells. It ends with ctx, and unless the
// client unsubscribed before that, its stream has broken.
func (st *stream) pumpOrders(ctx context.Context, p *ordersPump) {
	defer close(p.done)
	defer p.follower.Broke()
	for {
		n, err := p.follower.Next(ctx)
		if errors.Is(err, engine.ErrClosed) {
			st.close(shuttingDown)
		}
		if err != nil {
			return
		}
		msgs := make([]ordersMessage, 0, 3)
		if last := len(n.Events) - 1; last >= 0 {
			// In one message, as most of what an event costs is its message
			// (D134).
			msg := ordersMessage{Type: "events", Place: formatPlace(n.Events[last].Place)}
			for i := range n.Events {
				msg.Events = append(msg.Events, toOwnEventJSON(&n.Events[i]))
			}
			msgs = append(msgs, msg)
		}
		if n.Lost != nil {
			msgs = append(msgs, ordersMessage{Type: "reset", Reason: resetReason(n.Lost), Place: formatPlace(n.Place)})
		}
		switch {
		case n.Halted:
			msgs = append(msgs, ordersMessage{Type: "halted"})
		case n.Resumed:
			msgs = append(msgs, ordersMessage{Type: "resumed"})
		}
		for _, msg := range msgs {
			msg.Channel, msg.Symbol = ordersChannel, n.Symbol
			if !st.send(msg) {
				return
			}
		}
	}
}

// pingUntil sees to it that a network which no longer carries anything ends
// the stream: it pings the client, and closes the connection if no answer
// comes within the write timeout. By default that is after 10 s, with a ping
// every 5 s.
func (st *stream) pingUntil(ctx context.Context) {
	timeout := st.srv.opts.WriteTimeout
	for {
		select {
		case <-time.After(timeout / 2):
		case <-ctx.Done():
			return
		}
		pinging, cancel := context.WithTimeout(context.Background(), timeout)
		err := st.conn.Ping(pinging)
		cancel()
		if err != nil {
			st.close(noPong) // nothing if the connection has ended already
			return
		}
	}
}

func toOwnEventJSON(e *engine.AccountEvent) ownEventJSON {
	if f := e.Fill; f.TradeID != 0 {
		return ownEventJSON{Type: "fill", TradeID: f.TradeID, OrderID: f.Order, TS: e.Timestamp, fillJSON: &fillJSON{
			Side: f.Side.String(), Price: int64(f.Price),
			Qty: int64(f.Qty), FilledQty: int64(f.Filled), Maker: f.Maker,
		}}
	}
	if e.Triggered != 0 {
		return ownEventJSON{Type: "triggered", OrderID: e.Triggered, TS: e.Timestamp}
	}
	o := toOrderJSON(e.Order)
	return ownEventJSON{Type: "order", TS: e.Timestamp, Order: &o}
}

func resetReason(lost error) string {
	switch {
	case errors.Is(lost, engine.ErrEventsDropped):
		return "dropped"
	case errors.Is(lost, engine.ErrUnknownSymbol):
		return "unknown_symbol"
	}
	return "unknown_place"
}

// A place is written as the number of the account's last event on the
// symbol and the sum that goes with it: "18:1730000000000000000".

func formatPlace(p engine.Place) string {
	if p.N == 0 {
		return ""
	}
	return strconv.FormatUint(p.N, 10) + ":" + strconv.FormatUint(p.Sum, 10)
}

// parsePlaces reads the places a client comes back with, by symbol.
func parsePlaces(data json.RawMessage) (map[string]engine.Place, error) {
	var written map[string]string
	if err := json.Unmarshal(data, &written); err != nil || written == nil {
		return nil, errors.New("after must be an object that gives the last place you have of each symbol; leave it out to begin now")
	}
	places := make(map[string]engine.Place, len(written))
	for symbol, s := range written {
		n, sum, _ := strings.Cut(s, ":")
		var p engine.Place
		var err1, err2 error
		p.N, err1 = strconv.ParseUint(n, 10, 64)
		p.Sum, err2 = strconv.ParseUint(sum, 10, 64)
		if err1 != nil || err2 != nil || p.N == 0 {
			return nil, fmt.Errorf("the place %q of %s is none the engine gave; leave out a symbol you have none of", s, symbol)
		}
		places[symbol] = p
	}
	return places, nil
}
