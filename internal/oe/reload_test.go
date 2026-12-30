package oe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/auth"
)

// TestRemovedKeyEndsItsConnections: a reload ends the connections that logged
// in with a key it removes, on a session that had answers waiting too, and
// leaves the others. The removed key does not get the session back. Another
// key of the account does, with the answers it missed.
func TestRemovedKeyEndsItsConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	reload := func(keys *auth.Keys, lines ...string) *auth.Keys {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var err error
		if keys == nil {
			keys, err = auth.Load(path)
		} else {
			_, err = keys.Reload()
		}
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	leaked := auth.NewKey()
	stay := []string{auth.Line(auth.Operator, auth.NewKey()), auth.Line(1, testKey)}
	keys := reload(nil, append(stay, auth.Line(1, leaked))...)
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

	reload(keys, stay...)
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

// TestRemovedKeySendsNothing: once a reload has returned, no command of the
// removed key reaches the engine, though its connection still has some.
func TestRemovedKeySendsNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	leaked := auth.NewKey()
	op := auth.Line(auth.Operator, auth.NewKey()) + "\n"
	for range 50 {
		if err := os.WriteFile(path, []byte(op+auth.Line(1, leaked)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		keys, err := auth.Load(path)
		if err != nil {
			t.Fatal(err)
		}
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
		if err := os.WriteFile(path, []byte(op), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := keys.Reload(); err != nil {
			t.Fatal(err)
		}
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
