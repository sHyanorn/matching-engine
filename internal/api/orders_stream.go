package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// The channel orders of a stream whose handshake presented a key: the fills
// of the account's orders, the triggers of those that were parked and the ends
// of them, on every symbol (D130, D137).

const ordersChannel = "orders"

// maxKeyedMessage is the longest message of a client that presented a key:
// it can come back with a place on each of 10,000 symbols.
const maxKeyedMessage = 1 << 20

// maxOwnMessage is the longest message of the channel, in bytes. Many
// WebSocket libraries refuse a longer one unless they are told otherwise.
const maxOwnMessage = 32 << 10

// maxListed is how many places a message of the channel has at most, with their
// positions, and how many halted symbols beside them: up to 79, 56 and 35
// bytes each.
const maxListed = 128

// ownBatch is how many messages of the channel go out between two pings. The
// client is sent no more than two such batches before it has answered the
// ping behind the first of them. What it does not take waits in the engine
// instead of the network, so an answer comes from a client that reads slowly
// too (D130).
const ownBatch = 8

// ordersMessage is a message of the channel orders. An error comes as a
// serverMessage. The pointers are nil where the engine does not say it: a
// position of 0 is written, and so are no places, as {}.
type ordersMessage struct {
	Type     string         `json:"type"` // subscribing, subscribed, unsubscribed, events, reset, halted or resumed
	Channel  string         `json:"channel"`
	Symbol   string         `json:"symbol,omitempty"`
	Place    string         `json:"place,omitempty"`    // after all of Events, or where a reset goes on
	Position *int64         `json:"position,omitempty"` // at Place (D157)
	Events   []ownEventJSON `json:"events,omitempty"`
	Reason   string         `json:"reason,omitempty"` // of a reset
	// subscribed, and subscribing before it
	After              *map[string]string `json:"after,omitempty"`
	Positions          *map[string]int64  `json:"positions,omitempty"` // at the places of After
	HaltedSymbols      []string           `json:"halted_symbols,omitempty"`
	CancelOnDisconnect bool               `json:"cancel_on_disconnect,omitempty"` // and unsubscribed, if another stream still asks for it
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

// streamPass returns the pass of the key that the handshake r presents, nil if
// it presents none, and false if the engine does not have it.
func (s *Server) streamPass(r *http.Request) (*auth.Pass, bool) {
	if r.Header.Get("Authorization") == "" {
		return nil, true
	}
	key, ok := bearerKey(r)
	if !ok || s.opts.Keys == nil {
		return nil, false
	}
	return s.opts.Keys.Account(key)
}

// subscribeOrders starts the channel orders as m asks. The channel uses the
// key's pass until it has ended, with its last cancel if its client asked for
// that. So a reload that removes the key answers after that, and the channel
// takes none of the orders that are placed after the answer (D145).
func (st *stream) subscribeOrders(m clientMessage) {
	switch {
	case st.pass == nil:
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
	if !st.pass.Use() {
		return // the stream is closing
	}
	f, err := st.srv.eng.Follow(st.ctx, st.pass.Account, after, m.CancelOnDisconnect)
	if err != nil {
		st.pass.Done()
		_, code, msg := st.srv.describe(err)
		st.sendError(code, msg)
		return
	}
	places, halted := f.Places()
	if after != nil {
		places = nil // it has them
	}
	for _, data := range subscribedMessages(places, halted, m.CancelOnDisconnect) {
		st.sendOwn(outgoing{data: data})
	}
	ctx, stop := context.WithCancel(st.ctx)
	st.orders = &ordersPump{follower: f, stop: stop, done: make(chan struct{})}
	go st.pumpOrders(ctx, st.orders)
	go func() { // by default every 5 s, also while there is nothing to tell
		for answers := true; answers; answers = st.ping(ctx) {
			select {
			case <-time.After(st.srv.opts.WriteTimeout / 2):
			case <-ctx.Done():
			}
		}
	}()
}

// subscribedMessages writes the message subscribed, with the places of a
// client that brought none, nil for one that did. Those that have no room in
// it come before it, in messages subscribing.
func subscribedMessages(places map[string]engine.Place, halted []string, cancelOnDisconnect bool) (msgs [][]byte) {
	symbols := slices.Sorted(maps.Keys(places))
	for {
		m := ordersMessage{Type: "subscribing", Channel: ordersChannel}
		n, h := min(len(symbols), maxListed), min(len(halted), maxListed)
		if places != nil {
			after, positions := make(map[string]string, n), make(map[string]int64, n)
			for _, symbol := range symbols[:n] {
				after[symbol], positions[symbol] = formatPlace(places[symbol]), places[symbol].Position
			}
			m.After, m.Positions = &after, &positions
		}
		m.HaltedSymbols = halted[:h]
		symbols, halted = symbols[n:], halted[h:]
		last := len(symbols)+len(halted) == 0
		if last {
			m.Type, m.CancelOnDisconnect = "subscribed", cancelOnDisconnect
		}
		if msgs = append(msgs, encode(m)); last {
			return msgs
		}
	}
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
	st.send(ordersMessage{Type: "unsubscribed", Channel: ordersChannel, CancelOnDisconnect: st.srv.eng.CancelsOnDisconnect(st.pass.Account)})
}

// pumpOrders sends what p's follower tells, and asks it for more only when the
// client can be sent more. It ends with ctx, and unless the client
// unsubscribed before that, its stream has broken. It ends the use of the pass
// that subscribeOrders began.
func (st *stream) pumpOrders(ctx context.Context, p *ordersPump) {
	defer close(p.done)
	defer st.pass.Done()
	defer p.follower.Broke()
	batches := make(chan struct{}, 2) // a token for each that may go out
	batches <- struct{}{}
	batches <- struct{}{}
	taken := func() {
		if st.ping(ctx) {
			batches <- struct{}{}
		}
	}
	var msgs [][]byte
	for i := 0; ; i++ {
		if i%ownBatch == 0 {
			select {
			case <-batches:
			case <-ctx.Done():
				return
			}
		}
		for len(msgs) == 0 {
			n, err := p.follower.Next(ctx)
			if errors.Is(err, engine.ErrClosed) {
				st.close(shuttingDown)
			}
			if err != nil {
				return
			}
			msgs = newsMessages(&n)
		}
		msg := outgoing{data: msgs[0]}
		if i%ownBatch == ownBatch-1 {
			msg.sent = taken
		}
		if !st.sendOwn(msg) {
			return
		}
		msgs = msgs[1:]
	}
}

// sendOwn queues msg, of the channel orders, whatever waits there.
func (st *stream) sendOwn(msg outgoing) bool {
	msg.own = true
	select {
	case st.out <- msg:
		return true
	case <-st.ctx.Done():
		return false
	}
}

// newsMessages writes n as messages of the channel.
func newsMessages(n *engine.News) [][]byte {
	msgs := eventsMessages(nil, n.Symbol, n.Events)
	add := func(m ordersMessage) {
		m.Channel, m.Symbol = ordersChannel, n.Symbol
		msgs = append(msgs, encode(m))
	}
	if n.Lost != nil {
		m := ordersMessage{Type: "reset", Reason: resetReason(n.Lost), Place: formatPlace(n.Place)}
		if !errors.Is(n.Lost, engine.ErrUnknownSymbol) {
			m.Position = &n.Place.Position
		}
		add(m)
	}
	switch {
	case n.Halted:
		add(ordersMessage{Type: "halted"})
	case n.Resumed:
		add(ordersMessage{Type: "resumed"})
	}
	return msgs
}

// eventsMessages appends to msgs the message that tells evs. They come in one
// message, as most of what an event costs is its message (D134), or in two
// with a half each if it would be longer than maxOwnMessage.
func eventsMessages(msgs [][]byte, symbol string, evs []engine.AccountEvent) [][]byte {
	if len(evs) == 0 {
		return msgs
	}
	last := evs[len(evs)-1].Place
	m := ordersMessage{Type: "events", Channel: ordersChannel, Symbol: symbol, Place: formatPlace(last), Position: &last.Position}
	for i := range evs {
		m.Events = append(m.Events, toOwnEventJSON(&evs[i]))
	}
	data := encode(m)
	if half := len(evs) / 2; len(data) > maxOwnMessage && half > 0 {
		return eventsMessages(eventsMessages(msgs, symbol, evs[:half]), symbol, evs[half:])
	}
	return append(msgs, data)
}

func encode(m ordersMessage) []byte {
	data, err := json.Marshal(m)
	if err != nil {
		panic(err) // it has nothing that JSON cannot write
	}
	return data
}

// ping pings the client and reports whether it answered before ctx ended. If
// it has not after the write timeout, by default 10 s, the network carries
// nothing any more or the client does not read, and ping closes the
// connection.
func (st *stream) ping(ctx context.Context) bool {
	pinging, cancel := context.WithTimeout(context.Background(), st.srv.opts.WriteTimeout)
	defer cancel()
	err := st.conn.Ping(pinging)
	for errors.Is(err, context.DeadlineExceeded) && pinging.Err() == nil {
		// The library gives up after 5 s if a message before it is not
		// written by then.
		err = st.conn.Ping(pinging)
	}
	if ctx.Err() != nil {
		return false // an answer is of no use to a channel that has ended
	}
	if errors.Is(err, context.DeadlineExceeded) {
		st.close(noPong)
	}
	return err == nil // or the connection has ended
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
