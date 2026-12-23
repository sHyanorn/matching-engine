package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
)

// tradesOf returns the trades in results, numbered as their answers number
// them, without the accounts, which no answer to an order gives.
func tradesOf(results []Result) []Trade {
	var trades []Trade
	for _, r := range results {
		id := r.FirstTrade
		for _, e := range r.Events {
			if e.Kind == book.EventTrade {
				trades = append(trades, Trade{ID: id, Seq: e.Seq, Timestamp: e.Timestamp, Taker: e.OrderID, Maker: e.MakerID, Price: e.Price, Qty: e.Qty, TakerSide: e.Side})
				id++
			}
		}
	}
	return trades
}

// withoutAccounts returns trades as tradesOf does.
func withoutAccounts(trades []Trade) []Trade {
	trades = slices.Clone(trades)
	for i := range trades {
		trades[i].TakerAccount, trades[i].MakerAccount = 0, 0
	}
	return trades
}

// TestTradesNumberedAcrossRestarts: random traffic over two symbols, with a
// restart from snapshots after each part. Each symbol's trades count from 1
// without a gap, in the answers and to a subscriber, and the engine holds
// the newest of them, as many as Config.Trades, also after a restart under
// another limit.
func TestTradesNumberedAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	symbols := []string{"A", "B"}
	cfg := Config{Symbols: symbols, DataDir: t.TempDir(), SegmentSize: 8 << 10}
	gens := []*traffic{newTraffic("A", 0, layout16, 1), newTraffic("B", 1, layout16, 2)}
	all := make([][]Trade, 2)
	for _, limit := range []int{1500, 1500, 300, 2000} {
		cfg.Trades = limit
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		for i, s := range symbols {
			sub, err := e.Subscribe(ctx, s, 10_000, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := sub.Snapshot.LastTrade; got != uint64(len(all[i])) {
				t.Fatalf("%s: a new subscriber is told of %d trades, want %d", s, got, len(all[i]))
			}
			before, last, err := e.LastTrades(ctx, s, 10_000)
			if err != nil || last != uint64(len(all[i])) || !slices.Equal(withoutAccounts(before), all[i][len(all[i])-len(before):]) || (len(all[i]) > 0 && len(before) < 300) {
				t.Fatalf("%s: %d trades up to %d after the start, %v; want the newest of %d", s, len(before), last, err, len(all[i]))
			}
			results, err := gens[i].send(e, 4000)
			if err != nil {
				t.Fatal(err)
			}
			made := tradesOf(results)
			all[i] = append(all[i], made...)
			for n, tr := range all[i] {
				if tr.ID != uint64(n+1) {
					t.Fatalf("%s: trade %d has ID %d", s, n+1, tr.ID)
				}
			}
			sub.Close()
			var pushed []Result
			for u := range sub.C {
				pushed = append(pushed, Result{Events: u.Events, FirstTrade: u.FirstTrade})
			}
			if !slices.Equal(tradesOf(pushed), made) {
				t.Fatalf("%s: the subscriber was sent other trades than the answers hold", s)
			}

			n := len(all[i])
			held, last, err := e.LastTrades(ctx, s, 10_000)
			if err != nil || last != uint64(n) || !slices.Equal(withoutAccounts(held), all[i][n-len(held):]) || len(held) > limit || len(held) < min(limit, len(made)) {
				t.Fatalf("%s: %d trades held up to %d, %v; want up to %d of %d", s, len(held), last, err, limit, n)
			}
			oldest := uint64(n - len(held)) // the trade before the oldest held
			if got, _, err := e.Trades(ctx, s, oldest, 10); err != nil || !slices.Equal(withoutAccounts(got), all[i][oldest:oldest+10]) {
				t.Fatalf("%s: 10 trades after %d: %+v, %v", s, oldest, got, err)
			}
			var dropped *TradesDroppedError
			if oldest > 0 {
				if got, _, err := e.Trades(ctx, s, oldest-1, 10); !errors.As(err, &dropped) || dropped.Oldest != oldest+1 || len(got) != 0 {
					t.Fatalf("%s: trades after %d: %d and %v, want none and the oldest %d", s, oldest-1, len(got), err, oldest+1)
				}
			}
			if _, _, err := e.Trades(ctx, s, uint64(n)+1, 10); !errors.Is(err, ErrUnknownTrade) {
				t.Fatalf("%s: trades after %d of %d: %v, want ErrUnknownTrade", s, n+1, n, err)
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
	files, err := scanDir(cfg.DataDir, symbols)
	if err != nil {
		t.Fatal(err)
	}
	if len(files[0].snaps) == 0 || files[0].snaps[0] == 0 {
		t.Fatal("no snapshot was taken")
	}
}

// testDir copies testdata/name into a new directory and returns it.
func testDir(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	for name, b := range dirContents(t, filepath.Join("testdata", name)) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// snapshot1Dir is a copy of testdata/snapshot1. The engine before snapshot version 2 made it, with a clock that
// stamped hours. On BTC-USD account 1 rested 65536, a sell of 5 at 100
// named open-1, in hour 1, and 131072, a sell of 3 at 101 named gone-1, in
// hour 2; account 2's buy of 2 at 100 named fill-1 filled against the first
// in hour 3, and account 1 canceled gone-1 in hour 30. The snapshot covers
// these four commands. After it, in hour 31, account 2's buy of 1 at 100
// named fill-2 filled.
func snapshot1Dir(t *testing.T) string {
	t.Helper()
	return testDir(t, "snapshot1")
}

// TestSnapshotVersion1Opens: a data directory with a snapshot of version 1
// opens with its orders, and its trades are numbered from the first one
// after the snapshot, the same on every start.
func TestSnapshotVersion1Opens(t *testing.T) {
	ctx := context.Background()
	cfg := Config{Symbols: []string{"BTC-USD", "ETH-USD"}, DataDir: snapshot1Dir(t), SegmentSize: 200, SyncInterval: -1, sealAtSize: true}
	var want []Trade
	for start := range 3 {
		e, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if st, ok, err := e.Order(ctx, 65536); err != nil || !ok || st.Remaining != book.Qty(2-start) || st.ClientID != "open-1" {
			t.Fatalf("start %d: order 65536 %+v, %v, %v; want %d of 5 left", start, st, ok, err, 2-start)
		}
		got, last, err := e.LastTrades(ctx, "BTC-USD", 10)
		if err != nil {
			t.Fatal(err)
		}
		if start == 0 {
			want = withoutAccounts(got)
			if last != 1 || len(got) != 1 || got[0].ID != 1 || got[0].Taker != 262144 || got[0].Maker != 65536 {
				t.Fatalf("trades %+v up to %d, want the one after the snapshot as number 1", got, last)
			}
		}
		if !slices.Equal(withoutAccounts(got), want) {
			t.Fatalf("start %d: trades %+v, want %+v", start, got, want)
		}
		if start < 2 {
			o := limitOrder("BTC-USD", book.Buy, 100, 1)
			o.Account = 2
			r, err := e.PlaceOrder(ctx, o)
			if err != nil || r.FirstTrade != last+1 {
				t.Fatalf("start %d: a new trade is numbered %d, %v; want %d", start, r.FirstTrade, err, last+1)
			}
			want = append(want, tradesOf([]Result{r})...)
			for range 3 { // fill the segment, so that a snapshot of version 2 follows
				if _, err := e.CancelOrder(ctx, 9, 65536); !errors.Is(err, ErrUnknownOrder) {
					t.Fatal(err)
				}
			}
		}
		waitSnapshots(t, e)
		mustClose(t, e)
	}
	files, err := scanDir(cfg.DataDir, cfg.Symbols)
	if err != nil {
		t.Fatal(err)
	}
	if snaps := files[0].snaps; len(snaps) != 1 || snaps[0] <= 4 {
		t.Fatalf("snapshots %v, want one after the version 1 snapshot of 4 records", snaps)
	}
}
