package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// The operator's routes (D090). They are served on a port of their own, and
// only to keys the keys file gives to the operator.

// maxWait is the longest a request may wait for a trade, in seconds.
const maxWait = 60

// OperatorHandler returns the handler for the operator's port. Handler
// serves none of its routes.
func (s *Server) OperatorHandler() http.Handler {
	mux := http.NewServeMux()
	s.handle(mux, "GET /v1/operator/trades/{symbol}", s.operator(s.settledTrades))
	s.handle(mux, "POST /v1/operator/cancel", s.operator(s.cancelOpen))
	s.handle(mux, "POST /v1/operator/halt", s.operator(s.halt(true)))
	s.handle(mux, "POST /v1/operator/resume", s.operator(s.halt(false)))
	return withJSONErrors(mux)
}

// operator lets a request through to h only if it presents a key of the
// operator's. Any other gets the answer of a trading route without a key.
func (s *Server) operator(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if key, ok := bearerKey(r); !ok || s.opts.Keys == nil || !s.opts.Keys.IsOperator(key) {
			unauthorized(w)
			return
		}
		h(w, r)
	}
}

// settledTrades answers the trades after the one its after parameter names,
// each with both accounts, once they are on disk (D091). With none yet it
// waits for one for the seconds of its wait parameter.
func (s *Server) settledTrades(w http.ResponseWriter, r *http.Request) {
	q, ok := query(w, r, "after", "limit", "wait")
	if !ok {
		return
	}
	limit, ok := pageLimit(w, q)
	if !ok {
		return
	}
	after, err := strconv.ParseUint(q.Get("after"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_after", "after must be the trade_id of the last trade you have, or 0 for none")
		return
	}
	wait := 0
	if v := q.Get("wait"); v != "" {
		if wait, err = strconv.Atoi(v); err != nil || wait < 0 || wait > maxWait {
			writeError(w, http.StatusBadRequest, "invalid_wait", fmt.Sprintf("wait must be 0 to %d seconds", maxWait))
			return
		}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(s.stop, cancel)() // see BeginShutdown
	symbol := r.PathValue("symbol")
	page, err := s.eng.SettledTrades(ctx, symbol, after, limit, time.Duration(wait)*time.Second)
	extendWriteDeadline(w, r)
	if err != nil {
		s.writeTradesError(w, err)
		return
	}
	res := settledResponse{Symbol: symbol, Trades: make([]settledJSON, len(page.Trades)), LastTradeID: page.Last, OldestTradeID: page.Oldest}
	for i, t := range page.Trades {
		res.Trades[i] = settledJSON{tradeJSON: toTradeJSON(t), TakerAccount: t.TakerAccount, MakerAccount: t.MakerAccount}
	}
	writeJSON(w, http.StatusOK, res)
}

// cancelRequest names the orders to cancel. The fields are raw, so that one
// given as null is told from one left out: a program that has lost its
// account number must not cancel everyone's orders.
type cancelRequest struct {
	Account json.RawMessage `json:"account"`
	Symbol  json.RawMessage `json:"symbol"`
}

var cancelFields = jsonNames(cancelRequest{})

// cancelOpen cancels every order that is open on arrival, of an account, on
// a symbol, or of an account on a symbol (D092).
func (s *Server) cancelOpen(w http.ResponseWriter, r *http.Request) {
	var req cancelRequest
	if !decodeBody(w, r, &req, cancelFields) {
		return
	}
	var account engine.Account
	if req.Account != nil && (json.Unmarshal(req.Account, &account) != nil || account == 0) {
		writeError(w, http.StatusBadRequest, "invalid_account", "account must be a number from 1 to 4294967295, or left out for every account on symbol")
		return
	}
	var symbol string
	if req.Symbol != nil && (json.Unmarshal(req.Symbol, &symbol) != nil || symbol == "") {
		writeError(w, http.StatusBadRequest, "bad_request", "symbol must be a symbol, or left out for every symbol of account")
		return
	}
	if account == 0 && symbol == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "name an account, a symbol or both")
		return
	}
	n, err := 0, engine.ErrClosed
	if !s.stopping.Load() { // see BeginShutdown
		n, err = s.eng.CancelOpen(r.Context(), account, symbol)
		extendWriteDeadline(w, r)
	}
	s.opts.Logger.Info("the operator canceled open orders", "account", account, "symbol", symbol, "canceled", n, "err", err)
	if err != nil {
		status, code := engineStatus(err)
		b := cancelFailure{Canceled: n}
		b.Error.Code, b.Error.Message = code, err.Error()
		writeJSON(w, status, b)
		return
	}
	writeJSON(w, http.StatusOK, cancelResponse{Canceled: n})
}

type cancelResponse struct {
	Canceled int `json:"canceled"`
}

// cancelFailure is an error after some of the orders may have been canceled.
type cancelFailure struct {
	errorBody
	Canceled int `json:"canceled"`
}

type haltRequest struct {
	Symbol string `json:"symbol"`
}

var haltFields = jsonNames(haltRequest{})

type haltResponse struct {
	Symbol string `json:"symbol"`
	Halted bool   `json:"halted"`
}

// halt stops new orders on a symbol, or lets them through again (D093).
func (s *Server) halt(halt bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req haltRequest
		if !decodeBody(w, r, &req, haltFields) {
			return
		}
		err := engine.ErrClosed
		if !s.stopping.Load() { // see BeginShutdown
			err = s.eng.Halt(r.Context(), req.Symbol, halt)
			extendWriteDeadline(w, r)
		}
		s.opts.Logger.Info("the operator halted or resumed a symbol", "symbol", req.Symbol, "halted", halt, "err", err)
		if err != nil {
			s.writeEngineError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, haltResponse{Symbol: req.Symbol, Halted: halt})
	}
}

type settledResponse struct {
	Symbol        string        `json:"symbol"`
	Trades        []settledJSON `json:"trades"`
	LastTradeID   uint64        `json:"last_trade_id"`
	OldestTradeID uint64        `json:"oldest_trade_id"`
}

type settledJSON struct {
	tradeJSON
	TakerAccount engine.Account `json:"taker_account"`
	MakerAccount engine.Account `json:"maker_account"`
}
