// Package auth holds the keys that orders and cancels need (D060). A key is
// 32 random bytes, which clients write as 64 hex digits. The engine keeps
// only the SHA-256 of each key, with the account the key stands for, in a
// keys file; a client keeps its key in a key file of its own.
package auth

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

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

var (
	// ErrNoKeys reports a keys file that lists no key.
	ErrNoKeys = errors.New("auth: keys: no key")
	// ErrNoOperator reports a keys file that Reload refuses, as nobody could
	// ask for the next one.
	ErrNoOperator = errors.New("auth: keys: no key of the operator's")
	// ErrRemoved reports a Reload that was asked for with a key that another
	// one has removed.
	ErrRemoved = errors.New("auth: the key was removed")
)

// Keys maps the hashes of configured keys to who holds them. Reload replaces
// them while they are in use, and all methods are safe for concurrent use.
type Keys struct {
	path      string // of the keys file, for Reload
	passes    atomic.Pointer[passes]
	reloading sync.Mutex
}

type passes map[[sha256.Size]byte]*Pass

// Pass is one configured key and who holds it, for as long as it is
// configured (D145).
type Pass struct {
	Account engine.Account // or Operator

	ctx    context.Context // ends when a Reload has removed the key
	remove context.CancelFunc
	using  sync.RWMutex // read-locked from Use to Done
}

func newPass(a engine.Account) *Pass {
	p := &Pass{Account: a}
	p.ctx, p.remove = context.WithCancel(context.Background())
	return p
}

// Context ends when the key is removed. What a connection does with the key
// for longer than one request has to end with it.
func (p *Pass) Context() context.Context { return p.ctx }

// Use reports whether the key is still configured. If it is, a Reload that
// removes it does not return before the caller has called Done. So whatever is
// done between the two is over once the operator is told that the key is gone.
// Use never waits, so who uses the key may wait for another who does.
func (p *Pass) Use() bool {
	if !p.using.TryRLock() {
		return false // only wait locks it, once the key is removed
	}
	if p.ctx.Err() != nil {
		p.using.RUnlock()
		return false
	}
	return true
}

// Done ends a Use that returned true.
func (p *Pass) Done() { p.using.RUnlock() }

// wait returns once every Use so far is done. If the context has ended before,
// no later one succeeds.
func (p *Pass) wait() {
	p.using.Lock()
	defer p.using.Unlock()
}

type entry struct {
	sum     [sha256.Size]byte
	account engine.Account
}

// Parse reads a keys file. Each line is "ACCOUNT SHA256": an account from 1
// to 4294967295 or the word operator, then the SHA-256 of a key's 32 bytes in
// 64 hex digits. Blank lines and lines that start with # are skipped. An
// account may have several keys, so that a new key can be added before an old
// one is removed. A malformed line, a hash listed twice and a file with no
// key are errors.
func Parse(r io.Reader) (*Keys, error) {
	all := passes{}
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
		all[e.sum] = newPass(e.account)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("auth: keys: %w", err)
	}
	if len(all) == 0 {
		return nil, ErrNoKeys
	}
	k := &Keys{}
	k.passes.Store(&all)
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
		// Not err, which quotes the field: in a line written the wrong way
		// round it is the hash, or somebody's key.
		return e, errors.New("the first field is no account: want a number from 1 to 4294967295, or operator")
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
	k.path = path
	return k, nil
}

// Change is what a Reload has changed.
type Change struct {
	Keys, Added, Removed int
	// Keyless are the accounts that had a key before and have none now, in
	// ascending order.
	Keyless []engine.Account
}

// Reload reads the keys file that k was loaded from again (D144). A file that
// Load would refuse, or that has no key of the operator's, changes nothing. A
// key that is no longer in it, or is there for somebody else, is removed: when
// Reload returns, no Use of it is under way and none succeeds any more. A key
// that stays keeps its Pass.
//
// The operator with the pass by asks for it. by may not be in use, as Reload
// can remove its key. If one before has removed it, it gets ErrRemoved.
func (k *Keys) Reload(by *Pass) (Change, error) {
	k.reloading.Lock()
	defer k.reloading.Unlock()
	if by.ctx.Err() != nil { // the Reload before this one removed it
		return Change{}, ErrRemoved
	}
	read, err := Load(k.path)
	if err != nil {
		return Change{}, err
	}
	if !read.HasOperator() {
		return Change{}, fmt.Errorf("%s: %w", k.path, ErrNoOperator)
	}
	old, now := *k.passes.Load(), *read.passes.Load()
	c := Change{Keys: len(now), Added: len(now)}
	var removed []*Pass
	for sum, p := range old {
		if q := now[sum]; q != nil && q.Account == p.Account {
			now[sum] = p
			c.Added--
		} else {
			removed = append(removed, p)
		}
	}
	c.Removed = len(removed)
	k.passes.Store(&now)
	for _, p := range removed {
		p.remove()
	}
	for _, p := range removed {
		p.wait()
	}
	c.Keyless = keyless(removed, now)
	return c, nil
}

// keyless returns the accounts of removed that hold no key in now.
func keyless(removed []*Pass, now passes) []engine.Account {
	lost := map[engine.Account]bool{}
	for _, p := range removed {
		lost[p.Account] = true
	}
	for _, p := range now {
		delete(lost, p.Account)
	}
	return append([]engine.Account{}, slices.Sorted(maps.Keys(lost))...) // never nil, which JSON would write as null
}

// Account returns the pass of key, and false if key is not configured or is
// the operator's, which may not trade.
func (k *Keys) Account(key Key) (*Pass, bool) {
	p, ok := k.pass(key)
	return p, ok && p.Account != Operator
}

// Operator returns the pass of key, and false if key is not configured as one
// of the operator's.
func (k *Keys) Operator(key Key) (*Pass, bool) {
	p, ok := k.pass(key)
	return p, ok && p.Account == Operator
}

// HasOperator reports whether a key of the operator's is configured.
func (k *Keys) HasOperator() bool {
	for _, p := range *k.passes.Load() {
		if p.Account == Operator {
			return true
		}
	}
	return false
}

// Holder returns who holds key, an account or Operator, and false if key is
// not configured.
func (k *Keys) Holder(key Key) (engine.Account, bool) {
	if p, ok := k.pass(key); ok {
		return p.Account, true
	}
	return 0, false
}

// pass looks key up by its hash. How long it takes can tell something of the
// configured hashes at most, and nobody finds a key that NewKey made from its
// hash (D142).
func (k *Keys) pass(key Key) (*Pass, bool) {
	p, ok := (*k.passes.Load())[sha256.Sum256(key[:])]
	return p, ok
}
