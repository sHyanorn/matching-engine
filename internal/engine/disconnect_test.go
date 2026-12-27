package engine

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/testclock"
)

// openOf returns how many orders of account a are open on every symbol.
func openOf(t *testing.T, e *Engine, a Account) int {
	t.Helper()
	orders, _, err := e.OpenOrders(t.Context(), a, "", "", 0, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	return len(orders)
}

// rest gives account a and account 9 three orders each on every symbol, one of
// them parked.
func rest(t *testing.T, e *Engine, a Account) {
	t.Helper()
	for _, s := range e.Symbols() {
		for _, a := range []Account{a, 9} {
			for i := range 2 {
				place1(t, e, a, s, book.Buy, book.Price(10+i), 1)
			}
			if _, err := e.PlaceOrder(t.Context(), of(a, stopOrder(s, book.Buy, 500, 500, 1))); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestCancelWhenAStreamBreaks: the open orders of an account are canceled
// when the last of its followers that asked for it breaks. One that did not
// ask does not count, one that is closed leaves the orders open, and no order
// of another account is touched. The followers left are told of each cancel.
func TestCancelWhenAStreamBreaks(t *testing.T) {
	e := newTestEngine(t, Config{Symbols: []string{"A", "B"}})
	rest(t, e, 1)
	watch := follow(t, e, 1, nil, false)
	first, second := follow(t, e, 1, nil, true), follow(t, e, 1, nil, true)
	first.Broke()
	first.Broke()                       // once is enough
	follow(t, e, 1, nil, false).Broke() // did not ask
	if n := openOf(t, e, 1); n != 6 {
		t.Fatalf("%d orders open after one of two streams broke, want 6", n)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	second.Broke() // too late
	if n := openOf(t, e, 1); n != 6 {
		t.Fatalf("%d orders open after the last stream was closed, want 6", n)
	}
	follow(t, e, 1, nil, true).Broke()
	if n, others := openOf(t, e, 1), openOf(t, e, 9); n != 0 || others != 6 {
		t.Fatalf("%d orders open after the last stream broke, and %d of another account; want 0 and 6", n, others)
	}
	for told := 0; told < 6; {
		for _, ev := range next(t, watch).Events {
			if o := ev.Order; o.State != StateCanceled || o.Reason != book.ReasonUserCancel || o.Account() != 1 {
				t.Fatalf("told of %+v, want a cancel in the account's name", ev)
			}
			told++
		}
	}
	nothing(t, watch)
}

// TestCancelAfterTheEngineStops: a copy of the directory, as a kill leaves
// it, has the start cancel the open orders of the accounts that had asked
// for it and whose streams were open. So has a backup. The next start cancels
// nothing more.
func TestCancelAfterTheEngineStops(t *testing.T) {
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir()}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []Account{1, 2, 3} {
		rest(t, e, a)
	}
	var wg sync.WaitGroup
	for _, a := range []Account{1, 2} {
		wg.Go(func() { follow(t, e, a, nil, true) })
	}
	wg.Wait()
	closed := follow(t, e, 3, nil, true)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "b")
	if _, err := Backup(cfg.DataDir, backup); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"kill": copyDir(t, cfg.DataDir), "backup": backup} {
		cfg.DataDir = dir
		for start := range 2 {
			e, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var open [4]int
			for a := range open {
				open[a] = openOf(t, e, Account(a))
			}
			if want := [4]int{0, 6 * start, 0, 6}; open != want {
				t.Errorf("%s, start %d: %v orders open by account, want %v", name, start, open, want)
			}
			if start == 0 {
				rest(t, e, 1) // without a stream
			}
			mustClose(t, e)
		}
	}
	mustClose(t, e)
}

// TestStreamsEndAfterTheEngine: a stream that breaks or is closed after its
// engine has closed leaves the file alone, as the directory can be another
// engine's by then.
func TestStreamsEndAfterTheEngine(t *testing.T) {
	dir := t.TempDir()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	broken, closed := follow(t, e, 1, nil, true), follow(t, e, 2, nil, true)
	mustClose(t, e)
	path := filepath.Join(dir, guardFile)
	if err := os.WriteFile(path, []byte("another engine's"), 0o644); err != nil {
		t.Fatal(err)
	}
	broken.Broke()
	if err := closed.Close(); !errors.Is(err, ErrClosed) {
		t.Errorf("closing a stream after the engine: %v, want ErrClosed", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "another engine's" {
		t.Errorf("the file is %q, %v; want it as another engine wrote it", b, err)
	}
}

// TestDamagedGuardFile: a start is refused, and says why and what to do, if
// the file that names the accounts is damaged. It changes nothing.
func TestDamagedGuardFile(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rest(t, e, 1)
	follow(t, e, 1, nil, true)
	path := filepath.Join(cfg.DataDir, guardFile)
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	for name, bad := range map[string][]byte{"empty": {}, "cut short": good[:4], "another account": append([]byte{good[0] + 1}, good[1:]...)} {
		if err := os.WriteFile(path, bad, 0o644); err != nil {
			t.Fatal(err)
		}
		before := dirContents(t, cfg.DataDir)
		if e, err := New(cfg); !errors.Is(err, ErrCorruptLog) || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "Restore the file") {
			t.Errorf("%s: %v, %v; want a refusal that names the file", name, e, err)
		}
		if after := dirContents(t, cfg.DataDir); !slices.Equal(sortedNames(after), sortedNames(before)) {
			t.Errorf("%s: the refused start left %v, there were %v", name, sortedNames(after), sortedNames(before))
		}
	}
	if err := os.WriteFile(path, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if e, err = New(cfg); err != nil {
		t.Fatal(err)
	}
	if n := openOf(t, e, 1); n != 0 {
		t.Errorf("%d orders open after a start with the file restored", n)
	}
	mustClose(t, e)
}

func sortedNames(files map[string]string) (names []string) {
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// TestGuardFileCannotBeWritten: a follower that asks for the cancels is
// refused while the file cannot be written, and one that has asked cannot be
// closed as if it had not.
func TestGuardFileCannotBeWritten(t *testing.T) {
	dir := t.TempDir()
	e := newTestEngine(t, Config{Symbols: []string{"A"}, DataDir: dir})
	rest(t, e, 1)
	asked := follow(t, e, 1, nil, true)
	inTheWay := filepath.Join(dir, guardFile+".tmp")
	if err := os.Mkdir(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	if f, err := e.Follow(t.Context(), 2, nil, true); err == nil {
		t.Fatalf("a follower %+v whose account is not on disk", f)
	}
	if err := asked.Close(); err == nil {
		t.Fatal("closed, and the file still names the account")
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	place1(t, e, 9, "A", book.Sell, 11, 1)
	if n := next(t, asked); len(n.Events) != 2 || len(e.guard.accounts) != 1 {
		t.Fatalf("after the failures: %+v, and %v is known of accounts, want account 1 alone", n, e.guard.accounts)
	}

	// Another stream asks, and before it is refused the one that has asked
	// breaks. That was the last one.
	if err := os.Mkdir(inTheWay, 0o755); err != nil {
		t.Fatal(err)
	}
	e.guard.saving.Lock()
	refused := make(chan error, 1)
	go func() {
		_, err := e.Follow(t.Context(), 1, nil, true)
		refused <- err
	}()
	waitFor(t, "the other stream to ask", func() bool {
		e.guard.mu.Lock()
		defer e.guard.mu.Unlock()
		return e.guard.accounts[1].asking+e.guard.accounts[1].streams == 2
	})
	broken := make(chan struct{})
	go func() {
		defer close(broken)
		asked.Broke()
	}()
	waitFor(t, "the orders to be canceled", func() bool { return openOf(t, e, 1) == 0 })
	e.guard.saving.Unlock()
	if err := <-refused; err == nil {
		t.Error("a second stream was not refused while the file cannot be written")
	}
	<-broken
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	follow(t, e, 1, nil, true).Broke()
	if list := guardList(t, dir); len(list) != 0 {
		t.Fatalf("the file names %v, want nobody", list)
	}
}

// TestALaterBreakIsKept: when the cancels for a break are done, the file goes
// on naming an account that has come back and broken again meanwhile.
func TestALaterBreakIsKept(t *testing.T) {
	clock := testclock.New(nil)
	dir := t.TempDir()
	e := newTestEngine(t, Config{Symbols: []string{"A"}, DataDir: dir, Clock: clock.Now})
	t.Cleanup(clock.ReleaseAll) // before the engine's cleanup, which waits for A
	rest(t, e, 1)
	f := follow(t, e, 1, nil, true)
	stalled, release := clock.Stall()
	var breaking sync.WaitGroup
	breaking.Go(f.Broke)
	<-stalled // on the first cancel
	later := e.lastIssued.Load() + 1
	e.guard.change(1, func(s *guarded) { s.broken = later })
	release()
	breaking.Wait()
	if list := guardList(t, dir); list[1] != later {
		t.Errorf("the file names %v, want the later break of account 1, up to order %d", list, later)
	}
}

// guardList returns what the file in dir says: up to which order ID number a
// start cancels, by account.
func guardList(t *testing.T, dir string) map[Account]uint64 {
	t.Helper()
	g, err := loadGuard(nil, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	list := map[Account]uint64{}
	for a, s := range g.accounts {
		list[a] = s.last()
	}
	return list
}

// TestStreamsThatEndTogether: two streams of an account that both asked for
// the cancels end at the same moment, by an unsubscribe or a break. Then
// nobody follows it any more, and the file must not name it, or the next
// start cancels its orders. If both unsubscribed they stay open.
func TestStreamsThatEndTogether(t *testing.T) {
	dir := t.TempDir()
	e := newTestEngine(t, Config{Symbols: []string{"A"}, DataDir: dir})
	leave := func(f *Follower) {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	// Others take the lock all the time, so that the two get it in turns.
	stop := make(chan struct{})
	var others sync.WaitGroup
	defer others.Wait()
	defer close(stop)
	for range 4 {
		others.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					e.guard.change(9, func(*guarded) {})
				}
			}
		})
	}
	for name, second := range map[string]func(*Follower){"both unsubscribe": leave, "one breaks": (*Follower).Broke} {
		for round := range 100 {
			place1(t, e, 1, "A", book.Buy, 10, 1)
			first, other := follow(t, e, 1, nil, true), follow(t, e, 1, nil, true)
			var ending sync.WaitGroup
			ending.Go(func() { leave(first) })
			ending.Go(func() { second(other) })
			ending.Wait()
			if list := guardList(t, dir); len(list) != 0 {
				t.Fatalf("%s, round %d: the file names %v, want nobody", name, round, list)
			}
			if name == "both unsubscribe" && openOf(t, e, 1) == 0 {
				t.Fatalf("%s, round %d: the orders are canceled", name, round)
			}
		}
	}
}

// TestKillWhileOrdersAreCanceled: an account's stream breaks, and the engine
// is killed before it has canceled all orders. The next start cancels those
// from before the break, and no order that the account was answered after it,
// parked or not.
// It is the same if the account has come back meanwhile and unsubscribed, and
// if it has come back and broken again it is the later break that counts. An
// engine that lives on does the same.
func TestKillWhileOrdersAreCanceled(t *testing.T) {
	clock := testclock.New(nil)
	cfg := Config{Symbols: []string{"A", "B"}, DataDir: t.TempDir(), Clock: clock.Now}
	e := newTestEngine(t, cfg)
	t.Cleanup(clock.ReleaseAll) // before the engine's cleanup, which waits for A
	rest(t, e, 1)
	first := follow(t, e, 1, nil, true)
	stalled, release := clock.Stall()
	var breaking sync.WaitGroup
	breaking.Go(first.Broke)
	<-stalled // on the first cancel, on A
	file := func(what string, up func(uint64) bool) {
		t.Helper()
		waitFor(t, "the file to have "+what+" canceled at a start", func() bool {
			e.guard.saving.Lock() // Windows lets nobody read a file that is being replaced
			defer e.guard.saving.Unlock()
			return up(guardList(t, cfg.DataDir)[1])
		})
	}
	upTo := func(id book.OrderID) func(uint64) bool {
		return func(last uint64) bool { return last == layout16.counter(id) }
	}
	everything := func(last uint64) bool { return last == allOrders }
	killed := func(when string, want ...book.OrderID) {
		t.Helper()
		copied := cfg
		copied.DataDir, copied.Clock = copyDir(t, cfg.DataDir), nil
		started, err := New(copied)
		if err != nil {
			t.Fatal(err)
		}
		if got := openIDs(t, started, 1); !slices.Equal(got, want) {
			t.Errorf("killed %s: after the start the orders %d are open, want %d", when, got, want)
		}
		mustClose(t, started)
	}

	before := layout16.orderID(e.lastIssued.Load(), 0)
	file("the orders up to the break", upTo(before))
	parked, err := e.PlaceOrder(t.Context(), of(1, stopOrder("B", book.Buy, 500, 500, 1)))
	if err != nil {
		t.Fatal(err)
	}
	later := parked.OrderID
	killed("after the break", later)

	back := follow(t, e, 1, map[string]Place{}, true) // with places, as without them it asks A
	file("all orders", everything)
	killed("after it came back")
	if err := back.Close(); err != nil {
		t.Fatal(err)
	}
	file("the orders up to the break", upTo(before))
	killed("after it came back and unsubscribed", later)

	breaking.Go(follow(t, e, 1, map[string]Place{}, true).Broke)
	file("the orders up to the second break", upTo(later))
	last := place1(t, e, 1, "B", book.Buy, 10, 1).OrderID
	killed("after the second break", last)

	release()
	breaking.Wait()
	if got := openIDs(t, e, 1); !slices.Equal(got, []book.OrderID{last}) {
		t.Errorf("the orders %d are open after both breaks, want the one placed after them, %d", got, last)
	}
	if list := guardList(t, cfg.DataDir); len(list) != 0 {
		t.Errorf("the file names %v after the cancels, want nobody", list)
	}
}

// openIDs returns the IDs of a's open orders on every symbol.
func openIDs(t *testing.T, e *Engine, a Account) (ids []book.OrderID) {
	t.Helper()
	orders, _, err := e.OpenOrders(t.Context(), a, "", "", 0, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range orders {
		ids = append(ids, o.ID)
	}
	return ids
}
