package api

import (
	"context"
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
	limit, ok := pageLimit(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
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
