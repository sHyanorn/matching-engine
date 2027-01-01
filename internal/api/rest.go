package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

const (
	maxBodyBytes = 4 << 10
	defaultDepth = 20
	maxDepth     = 1000
	defaultPage  = 100
	maxPage      = 1000
)

var (
	orderFields = jsonNames(orderRequest{})
	amendFields = jsonNames(amendRequest{})
)

func (s *Server) placeOrder(w http.ResponseWriter, r *http.Request, pass *auth.Pass) {
	var req orderRequest
	if !decodeBody(w, r, &req, orderFields) {
		return
	}
	if strings.ContainsRune(req.ClientID, utf8.RuneError) { // what JSON cannot say becomes one, so two client_ids can look the same
		writeError(w, http.StatusBadRequest, "invalid_client_id", "client_id must be UTF-8 text without U+FFFD")
		return
	}
	if !use(w, pass) {
		return
	}
	defer pass.Done()
	// Unknown names stay zero, and validation reports them (D008).
	side, _ := book.ParseSide(req.Side)
	typ, _ := book.ParseOrderType(req.Type)
	tif, _ := book.ParseTIF(req.TIF)
	if req.TIF == "" {
		switch typ {
		case book.Limit:
			tif = book.GTC
		case book.Market:
			tif = book.IOC
		}
	}
	var res engine.Result
	err := engine.ErrClosed
	if !s.stopping.Load() { // see BeginShutdown
		res, err = s.eng.PlaceOrder(r.Context(), engine.NewOrder{
			Account: pass.Account, Symbol: req.Symbol, Side: side, Type: typ, TIF: tif,
			Price: book.Price(req.Price), StopPrice: book.Price(req.StopPrice), Qty: book.Qty(req.Qty), ClientID: req.ClientID,
		})
		extendWriteDeadline(w, r)
	}
	s.countOrder(req.Symbol, res, err)
	s.writeResult(w, res, err)
}

func (s *Server) cancelOrder(w http.ResponseWriter, r *http.Request, pass *auth.Pass) {
	id, ok := pathOrderID(w, r)
	if !ok || !use(w, pass) {
		return
	}
	defer pass.Done()
	var res engine.Result
	err := engine.ErrClosed
	if !s.stopping.Load() { // see BeginShutdown
		res, err = s.eng.CancelOrder(r.Context(), pass.Account, id)
		extendWriteDeadline(w, r)
	}
	out := cancelOutcome(res, err)
	s.countCancel(id, out)
	s.writeOutcome(w, id, out, res, err)
}

func (s *Server) amendOrder(w http.ResponseWriter, r *http.Request, pass *auth.Pass) {
	id, ok := pathOrderID(w, r)
	if !ok {
		return
	}
	var req amendRequest
	if !decodeBody(w, r, &req, amendFields) || !use(w, pass) {
		return
	}
	defer pass.Done()
	var res engine.Result
	err := engine.ErrClosed
	if !s.stopping.Load() { // see BeginShutdown
		res, err = s.eng.AmendOrder(r.Context(), engine.Amend{
			Account: pass.Account, OrderID: id, Price: book.Price(req.Price), StopPrice: book.Price(req.StopPrice), Qty: book.Qty(req.Qty), Number: req.Amend,
		})
		extendWriteDeadline(w, r)
	}
	out := amendOutcome(res, err)
	s.countAmend(id, out, res.Trades)
	s.writeOutcome(w, id, out, res, err)
}

// writeOutcome answers a cancel or an amend of order id that ended with out.
func (s *Server) writeOutcome(w http.ResponseWriter, id book.OrderID, out outcome, res engine.Result, err error) {
	switch out {
	case finished:
		writeOrderError(w, http.StatusConflict, "order_finished", fmt.Sprintf("order %d is %v", id, res.Status.State), id)
	case unknown:
		// The same answer for any order the account cannot change, so it
		// shows nothing about other accounts' orders (D061).
		writeError(w, http.StatusNotFound, "unknown_order", fmt.Sprintf("order %d is unknown", id))
	case rejected:
		s.writeEngineError(w, err) // the order is as it was
	default:
		s.writeResult(w, res, err)
	}
}

