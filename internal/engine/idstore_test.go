package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReplaceFileWhileItIsOpen: a backup has a file open for a moment while
// the engine replaces it. Windows refuses that as long as it is open.
func TestReplaceFileWhileItIsOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, guardFile)
	if err := replaceFile(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(guardFile)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(30*time.Millisecond, func() { _ = f.Close() })
	if err := replaceFile(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
		t.Errorf("the file has %q, %v", got, err)
	}
}
