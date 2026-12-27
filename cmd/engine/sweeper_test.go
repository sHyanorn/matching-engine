package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// sweeper cancels all open orders of one account again and again while its
// traders go on, and keeps what it was told of that.
type sweeper struct {
	account uint32
	reason  string           // why its orders end
	run     func(p *process) // until the engine is gone
	swept   time.Time        // an order that its trader knew before this has ended
	sweeps  int
	killed  int  // the engine was killed with a stream open that asked for the cancels
	count   int  // the orders that the operator's answers say it canceled
	lost    bool // one of those answers was lost
}

// operatorSweeper has the operator cancel the orders of account.
func (f *floor) operatorSweeper(account uint32) *sweeper {
	s := &sweeper{account: account, reason: "operator_cancel"}
	s.run = func(p *process) {
		for {
			time.Sleep(time.Duration(10+s.sweeps%5*10) * time.Millisecond)
			asked := time.Now()
			res := postTo(f.operator.client, p.ops+"/v1/operator/cancel", fmt.Sprintf(`{"account":%d}`, account))
			if res.err != nil {
				s.lost = true
				return
			}
			var answer struct{ Canceled *int }
			if res.status != http.StatusOK || json.Unmarshal(res.body, &answer) != nil || answer.Canceled == nil {
				why := fmt.Sprintf("cancel: %d %s", res.status, res.body)
				f.operator.failed.Store(&why)
				return
			}
			s.swept, s.count, s.sweeps = asked, s.count+*answer.Canceled, s.sweeps+1
		}
	}
	return s
}

// streamSweeper has streams of account that ask for cancel_on_disconnect, one
// after the other. It cuts up to three of them, and the kill the last one.
func (f *floor) streamSweeper(account uint32) *sweeper {
	s := &sweeper{account: account, reason: "user_cancel"}
	r := rand.New(rand.NewPCG(5, 17))
	client := &http.Client{Transport: f.accounts[account-1].Transport} // a stream has no timeout
	s.run = func(p *process) {
		for cuts := r.IntN(4); ; cuts-- {
			conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(p.base, "http")+"/v1/stream", &websocket.DialOptions{HTTPClient: client})
			if err != nil {
				return
			}
			if err = conn.Write(context.Background(), websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"],"cancel_on_disconnect":true}`)); err == nil {
				_, _, err = conn.Read(context.Background()) // subscribed
			}
			if err != nil {
				_ = conn.CloseNow()
				return
			}
			gone := make(chan struct{})
			go func() {
				defer close(gone)
				for err == nil {
					_, _, err = conn.Read(context.Background())
				}
			}()
			var cut <-chan time.Time // never, for the last one
			if cuts > 0 {
				cut = time.After(time.Duration(10+r.IntN(50)) * time.Millisecond)
			}
			killed := false
			select {
			case <-gone:
				killed = true
			case <-cut:
			}
			s.swept, s.sweeps = time.Now(), s.sweeps+1
			_ = conn.CloseNow()
			<-gone
			if killed {
				s.killed++
				return
			}
		}
	}
	return s
}

// checkSweeper finds out which orders s has canceled: its traders are not
// told. None is open that a trader knew when the last cancel that has to be
// done began, or the last stream broke, and the operator was told the number
// of those it canceled.
func (f *floor) checkSweeper(t *testing.T, base string, s *sweeper) {
	t.Helper()
	open := map[uint64]bool{}
	for _, o := range listOrders(t, f.accounts[s.account-1], base) {
		open[o.OrderID] = true
	}
	n := 0
	for _, w := range f.traders {
		if w.account != s.account {
			continue
		}
		for _, o := range w.orders {
			if o.status() == "open" && !open[o.id] {
				var got orderStatus
				decode(t, get(t, w.client, orderURL(base, o.id)), &got)
				if got.Status == "canceled" && got.Reason == s.reason {
					o.canceled, o.reason = true, s.reason
					o.events++
				}
			}
			if o.reason == s.reason {
				n++
			}
			if open[o.id] && o.known.Before(s.swept) {
				t.Errorf("order %d is open; it was there %v before all of account %d were canceled for %s", o.id, s.swept.Sub(o.known), s.account, s.reason)
			}
		}
	}
	if s.reason == "operator_cancel" && (n < s.count || (n > s.count && !s.lost)) {
		t.Errorf("%d orders of account %d were canceled for the operator, whose answers say %d; one was lost: %v", n, s.account, s.count, s.lost)
	}
}
