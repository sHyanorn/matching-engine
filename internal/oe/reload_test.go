package oe

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// TestRemovedKeyEndsItsConnections: a reload ends the connections that logged
// in with a key it removes, on a session that had answers waiting too, and
// leaves the others. The removed key does not get the session back. Another
// key of the account does, with the answers it missed.
func TestRemovedKeyEndsItsConnections(t *testing.T) {
	leaked := auth.NewKey()
	keys, remove := removableKey(t, leaked)
	fe := &fakeEngine{hold: true}
	srv, addr := startServer(t, ServerOptions{Engine: fe, Keys: keys})

	safe := dial(t, addr)
	safe.login()
	thief := dial(t, addr)
	thief.send(Login{Version: Version, Key: leaked})
	f, err := thief.next()
	acc, ok := f.(LoginAccepted)
	if !ok {
		t.Fatalf("Login: %+v, %v", f, err)
	}
	for i, name := range testSymbols {
		thief.expect(Symbol{Index: uint8(i), Name: name})
	}
	thief.send(buyOrder(1))
	waitFor(t, "the order", func() bool { return fe.taken() == 1 })

	remove()
	thief.expectClosed()
	fe.answer(1)
	again := dial(t, addr)
	again.send(Login{Version: Version, Key: leaked, Session: acc.Session, NextServerSeq: 1})
	again.expect(LoginRejected{Reason: RejectBadKey})
	again.expectClosed()

	waitFor(t, "the end of the connection", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.conns) == 1
	})
	safe.send(Ping{ClientSeq: 1})
	safe.expect(Pong{ClientSeq: 1})
	owner := dial(t, addr)
	owner.resume(acc.Session, 1)
	owner.expect(LoginAccepted{Session: acc.Session, NextServerSeq: 1, LastClientSeq: 1})
	owner.expect(answers(1, 1)...)
}

// removableKey returns the keys of a file that lists testKey and key, both of
// account 1. remove takes key out of the file and has it read again.
func removableKey(t *testing.T, key auth.Key) (keys *auth.Keys, remove func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "keys")
	operator := auth.NewKey()
	stay := auth.Line(auth.Operator, operator) + "\n" + auth.Line(1, testKey) + "\n"
	write := func(file string) {
		if err := os.WriteFile(path, []byte(file), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(stay + auth.Line(1, key))
	keys, err := auth.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by, _ := keys.Operator(operator)
	return keys, func() {
		t.Helper()
		write(stay)
		if _, err := keys.Reload(by); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRemovedKeyLeavesTheSession: a frame that the connection of a removed key
// has read already, and takes up after the reload, changes nothing, whichever
// of all types it has. A Logout would end the session for the owner too, who
// can resume it with another key.
func TestRemovedKeyLeavesTheSession(t *testing.T) {
	leaked := auth.NewKey()
	keys, remove := removableKey(t, leaked)
	fe := &fakeEngine{}
	c := attached(t, NewServer(ServerOptions{Engine: fe, Keys: keys, Symbols: testSymbols}))
	c.pass, _ = keys.Account(leaked) // and nothing ends c: it is slow to learn of the reload
	remove()
	types := 0
	for b := range 256 {
		size, known := bodySize(Type(b))
		if !known {
			continue
		}
		types++
		body := make([]byte, size)
		if size > 0 {
			body[0] = 1 // the client_seq that is next, where there is one
		}
		if err := c.handle(Type(b), body); !errors.Is(err, errKeyRemoved) {
			t.Errorf("type %q: %v, want %v", rune(b), err, errKeyRemoved)
		}
	}
	if types < 10 {
		t.Errorf("only %d types of frames were tried", types)
	}
	if ss := c.ss; fe.taken() != 0 || ss.lastClientSeq != 0 || ss.drain != drainNone {
		t.Errorf("the engine took %d commands, and the session has client_seq %d and drain %d; want none of it", fe.taken(), ss.lastClientSeq, ss.drain)
	}
}

// TestRemovedKeySendsNothing: once a reload has returned, no command of the
// removed key reaches the engine, though its connection still has some.
func TestRemovedKeySendsNothing(t *testing.T) {
	leaked := auth.NewKey()
	for range 50 {
		keys, remove := removableKey(t, leaked)
		fe := &fakeEngine{}
		_, addr := startServer(t, ServerOptions{Engine: fe, Keys: keys, MaxUnsent: 1 << 30})
		thief := dial(t, addr)
		var burst []byte
		burst = Login{Version: Version, Key: leaked}.Append(burst)
		for seq := range uint64(5000) {
			burst = buyOrder(seq + 1).Append(burst)
		}
		go func() { _, _ = thief.c.Write(burst) }() // it ends when the connection does
		waitFor(t, "the first orders", func() bool { return fe.taken() > 0 })
		remove()
		then := fe.taken()
		waitFor(t, "the end of the connection", func() bool {
			_, err := thief.c.Read(make([]byte, 64<<10))
			return err != nil
		})
		if n := fe.taken(); n != then {
			t.Fatalf("the engine took %d commands of the removed key after the reload", n-then)
		}
	}
}

// TestRemovedKeyTakesNoSession: clients that log in with a key again and again
// while it is removed do not take the session from the owner, who resumes it
// after the reload with another key.
func TestRemovedKeyTakesNoSession(t *testing.T) {
	for range 20 {
		leaked := auth.NewKey()
		keys, remove := removableKey(t, leaked)
		srv := NewServer(ServerOptions{Engine: &fakeEngine{}, Keys: keys, Symbols: testSymbols})
		c := attached(t, srv)
		ss := c.ss
		close(c.readerDone) // it has no reader that a Login would wait for
		dial := func(key auth.Key) (*conn, error) {
			c := &conn{srv: srv, nc: sinkConn{}, wake: make(chan struct{}, 1), readerDone: make(chan struct{})}
			close(c.readerDone)
			return c, c.login(Login{Version: Version, Key: key, Session: ss.id, NextServerSeq: 1})
		}
		var thieves sync.WaitGroup
		for range 50 {
			thieves.Go(func() {
				for err := error(nil); err == nil; { // each takes the session from the one before
					_, err = dial(leaked)
				}
			})
		}
		remove()
		owner, err := dial(testKey)
		if err != nil {
			t.Fatal(err)
		}
		thieves.Wait()
		ss.mu.Lock()
		if ss.cur != owner {
			t.Error("a Login with the removed key took the session after the reload")
		}
		owner.abortLocked(errEnd) // ends its writer
		ss.mu.Unlock()
		if t.Failed() {
			return
		}
	}
}

// sinkConn is a connection whose client takes everything.
type sinkConn struct{ nullConn }

func (sinkConn) Write(b []byte) (int, error)      { return len(b), nil }
func (sinkConn) SetWriteDeadline(time.Time) error { return nil }

// TestEndedConnectionIsForgotten: a key that stays does not hold the
// connections that it had.
func TestEndedConnectionIsForgotten(t *testing.T) {
	srv, addr := startServer(t, ServerOptions{Engine: &fakeEngine{}, ResumeWindow: time.Millisecond})
	a := dial(t, addr)
	a.login()
	var held weak.Pointer[conn]
	srv.mu.Lock()
	for c := range srv.conns {
		held = weak.Make(c)
	}
	srv.mu.Unlock()
	_ = a.c.Close()
	waitFor(t, "the end of the connection, and nothing that holds it", func() bool {
		runtime.GC()
		return held.Value() == nil
	})
}
