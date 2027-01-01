package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// write replaces the keys file at path, as an operator's editor does.
func write(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func held(t *testing.T, k *Keys, key Key) *Pass {
	t.Helper()
	p, ok := k.pass(key)
	if !ok {
		t.Fatal("a key of the file is not configured")
	}
	return p
}

// TestReload: a key that is gone from the file, or that it gives to somebody
// else, ends; one that stays keeps its pass, on which connections wait; and
// of the accounts that are asked for those without a key are named.
func TestReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	op, stays, leaked, moved, last, added := NewKey(), NewKey(), NewKey(), NewKey(), NewKey(), NewKey()
	write(t, path, Line(Operator, op), Line(1, stays), Line(1, leaked), Line(2, moved), Line(9, last))
	keys, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by := held(t, keys, op)
	passes := map[string]*Pass{"op": by, "stays": held(t, keys, stays), "leaked": held(t, keys, leaked), "moved": held(t, keys, moved)}
	write(t, path, Line(Operator, op), Line(1, stays), Line(3, moved), Line(4, added))
	c, err := keys.Reload(by)
	if err != nil {
		t.Fatal(err)
	}
	if c.Keys != 4 || c.Added != 2 || c.Removed != 3 {
		t.Errorf("Reload = %+v, want 4 keys, 2 added and 3 removed", c)
	}
	asked := map[engine.Account]bool{9: true, 1: true, 2: true, 3: true, 7: true}
	if got := keys.Keyless(asked); !slices.Equal(got, []engine.Account{2, 7, 9}) || len(asked) != 5 {
		t.Errorf("no key have %v of %v, want 2, 7 and 9", got, asked)
	}
	for name, gone := range map[string]bool{"op": false, "stays": false, "leaked": true, "moved": true} {
		p := passes[name]
		if p.Use() == gone || (p.Context().Err() != nil) != gone {
			t.Errorf("%s: removed is not %v", name, gone)
		}
		if !gone {
			p.Done()
		}
	}
	if held(t, keys, stays) != passes["stays"] {
		t.Error("a key that stays has another pass, so a later reload would not end its connections")
	}
	for name, want := range map[string]struct {
		key     Key
		account engine.Account
		ok      bool
	}{"leaked": {leaked, 0, false}, "last": {last, 0, false}, "moved": {moved, 3, true}, "added": {added, 4, true}} {
		if a, ok := keys.Holder(want.key); a != want.account || ok != want.ok {
			t.Errorf("%s: held by %d, %v; want %d, %v", name, a, ok, want.account, want.ok)
		}
	}
	if c, err := keys.Reload(by); err != nil || c.Added+c.Removed != 0 {
		t.Errorf("the same file again: %+v, %v; want no change", c, err)
	}
}

// TestReloadRefuses: a file that a start would refuse, or that locks the
// operator out, changes nothing, and the error says where without the hash.
func TestReloadRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	op, old, next := NewKey(), NewKey(), NewKey()
	write(t, path, Line(Operator, op), Line(1, old))
	keys, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by, pass, line := held(t, keys, op), held(t, keys, old), Line(2, next)
	for _, tc := range []struct{ name, file, want string }{
		{"cut in a hash", Line(Operator, op) + "\n" + line[:40], "line 2: the hash is 38 hex digits, want 64"},
		{"cut after an account", Line(Operator, op) + "\n2 ", "line 2: want 2 fields"},
		{"emptied", "", ErrNoKeys.Error()},
		{"no operator", line, ErrNoOperator.Error()},
	} {
		write(t, path, tc.file)
		if c, err := keys.Reload(by); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), line[2:10]) || c.Keys != 0 {
			t.Errorf("%s: Reload = %+v, %v; want an error with %q and without the hash", tc.name, c, err, tc.want)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Reload(by); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without the file: %v", err)
	}
	if held(t, keys, old) != pass || pass.Context().Err() != nil {
		t.Error("a refused file ended a key")
	}
	if _, ok := keys.Holder(next); ok {
		t.Error("a refused file added a key")
	}
}

// TestReloadWaitsForUse: Reload tells the users of a key that it is gone, and
// returns once the last one is done. A new use is refused at once meanwhile,
// as the last one may wait for whoever asks, and a new key counts already.
func TestReloadWaitsForUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	op, leaked, next := NewKey(), NewKey(), NewKey()
	write(t, path, Line(Operator, op), Line(1, leaked))
	keys, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by, pass := held(t, keys, op), held(t, keys, leaked)
	if !pass.Use() {
		t.Fatal("a configured key cannot be used")
	}
	write(t, path, Line(Operator, op), Line(1, next))
	returned := make(chan error, 1)
	go func() {
		_, err := keys.Reload(by)
		returned <- err
	}()
	ended, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	select {
	case <-pass.Context().Done():
	case <-ended.Done():
		t.Fatal("the user of a removed key is not told")
	}
	if _, ok := keys.Holder(next); !ok {
		t.Error("the new key waits for the last use of the old one")
	}
	select {
	case err := <-returned:
		t.Fatalf("Reload returned %v while the removed key was in use", err)
	case <-time.After(50 * time.Millisecond):
	}
	again := make(chan bool, 1)
	go func() { again <- pass.Use() }()
	select {
	case ok := <-again:
		if ok {
			t.Error("a removed key can be used while Reload waits")
		}
	case <-ended.Done():
		t.Fatal("Use waits for the Reload that waits for another use")
	}
	pass.Done()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-ended.Done():
		t.Fatal("Reload did not return after the last use")
	}
	if pass.Use() {
		t.Error("a removed key can be used")
	}
}

// TestReloadByARemovedKey: a Reload that an operator's key has asked for, and
// that comes to its turn after another one has removed the key, reads nothing.
func TestReloadByARemovedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	old, next, added := NewKey(), NewKey(), NewKey()
	write(t, path, Line(Operator, old), Line(Operator, next))
	keys, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by := held(t, keys, old)
	write(t, path, Line(Operator, next))
	if _, err := keys.Reload(held(t, keys, next)); err != nil {
		t.Fatal(err)
	}
	write(t, path, Line(Operator, next), Line(1, added))
	if c, err := keys.Reload(by); !errors.Is(err, ErrRemoved) {
		t.Errorf("Reload = %+v, %v; want %v", c, err, ErrRemoved)
	}
	if _, ok := keys.Holder(added); ok {
		t.Error("a removed key had the file read")
	}
}
