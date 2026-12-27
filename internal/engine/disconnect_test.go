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
	if n := next(t, asked); len(n.Events) != 2 || len(e.guard.streams) != 1 {
		t.Fatalf("after the failures: %+v, and %v streams that asked, want those of account 1", n, e.guard.streams)
	}
	asked.Broke()
	if n := openOf(t, e, 1); n != 0 {
		t.Fatalf("%d orders open after the stream broke", n)
	}
	list, err := loadGuard(e, dir, nil)
	if err != nil || len(list.listed) != 0 {
		t.Fatalf("the file names %v, %v; want nobody", list, err)
	}
}
