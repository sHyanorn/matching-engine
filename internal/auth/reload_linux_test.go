package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestReloadsInTurn: one Reload is still reading the old file as the file is
// changed and another Reload is asked for. The old keys of the first do not
// take the place of the new ones.
func TestReloadsInTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	op, old, next := NewKey(), NewKey(), NewKey()
	write(t, path, Line(Operator, op), Line(1, old))
	keys, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	by := held(t, keys, op)
	reload := func() chan error {
		returned := make(chan error, 1)
		go func() {
			_, err := keys.Reload(by)
			returned <- err
		}()
		return returned
	}

	// The first one reads from a pipe, so it goes on until that is closed.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	first := reload()
	pipe, err := os.OpenFile(path, os.O_WRONLY, 0) // waits until it is read
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(pipe, "%s\n%s\n", Line(Operator, op), Line(1, old)); err != nil {
		t.Fatal(err)
	}
	write(t, path+".new", Line(Operator, op), Line(1, next))
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	second := reload()
	select {
	case err := <-second: // it did not wait for the first one
		second <- err
	case <-time.After(200 * time.Millisecond): // it does, or needs longer, and then this finds no fault
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}
	for _, returned := range []chan error{first, second} {
		if err := <-returned; err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := keys.Holder(old); ok {
		t.Error("the old key is configured again")
	}
	if _, ok := keys.Holder(next); !ok {
		t.Error("the new key is not configured")
	}
}
