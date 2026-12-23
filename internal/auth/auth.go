// Package auth holds the keys that orders and cancels need (D060). A key is
// 32 random bytes, which clients write as 64 hex digits. The engine keeps
// only the SHA-256 of each key, with the account the key stands for, in a
// keys file; a client keeps its key in a key file of its own.
package auth

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// KeySize is the length of a key in bytes.
const KeySize = 32

// Key is one client key.
type Key [KeySize]byte

// NewKey returns a key drawn from crypto/rand.
func NewKey() Key {
	var k Key
	_, _ = rand.Read(k[:]) // never fails, and always fills k (crypto/rand)
	return k
}

// String returns k as 64 lower-case hex digits, the form clients present.
func (k Key) String() string { return hex.EncodeToString(k[:]) }

// ParseKey reads a key written as 64 hex digits.
func ParseKey(s string) (Key, error) {
	var k Key
	if len(s) != 2*KeySize {
		return k, fmt.Errorf("auth: a key is %d hex digits, got %d characters", 2*KeySize, len(s))
	}
	if _, err := hex.Decode(k[:], []byte(s)); err != nil {
		return k, errors.New("auth: a key is hex digits only")
	}
	return k, nil
}

// ReadKeyFile reads a client's key file: the key in hex, alone, with any
// white space around it.
func ReadKeyFile(path string) (Key, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Key{}, err
	}
	k, err := ParseKey(string(bytes.TrimSpace(data)))
	if err != nil {
		return k, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// Operator holds the keys of the operator, in place of an account: they open
// the operator's port and no other (D090). No account has this number.
const Operator engine.Account = 0

// operatorWord stands for Operator in a keys file and on a command line.
const operatorWord = "operator"

// HolderName is how a keys file names a, an account or Operator.
func HolderName(a engine.Account) string {
	if a == Operator {
		return operatorWord
	}
	return strconv.FormatUint(uint64(a), 10)
}

// Line returns the line of a keys file for key k of holder a, an account or
// Operator.
func Line(a engine.Account, k Key) string {
	return fmt.Sprintf("%s %x", HolderName(a), sha256.Sum256(k[:]))
}

// ErrNoKeys reports a keys file that lists no key.
var ErrNoKeys = errors.New("auth: keys: no key")

// Keys maps the hashes of configured keys to their accounts. It is not
// changed after it is made, so it is safe for concurrent use.
type Keys struct {
	entries []entry
}

type entry struct {
	sum     [sha256.Size]byte
	account engine.Account
}

// Parse reads a keys file. Each line is "ACCOUNT SHA256": an account from 1
// to 4294967295 or the word operator, then the SHA-256 of a key's 32 bytes
// in 64 hex digits.
// Blank lines and lines that start with # are skipped. An account may have
// several keys, so that a new key can be added before an old one is
// removed. A malformed line, a hash listed twice and a file with no key are
// errors.
func Parse(r io.Reader) (*Keys, error) {
	k := &Keys{}
	seen := make(map[[sha256.Size]byte]int)
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		e, err := parseLine(line)
		if err != nil {
			return nil, fmt.Errorf("auth: keys line %d: %w", n, err)
		}
		if first, dup := seen[e.sum]; dup {
			return nil, fmt.Errorf("auth: keys line %d: the hash of line %d again", n, first)
		}
		seen[e.sum] = n
		k.entries = append(k.entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("auth: keys: %w", err)
	}
	if len(k.entries) == 0 {
		return nil, ErrNoKeys
	}
	return k, nil
}

func parseLine(line string) (entry, error) {
	var e entry
	fields := strings.Fields(line)
	if len(fields) != 2 {
		return e, fmt.Errorf("want 2 fields, ACCOUNT SHA256, got %d", len(fields))
	}
	a, err := ParseHolder(fields[0])
	if err != nil {
		return e, err
	}
	if len(fields[1]) != 2*sha256.Size {
		return e, fmt.Errorf("the hash is %d hex digits, want %d", len(fields[1]), 2*sha256.Size)
	}
	if _, err := hex.Decode(e.sum[:], []byte(fields[1])); err != nil {
		return e, errors.New("the hash is not hex")
	}
	e.account = a
	return e, nil
}

// ParseHolder reads who holds a key: an account number, from 1 to
// 4294967295, or the word operator, for Operator.
func ParseHolder(s string) (engine.Account, error) {
	if s == operatorWord {
		return Operator, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("account %q: want a number from 1 to 4294967295, or operator", s)
	}
	return engine.Account(n), nil
}

// Load reads the keys file at path.
func Load(path string) (*Keys, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read only
	k, err := Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// Account returns the account of key, and false if key is not configured or
// is the operator's, which may not trade.
func (k *Keys) Account(key Key) (engine.Account, bool) {
	a, ok := k.Holder(key)
	return a, ok && a != Operator
}

// IsOperator reports whether key is configured as one of the operator's.
func (k *Keys) IsOperator(key Key) bool {
	a, ok := k.Holder(key)
	return ok && a == Operator
}

// HasOperator reports whether a key of the operator's is configured.
func (k *Keys) HasOperator() bool {
	return slices.ContainsFunc(k.entries, func(e entry) bool { return e.account == Operator })
}

// Holder returns who holds key, an account or Operator, and false if key is
// not configured. It compares the key's hash with every configured hash,
// each in constant time, and goes through all of them whichever matches, so
// how long it takes does not depend on the key presented.
func (k *Keys) Holder(key Key) (engine.Account, bool) {
	sum := sha256.Sum256(key[:])
	var account uint32
	found := 0
	for i := range k.entries {
		e := &k.entries[i]
		eq := subtle.ConstantTimeCompare(sum[:], e.sum[:]) // 1 or 0
		account |= uint32(e.account) & -uint32(eq)
		found |= eq
	}
	return engine.Account(account), found == 1
}
