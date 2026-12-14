package engine

import (
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dirContents maps each file in dir to its contents.
func dirContents(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(entries))
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = string(b)
	}
	return files
}

// TestEngineRefusesLogV2 starts on the data directory of an engine of
// version 2 logs, whose IDs hold the symbol in 8 bits. The engine refuses
// it, says what to remove, and leaves the directory as it was (D064). The
// same commands in version 3 start, so the version alone is the cause.
func TestEngineRefusesLogV2(t *testing.T) {
	symbols := []string{"X", "Y", "Z", "A"}
	for _, c := range []struct {
		name, log string
		refused   bool
	}{{"version 2", logV2, true}, {"version 3", logV3, false}} {
		data, err := hex.DecodeString(c.log)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		for name, b := range map[string][]byte{"A.log": data, "LOCK": nil} {
			if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := (idStore{path: filepath.Join(dir, "ids")}).store(1 << 20); err != nil {
			t.Fatal(err)
		}
		before := dirContents(t, dir)
		e, err := New(Config{Symbols: symbols, DataDir: dir})
		if !c.refused {
			if err != nil {
				t.Fatalf("%s: New: %v", c.name, err)
			}
			mustClose(t, e)
			continue
		}
		if err == nil {
			mustClose(t, e)
		}
		if err == nil || !strings.Contains(err.Error(), "command log version 2, this engine reads 3") ||
			!strings.Contains(err.Error(), "remove the *.log files from the data directory and keep its ids file") {
			t.Fatalf("%s: New err = %v, want a refusal that says what to remove", c.name, err)
		}
		if after := dirContents(t, dir); !maps.Equal(after, before) {
			t.Fatalf("%s: the directory changed: %d files before, %d after", c.name, len(before), len(after))
		}
	}
}

// TestEngineRefusesOtherIDLayout refuses a version 3 log whose IDs hold
// the symbol in other than 16 bits.
func TestEngineRefusesOtherIDLayout(t *testing.T) {
	data, err := hex.DecodeString(logV3)
	if err != nil {
		t.Fatal(err)
	}
	data[len(logMagic)+4] = 8 // the header's ID symbol bits
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "A.log"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := New(Config{Symbols: []string{"X", "Y", "Z", "A"}, DataDir: dir})
	if err == nil {
		mustClose(t, e)
	}
	if err == nil || !strings.Contains(err.Error(), "symbol in 8 bits, this engine uses 16") {
		t.Fatalf("New err = %v, want a refusal of the ID layout", err)
	}
}
