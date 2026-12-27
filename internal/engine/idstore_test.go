package engine

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReplaceFileWhileItIsOpen: a backup, or another program, reads a file
// while the engine replaces it, again and again. Each time the file gets its
// new contents, though Windows lets nobody replace a file that is open.
func TestReplaceFileWhileItIsOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "list")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	for name, open := range map[string]func() (*os.File, error){
		"by a backup":        func() (*os.File, error) { return root.Open("list") },
		"by another program": func() (*os.File, error) { return os.Open(path) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := replaceFile(path, []byte("before")); err != nil {
				t.Fatal(err)
			}
			for i := range 10 {
				f, err := open()
				if err != nil {
					t.Fatal(err)
				}
				time.AfterFunc(30*time.Millisecond, func() { _ = f.Close() })
				if err := replaceFile(path, []byte{byte(i)}); err != nil {
					t.Errorf("round %d: %v", i, err)
				}
				time.Sleep(50 * time.Millisecond) // until it is closed
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, []byte{byte(i)}) {
					t.Errorf("round %d: the file has %v, %v", i, got, err)
				}
			}
		})
	}
	t.Run("read all the time", func(t *testing.T) {
		stop, stopped := make(chan struct{}), make(chan struct{})
		var reads int
		failed := map[string]int{}
		go func() {
			defer close(stopped)
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := root.ReadFile("list"); err != nil {
					failed[err.Error()]++
				}
				reads++
			}
		}()
		for i := range 300 {
			if err := replaceFile(path, []byte{byte(i)}); err != nil {
				t.Errorf("round %d: %v", i, err)
			}
		}
		close(stop)
		<-stopped
		if len(failed) > 0 {
			t.Errorf("of %d reads failed: %v", reads, failed)
		}
	})
}
