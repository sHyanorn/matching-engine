package auth

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

func TestParseAndAccount(t *testing.T) {
	a1, a2, b := NewKey(), NewKey(), NewKey()
	file := strings.Join([]string{
		"# account 7 is moving to a new key",
		Line(7, a1),
		"",
		"   " + Line(7, a2) + "  ",
		Line(4294967295, b),
	}, "\n")
	keys, err := Parse(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		key  Key
		want engine.Account
		ok   bool
	}{
		{"old key", a1, 7, true},
		{"new key", a2, 7, true},
		{"highest account", b, 4294967295, true},
		{"unknown key", NewKey(), 0, false},
		{"zero key", Key{}, 0, false},
	} {
		if got, ok := keys.Holder(tc.key); got != tc.want || ok != tc.ok {
			t.Errorf("%s: Holder = %d, %v; want %d, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	// A hash of a key is not a key.
	sum := sha256.Sum256(a1[:])
	if _, ok := keys.Account(Key(sum)); ok {
		t.Error("the hash of a key was taken for the key")
	}
}

func TestParseRefuses(t *testing.T) {
	k := NewKey()
	line := Line(1, k)
	hash := strings.Fields(line)[1]
	for _, tc := range []struct {
		name, file, want string
	}{
		{"empty", "", "no key"},
		{"comments only", "# none yet\n\n", "no key"},
		{"account 0", "0 " + hash, "from 1 to 4294967295"},
		{"account too large", "4294967296 " + hash, "from 1 to 4294967295"},
		{"negative account", "-1 " + hash, "from 1 to 4294967295"},
		{"account not a number", "alice " + hash, "from 1 to 4294967295"},
		{"short hash", "1 " + hash[:63], "64"},
		{"long hash", "1 " + hash + "0", "64"},
		{"hash not hex", "1 " + strings.Repeat("g", 64), "not hex"},
		{"missing hash", "1", "want 2 fields, ACCOUNT SHA256, got 1"},
		{"extra field", line + " extra", "want 2 fields, ACCOUNT SHA256, got 3"},
		{"hash twice", line + "\n" + Line(2, k), "line 2: the hash of line 1 again"},
		{"bad line after good", line + "\n\n1 x", "line 3"},
		{"fields exchanged", hash + " 1", "the first field is no account"},
	} {
		_, err := Parse(strings.NewReader(tc.file))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), hash[:16]) {
			t.Errorf("%s: err = %v, which gives the hash away", tc.name, err)
		}
	}
}

func TestKeyText(t *testing.T) {
	k := NewKey()
	if got, err := ParseKey(k.String()); err != nil || got != k {
		t.Fatalf("ParseKey(String()) = %x, %v; want %x", got, err, k)
	}
	if got, err := ParseKey(strings.ToUpper(k.String())); err != nil || got != k {
		t.Fatalf("upper case: %x, %v", got, err)
	}
	for _, s := range []string{"", k.String()[:63], k.String() + "0", strings.Repeat("z", 64), " " + k.String()[1:]} {
		if _, err := ParseKey(s); err == nil {
			t.Errorf("ParseKey(%q) took it", s)
		}
	}
	if a, b := NewKey(), NewKey(); a == b {
		t.Error("two new keys are equal")
	}
}

func TestFiles(t *testing.T) {
	dir := t.TempDir()
	k := NewKey()
	keyFile := filepath.Join(dir, "client.key")
	if err := os.WriteFile(keyFile, []byte("\n"+k.String()+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadKeyFile(keyFile); err != nil || got != k {
		t.Fatalf("ReadKeyFile = %x, %v", got, err)
	}
	keysFile := filepath.Join(dir, "keys")
	if err := os.WriteFile(keysFile, []byte(Line(3, k)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	keys, err := Load(keysFile)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := keys.Account(k); !ok || p.Account != 3 {
		t.Fatalf("Account = %+v, %v", p, ok)
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		t.Error("Load of a missing file worked")
	}
	if err := os.WriteFile(keysFile, []byte("3 xyz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(keysFile); err == nil || !strings.Contains(err.Error(), keysFile) {
		t.Errorf("Load of a bad file: err = %v, want it to name the file", err)
	}
}

func TestLine(t *testing.T) {
	var k Key
	for i := range k {
		k[i] = byte(i)
	}
	// sha256 of the bytes 0x00 to 0x1f, computed apart from this package.
	const want = "12 630dcd2966c4336691125448bbb25b4ff412a49c732db2c8abc1b8581bd710dd"
	if got := Line(12, k); got != want {
		t.Fatalf("Line = %q, want %q", got, want)
	}
}

func BenchmarkAccount(b *testing.B) {
	for _, n := range []int{1, 1000, 10_000} {
		var sb strings.Builder
		var last Key
		for i := 0; i < n; i++ {
			last = NewKey()
			fmt.Fprintln(&sb, Line(engine.Account(i+1), last))
		}
		keys, err := Parse(strings.NewReader(sb.String()))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprintf("keys=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, ok := keys.Account(last); !ok {
					b.Fatal("not found")
				}
			}
		})
	}
}
