package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestKeygenMakesAKeyAndItsLine(t *testing.T) {
	dir := t.TempDir()
	keyFile, keysFile := filepath.Join(dir, "a.key"), filepath.Join(dir, "keys")
	if err := keygen([]string{"-keys", keysFile, "7", keyFile}, nil); err != nil {
		t.Fatal(err)
	}
	key, err := auth.ReadKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if key == (auth.Key{}) {
		t.Fatal("the key file holds the zero key")
	}
	if got, want := readFile(t, keysFile), auth.Line(7, key)+"\n"; got != want {
		t.Fatalf("keys file %q, want %q", got, want)
	}
	keys, err := auth.Load(keysFile)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := keys.Account(key); !ok || a != 7 {
		t.Fatalf("the engine reads account %d, %v; want 7", a, ok)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(keyFile); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("key file mode %v, %v; want 0600", fi.Mode().Perm(), err)
		}
	}

	// Again: nothing changes.
	keyBefore, keysBefore := readFile(t, keyFile), readFile(t, keysFile)
	if err := keygen([]string{"-keys", keysFile, "7", keyFile}, nil); err != nil {
		t.Fatal(err)
	}
	if readFile(t, keyFile) != keyBefore || readFile(t, keysFile) != keysBefore {
		t.Fatal("a second run changed the files")
	}

	// A second key for the account, added to a file whose last line has
	// no newline.
	if err := os.WriteFile(keysFile, []byte(strings.TrimSuffix(keysBefore, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "b.key")
	if err := keygen([]string{"-keys", keysFile, "7", other}, nil); err != nil {
		t.Fatal(err)
	}
	key2, err := auth.ReadKeyFile(other)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, keysFile), keysBefore+auth.Line(7, key2)+"\n"; got != want {
		t.Fatalf("keys file %q, want %q", got, want)
	}

	// The key of account 7 cannot be listed again for account 8.
	if err := keygen([]string{"-keys", keysFile, "8", keyFile}, nil); err == nil || !strings.Contains(err.Error(), "for account 7, not 8") {
		t.Fatalf("err = %v, want a refusal", err)
	}
}

// TestKeygenKeepsARevokedKeyOut: a key whose line was taken out of the keys
// file is not put back by a keygen that finds its key file (D083), whether
// it is an account's or the operator's. With the key file gone the same
// command makes another key.
func TestKeygenKeepsARevokedKeyOut(t *testing.T) {
	for _, holder := range []engine.Account{2, auth.Operator} {
		t.Run(auth.HolderName(holder), func(t *testing.T) { keepsARevokedKeyOut(t, holder) })
	}
}

func keepsARevokedKeyOut(t *testing.T, holder engine.Account) {
	dir := t.TempDir()
	keyFile, keysFile := filepath.Join(dir, "a.key"), filepath.Join(dir, "keys")
	args := []string{"-keys", keysFile, auth.HolderName(holder), keyFile}
	if err := errors.Join(keygen([]string{"-keys", keysFile, "1", filepath.Join(dir, "b.key")}, nil), keygen(args, nil)); err != nil {
		t.Fatal(err)
	}
	old, err := auth.ReadKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	all := readFile(t, keysFile)
	for _, without := range []string{strings.Replace(all, auth.Line(holder, old)+"\n", "", 1), ""} {
		if err := os.WriteFile(keysFile, []byte(without), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := keygen(args, nil); err == nil || !strings.Contains(err.Error(), keyFile+" holds a key that "+keysFile+" does not list") {
			t.Errorf("err = %v, want a refusal that names both files", err)
		}
		if got := readFile(t, keysFile); got != without {
			t.Errorf("the refused keygen left the keys file as %q, want %q", got, without)
		}
	}
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	if err := keygen(args, nil); err != nil {
		t.Fatal(err)
	}
	keys, err := auth.Load(keysFile)
	if err != nil {
		t.Fatal(err)
	}
	made, err := auth.ReadKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := keys.Holder(made); !ok || a != holder {
		t.Errorf("the new key is of account %d, %v; want %d", a, ok, holder)
	}
	if _, ok := keys.Holder(old); ok || made == old {
		t.Error("the old key is listed again")
	}
}

func TestKeygenPrintsTheLine(t *testing.T) {
	keyFile := filepath.Join(t.TempDir(), "a.key")
	var out bytes.Buffer
	if err := keygen([]string{"4294967295", keyFile}, &out); err != nil {
		t.Fatal(err)
	}
	key, err := auth.ReadKeyFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), auth.Line(4294967295, key)+"\n"; got != want {
		t.Fatalf("printed %q, want %q", got, want)
	}
}

func TestKeygenRefuses(t *testing.T) {
	dir := t.TempDir()
	notKeys := filepath.Join(dir, "not-keys")
	if err := os.WriteFile(notKeys, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	badKey := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(badKey, []byte("abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, "want ACCOUNT KEYFILE"},
		{"one argument", []string{"1"}, "want ACCOUNT KEYFILE"},
		{"account 0", []string{"0", filepath.Join(dir, "x.key")}, "from 1 to 4294967295"},
		{"bad key file", []string{"1", badKey}, "hex digits"},
		{"not a keys file", []string{"-keys", notKeys, "1", filepath.Join(dir, "y.key")}, "not-keys"},
	} {
		if err := keygen(tc.args, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "x.key")); err == nil {
		t.Error("a key file was written for account 0")
	}
}