// extendWriteDeadline gives a command's reply the server's whole write
// timeout from now. net/http starts that timeout once it has read the
// request, and a command that waited longer in its queue is still applied,
// so its result must still reach the client (D020).
func extendWriteDeadline(w http.ResponseWriter, r *http.Request) {
	if hs, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && hs.WriteTimeout > 0 {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(hs.WriteTimeout))
	}
}

// writeResult answers a command: with its order and events, with the
// engine's error, or with both if it took effect, now or when it was sent
// before (D123), and its log has failed.
func (s *Server) writeResult(w http.ResponseWriter, res engine.Result, err error) {
	switch {
	case err != nil && (len(res.Events) > 0 || res.Status.ID != 0):
		s.writeAppliedFailure(w, err, res)
	case errors.Is(err, engine.ErrOrderFinished), errors.Is(err, engine.ErrClientIDReused):
		status, code, msg := s.describe(err)
		writeOrderError(w, status, code, msg, res.OrderID)
	case err != nil:
		s.writeEngineError(w, err)
	default:
		writeJSON(w, http.StatusOK, orderResponse{Order: toOrderJSON(res.Status), Events: toEventsJSON(res.Events, res.FirstTrade)})
	}
}

// outcome is how a command ended. Its metric label and, for a cancel or an
// amend, its HTTP status both follow from it, so neither hangs on the other's
// spelling.
type outcome uint8

const (
	applied  outcome = iota + 1 // the book accepted the order, or amended or canceled it
	rejected                    // the book rejected the new order or the amend
	finished                    // the order to amend or cancel had already finished
	unknown                     // the engine does not know the order to amend or cancel
	stale                       // the amend's number is not the next
	invalid                     // the new order or the amend failed validation
	busy                        // the symbol's queue was full
	halted                      // the operator has halted the symbol of the new order or the amend
	retried                     // the client_id names an earlier order, which answers the new one, or the order is as the amend asks
	failed                      // anything else: shutdown, a log failure, a bug
)

// The result labels of matching_engine_orders_total,
// matching_engine_amends_total and matching_engine_cancels_total.
var (
	orderLabels  = map[outcome]string{applied: "accepted", rejected: "rejected", invalid: "invalid", busy: "busy", halted: "halted", retried: "retried", failed: "failed"}
	amendLabels  = map[outcome]string{applied: "amended", rejected: "rejected", finished: "finished", unknown: "unknown", stale: "stale", invalid: "invalid", busy: "busy", halted: "halted", retried: "retried", failed: "failed"}
	cancelLabels = map[outcome]string{applied: "canceled", unknown: "unknown", finished: "finished", busy: "busy", failed: "failed"}
)

// orderOutcome classifies a new order. A command with events reached the
// book, even if its log failed afterwards. One with neither events nor an
// error, or with ErrOrderFinished, was answered by the earlier order its
// client_id names (D063).
func orderOutcome(res engine.Result, err error) outcome {
	switch {
	case len(res.Events) > 0 && res.Events[0].Kind == book.EventRejected:
		return rejected
	case len(res.Events) > 0:
		return applied
	case err == nil, errors.Is(err, engine.ErrOrderFinished), res.Status.ID != 0:
		return retried
	case errors.Is(err, engine.ErrBusy):
		return busy
	case errors.Is(err, engine.ErrClientIDReused), errors.Is(err, engine.ErrTooManyStops):
		return invalid
	case errors.Is(err, engine.ErrHalted):
		return halted
	}
	// engineStatus allocates, so it is asked only here: an order with
	// events is counted on its symbol's goroutine (CountOrder).
	if status, _ := engineStatus(err); status == http.StatusBadRequest {
		return invalid
	}
	return failed
}

// cancelOutcome classifies a cancel. Only a cancel of the account's own
// resting order reaches the book; any other ends with ErrOrderFinished or
// ErrUnknownOrder and no events (D061).
func cancelOutcome(res engine.Result, err error) outcome {
	switch {
	case len(res.Events) > 0:
		return applied
	case errors.Is(err, engine.ErrOrderFinished):
		return finished
	case errors.Is(err, engine.ErrUnknownOrder):
		return unknown
	case errors.Is(err, engine.ErrBusy):
		return busy
	default:
		return failed
	}
}

