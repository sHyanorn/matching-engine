package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

// asKey adds key to every request.
type asKey struct {
	http.RoundTripper
	key auth.Key
}

func (k asKey) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+k.key.String())
	return k.RoundTripper.RoundTrip(r)
}

// TestCancelNeedsTheOwner: an order is canceled only by the account that
// placed it, over REST and OE1 and after restarts (D061). Account 1 (A)
// rests 10 and account 2 (B) takes 4 of it. B cannot cancel A's order,
// and A cannot cancel B's filled order: each gets the answer for an order
// that does not exist, the book and its Seq stay as they were, and B
// cannot look the order up. After two restarts, which replay B's refused
// cancels, A's order still rests with 6, B's cancel still fails, and A
// cancels the 6.
func TestCancelNeedsTheOwner(t *testing.T) {
	keyB := auth.NewKey()
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(keys, []byte(auth.Line(1, testKey)+"\n"+auth.Line(2, keyB)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	in := start(t, dir, "-oe-addr", "127.0.0.1:0", "-keys", keys)
	clients := func() (a, b *http.Client) {
		tr := &http.Transport{}
		t.Cleanup(tr.CloseIdleConnections)
		return newClient(t, true), &http.Client{Transport: asKey{tr, keyB}, Timeout: 3 * waitFor}
	}
	a, b := clients()

	rest := place(t, a, in.base, orderJSON("sell", 5000, 10, "a"))
	taken := place(t, b, in.base, orderJSON("buy", 5000, 4, "b"))
	if rest.Order.Status != "open" || taken.Order.Status != "filled" {
		t.Fatalf("A's order %+v, B's order %+v; want open and filled", rest.Order, taken.Order)
	}
	aID, bID := rest.Order.OrderID, taken.Order.OrderID
	never := aID << 20 // an ID the engine has not issued
	want := getBook(t, a, in.base)
	if len(want.Asks) != 1 || want.Asks[0].Qty != 6 {
		t.Fatalf("asks %+v, want 6 at 5000", want.Asks)
	}

	// refused checks that c's cancel and lookup of id get the answer for
	// an order that does not exist, with the same body as for never, and
	// that the book has not changed.
	refused := func(what string, base string, c *http.Client, id uint64) {
		t.Helper()
		sameAsNever := func(op string, got, ref outcome) {
			t.Helper()
			wantBody := bytes.ReplaceAll(ref.body, []byte(strconv.FormatUint(never, 10)), []byte(strconv.FormatUint(id, 10)))
			if got.err != nil || got.status != http.StatusNotFound || errorCode(got.body) != "unknown_order" || !bytes.Equal(got.body, wantBody) {
				t.Errorf("%s: %s of order %d: %d %s %v; want 404 %s", what, op, id, got.status, got.body, got.err, wantBody)
			}
		}
		sameAsNever("DELETE", deleteOrder(c, base, id), deleteOrder(c, base, never))
		sameAsNever("GET", getOrder(t, c, base, id), getOrder(t, c, base, never))
		if got := getBook(t, a, base); got.Seq != want.Seq || len(got.Asks) != 1 || got.Asks[0] != want.Asks[0] || len(got.Bids) != 0 {
			t.Errorf("%s: book %+v, want %+v", what, got, want)
		}
	}
	refused("B cancels A's resting order", in.base, b, aID)
	refused("A cancels B's filled order", in.base, a, bID)
	if o := deleteOrder(b, in.base, bID); o.status != http.StatusConflict || errorCode(o.body) != "order_finished" {
		t.Errorf("B cancels its own filled order: %d %s, want 409 order_finished", o.status, o.body)
	}

	// Over OE1, B's cancel of A's order gets the Done of an order that
	// does not exist.
	conn, err := net.Dial("tcp", in.oe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var buf []byte
	dNever := oeDone(t, conn, &buf, 1, oe.Login{Version: oe.Version, Key: keyB}.Append(nil),
		oe.Cancel{ClientSeq: 1, OrderID: book.OrderID(never)}.Append(nil))
	dA := oeDone(t, conn, &buf, 2, oe.Cancel{ClientSeq: 2, OrderID: book.OrderID(aID)}.Append(nil))
	dNever.ServerSeq, dNever.ClientSeq, dNever.OrderID = dA.ServerSeq, dA.ClientSeq, dA.OrderID
	if dA.Status != oe.StatusUnknownOrder || dA != dNever {
		t.Errorf("B cancels A's resting order over OE1: %+v, want %+v", dA, dNever)
	}
	refused("after B's OE1 cancel", in.base, b, aID)

	for restart := 1; restart <= 2; restart++ {
		if err := in.stop(t); err != nil {
			t.Fatalf("run returned %v, want nil", err)
		}
		in = start(t, dir, "-keys", keys)
		a, b = clients()
		var st orderStatus
		decode(t, getOrder(t, a, in.base, aID), &st)
		if st.Status != "open" || st.RemainingQty != 6 || st.FilledQty != 4 {
			t.Fatalf("after restart %d, A's order is %+v; want open with 6 of 10", restart, st)
		}
		refused("restart "+strconv.Itoa(restart), in.base, b, aID)
	}

	var canceled struct {
		Order  orderStatus `json:"order"`
		Events []struct {
			Seq    uint64 `json:"seq"`
			Type   string `json:"type"`
			Qty    int64  `json:"qty"`
			Reason string `json:"reason"`
		} `json:"events"`
	}
	decode(t, deleteOrder(a, in.base, aID), &canceled)
	if o, e := canceled.Order, canceled.Events; o.Status != "canceled" || o.FilledQty != 4 || len(e) != 1 ||
		e[0].Type != "canceled" || e[0].Qty != 6 || e[0].Reason != "user_cancel" || e[0].Seq != want.Seq+1 {
		t.Errorf("A cancels its order: %+v, want 6 canceled with user_cancel at Seq %d", canceled, want.Seq+1)
	}
	if got := getBook(t, a, in.base); len(got.Asks) != 0 || got.Seq != want.Seq+1 {
		t.Errorf("book after A's cancel: %+v", got)
	}
}