// amendOutcome classifies an amend. Only one that is the next of the
// account's own resting order reaches the book (D126).
func amendOutcome(res engine.Result, err error) outcome {
	switch {
	case errors.Is(err, engine.ErrWouldTrade), errors.Is(err, engine.ErrStopReached), errors.Is(err, engine.ErrAmendMismatch):
		return rejected
	case errors.Is(err, engine.ErrAmendStale):
		return stale
	case errors.Is(err, engine.ErrOrderFinished):
		return finished
	case errors.Is(err, engine.ErrUnknownOrder):
		return unknown
	}
	return orderOutcome(res, err)
}

// CountOrder counts a new order for symbol that ended with events and err,
// and the trades it made, those of the orders it triggered too. REST requests
// and OE1 commands are both counted here, so a result means the same over
// either. An order for a symbol that is not configured is not counted.
// CountOrder does not block, and allocates nothing for an order with events.
func (s *Server) CountOrder(symbol string, events []book.Event, trades int, err error) {
	s.countOrder(symbol, engine.Result{Events: events, Trades: trades}, err)
}

func (s *Server) countOrder(symbol string, res engine.Result, err error) {
	c := s.metrics.symbols[symbol]
	if c == nil {
		return
	}
	c.orders[orderOutcome(res, err)].Inc()
	c.trades.Add(float64(res.Trades))
}

// CountAmend counts an amend of order id that ended with events, the order's
// status and err, and the trades it made, as CountOrder counts an order. As
// with a cancel, an ID the engine has not issued is not counted.
func (s *Server) CountAmend(id book.OrderID, events []book.Event, trades int, status engine.OrderStatus, err error) {
	s.countAmend(id, amendOutcome(engine.Result{Events: events, Status: status}, err), trades)
}

func (s *Server) countAmend(id book.OrderID, out outcome, trades int) {
	if symbol, issued := s.eng.SymbolOf(id); issued {
		c := s.metrics.symbols[symbol]
		c.amends[out].Inc()
		c.trades.Add(float64(trades))
	}
}

// CountCancel counts a cancel of order id that ended with events, the
// order's status and err, as CountOrder counts an order. A cancel of an ID
// the engine has not issued is not counted (D019).
func (s *Server) CountCancel(id book.OrderID, events []book.Event, status engine.OrderStatus, err error) {
	s.countCancel(id, cancelOutcome(engine.Result{Events: events, Status: status}, err))
}

func (s *Server) countCancel(id book.OrderID, out outcome) {
	if symbol, issued := s.eng.SymbolOf(id); issued {
		s.metrics.symbols[symbol].cancels[out].Inc()
	}
}

func (s *Server) getOrder(w http.ResponseWriter, r *http.Request, pass *auth.Pass) {
	if _, ok := query(w, r); !ok {
		return
	}
	id, ok := pathOrderID(w, r)
	if !ok || !use(w, pass) {
		return
	}
	defer pass.Done()
	st, found, err := s.eng.Order(r.Context(), id)
	switch {
	case err != nil:
		s.writeEngineError(w, err)
	case !found || st.Account() != pass.Account:
		// Another account's order is answered as one that does not exist
		// (D061).
		writeError(w, http.StatusNotFound, "unknown_order", fmt.Sprintf("order %d is unknown", id))
	default:
		writeJSON(w, http.StatusOK, toOrderJSON(st))
	}
}

// listOrders answers one page of the account's open orders. next names the
// last order of the page by its symbol and the Seq of the event that rested
// it: a place that outlives the order and a restart (D077).
func (s *Server) listOrders(w http.ResponseWriter, r *http.Request, pass *auth.Pass) {
	q, ok := query(w, r, "symbol", "limit", "after")
	if !ok {
		return
	}
	limit, ok := pageLimit(w, q)
	if !ok || !use(w, pass) {
		return
	}
	defer pass.Done()
	symbol, after := q.Get("symbol"), q.Get("after")
	var afterSymbol string
	var afterSeq uint64
	if after != "" {
		name, seq, _ := strings.Cut(after, ":")
		n, err := strconv.ParseUint(seq, 10, 64)
		if err != nil || name == "" || (symbol != "" && name != symbol) {
			writeError(w, http.StatusBadRequest, "invalid_after", "after must be the next of the page before, with the same symbol")
			return
		}
		afterSymbol, afterSeq = name, n
	}
	orders, more, err := s.eng.OpenOrders(r.Context(), pass.Account, symbol, afterSymbol, afterSeq, limit)
	if err != nil {
		s.writeEngineError(w, err)
		return
	}
	page := ordersResponse{Orders: make([]orderJSON, len(orders))}
	for i, o := range orders {
		page.Orders[i] = toOrderJSON(o)
	}
	if more {
		last := orders[len(orders)-1]
		page.Next = fmt.Sprintf("%s:%d", last.Symbol, last.RestedSeq)
	}
	writeJSON(w, http.StatusOK, page)
}

// getTrades answers the trades that follow the one its after parameter
// names, or without one the newest. It never leaves a gap: if some of the
// trades are no longer held it answers 410 with the oldest one that is.
func (s *Server) getTrades(w http.ResponseWriter, r *http.Request) {
	q, ok := query(w, r, "after", "limit")
	if !ok {
		return
	}
	limit, ok := pageLimit(w, q)
	if !ok {
		return
	}
	symbol := r.PathValue("symbol")
	var trades []engine.Trade
	var last uint64
	var err error
	if v := q.Get("after"); v == "" {
		trades, last, err = s.eng.LastTrades(r.Context(), symbol, limit)
	} else {
		after, errParse := strconv.ParseUint(v, 10, 64)
		if errParse != nil {
			writeError(w, http.StatusBadRequest, "invalid_after", "after must be a trade_id, or 0 for the first trade")
			return
		}
		trades, last, err = s.eng.Trades(r.Context(), symbol, after, limit)
	}
	if err != nil {
		s.writeTradesError(w, err)
		return
	}
	res := tradesResponse{Symbol: symbol, Trades: make([]tradeJSON, len(trades)), LastTradeID: last}
	for i, t := range trades {
		res.Trades[i] = toTradeJSON(t)
	}
	writeJSON(w, http.StatusOK, res)
}

// writeTradesError answers a request for trades that failed with err.
func (s *Server) writeTradesError(w http.ResponseWriter, err error) {
	var dropped *engine.TradesDroppedError
	if !errors.As(err, &dropped) {
		s.writeEngineError(w, err)
		return
	}
	var b tradesDropped
	b.Error.Code, b.Error.Message, b.Error.OldestTradeID = "trades_dropped", err.Error(), dropped.Oldest
	writeJSON(w, http.StatusGone, b)
}

// query returns the query parameters of r, and writes the error if there is
// one that is not among names, or one twice: without the parameter the answer
// would be that to another question (D195).
func query(w http.ResponseWriter, r *http.Request, names ...string) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	for name, values := range q {
		if !slices.Contains(names, name) {
			err = fmt.Errorf("unknown parameter %q", name)
		} else if len(values) > 1 {
			err = fmt.Errorf("repeated parameter %q", name)
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("%v: this route takes %s", err, cmp.Or(strings.Join(names, ", "), "none")))
		return nil, false
	}
	return q, true
}

// pageLimit parses the query parameter limit, and writes the error if it is
// out of range.
func pageLimit(w http.ResponseWriter, q url.Values) (int, bool) {
	v := q.Get("limit")
	if v == "" {
		return defaultPage, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > maxPage {
		writeError(w, http.StatusBadRequest, "invalid_limit", fmt.Sprintf("limit must be 1 to %d", maxPage))
		return 0, false
	}
	return n, true
}

func (s *Server) getBook(w http.ResponseWriter, r *http.Request) {
	q, ok := query(w, r, "depth")
	if !ok {
		return
	}
	depth := defaultDepth
	if v := q.Get("depth"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxDepth {
			writeError(w, http.StatusBadRequest, "invalid_depth", fmt.Sprintf("depth must be 1 to %d", maxDepth))
			return
		}
		depth = n
	}
	symbol := r.PathValue("symbol")
	d, err := s.eng.Depth(r.Context(), symbol, depth)
	if err != nil {
		s.writeEngineError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, bookResponse{Symbol: symbol, Seq: d.LastSeq, Halted: d.Halted, Bids: toLevelsJSON(d.Bids), Asks: toLevelsJSON(d.Asks)})
}

// decodeBody decodes a body of at most maxBodyBytes holding one JSON
// object into v, and writes the error if it fails. The object's keys must
// be in fields, exactly, and appear once: encoding/json alone would match
// "QTY" to qty and let a repeated key override an earlier one.
func decodeBody(w http.ResponseWriter, r *http.Request, v any, fields map[string]uint) bool {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err == nil {
		err = checkKeys(data, fields)
	}
	if err == nil {
		err = json.Unmarshal(data, v)
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		// The handler's ResponseWriter is wrapped, which hides the hook
		// MaxBytesReader uses to close the connection instead of reading
		// the rest of the body; ask for it here.
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("body is over %d bytes", maxBodyBytes))
	case err != nil:
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		return true
	}
	return false
}

// checkKeys checks that data is one JSON object whose keys are in fields
// and unique. json.Valid checks the syntax first, so the scan only has to
// find where each key and value ends. Decoding each value with a
// json.Decoder instead built a syntax error after every key and scalar
// value, which json.Decoder discards, and cost the engine about 9% of its
// CPU under load (bench-results/m5-opt).
func checkKeys(data []byte, fields map[string]uint) error {
	if !json.Valid(data) {
		return json.Unmarshal(data, new(any)) // the syntax error
	}
	i := skipSpace(data, 0)
	if data[i] != '{' {
		return errors.New("body must be a JSON object")
	}
	var seen uint64
	for i = skipSpace(data, i+1); data[i] != '}'; {
		end := stringEnd(data, i)
		bit, known := fields[string(data[i+1:end-1])]
		if !known && bytes.IndexByte(data[i:end], '\\') >= 0 {
			bit, known = fields[jsonString(data[i:end])]
		}
		switch {
		case !known:
			return fmt.Errorf("unknown field %q", jsonString(data[i:end]))
		case seen&(1<<bit) != 0:
			return fmt.Errorf("repeated field %q", jsonString(data[i:end]))
		}
		seen |= 1 << bit
		colon := skipSpace(data, end)
		i = skipSpace(data, valueEnd(data, skipSpace(data, colon+1)))
		if data[i] == ',' {
			i = skipSpace(data, i+1)
		}
	}
	return nil
}

// jsonString decodes a valid JSON string.
func jsonString(quoted []byte) string {
	var s string
	_ = json.Unmarshal(quoted, &s) // valid, so it decodes
	return s
}

// skipSpace returns the index of the first byte at or after i that is not
// JSON whitespace.
func skipSpace(data []byte, i int) int {
	for i < len(data) && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
		i++
	}
	return i
}

// stringEnd returns the index just past the valid JSON string at data[i].
func stringEnd(data []byte, i int) int {
	for i++; data[i] != '"'; i++ {
		if data[i] == '\\' {
			i++
		}
	}
	return i + 1
}

// valueEnd returns the index just past the valid JSON value at data[i].
func valueEnd(data []byte, i int) int {
	switch data[i] {
	case '"':
		return stringEnd(data, i)
	case '{', '[':
		for depth := 0; ; i++ {
			switch data[i] {
			case '"':
				i = stringEnd(data, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
	}
	for ; i < len(data); i++ { // a number, true, false or null
		switch data[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i
		}
	}
	return i
}

// jsonNames maps the JSON names of a struct's fields to distinct bits, for
// checkKeys.
func jsonNames(v any) map[string]uint {
	t := reflect.TypeOf(v)
	names := make(map[string]uint, t.NumField())
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		names[name] = uint(i)
	}
	return names
}

// pathOrderID parses the {id} path value, and writes the error if it is
// not a positive integer.
func pathOrderID(w http.ResponseWriter, r *http.Request) (book.OrderID, bool) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		writeError(w, http.StatusBadRequest, "invalid_order_id", "order id must be a positive integer")
		return 0, false
	}
	return book.OrderID(id), true
}
