package engine

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sHyanorn/matching-engine/book"
)

// guardFile names the accounts whose open orders a start is to cancel, in
// ascending order, and up to which one: the account in 4 bytes and the number
// of the last order ID in 8, both little-endian, and at the end a CRC-32C
// (D132).
const guardFile = "disconnect"

// allOrders stands for the number of the last ID in place of any.
const allOrders = math.MaxUint64

// guard cancels all open orders of an account when the last of its Followers
// that asked for it breaks. The accounts stand in a file from before they are
// told so until their orders are canceled, so that a start does it for those
// whose streams broke with the engine.
//
// Each method changes what is known of an account in one step under mu, and
// the file always gets what is known of all of them at one moment. So whatever
// crosses, the file says in the end what the counts say (D132).
type guard struct {
	e      *Engine
	path   string
	logger *slog.Logger

	mu       sync.Mutex
	accounts map[Account]guarded // those with something to cancel
	changes  uint64              // of what the file is to say, so far

	saving sync.Mutex
	saved  uint64 // of changes
}

// guarded is what a guard knows of an account.
type guarded struct {
	asking  int    // Followers that asked, and wait for the file
	streams int    // those that were told so, and have not ended
	broken  uint64 // the last ID issued when the last of streams broke, until the orders up to it are canceled
}

// last returns the number of the last order that a start is to cancel, 0 for
// none.
func (s guarded) last() uint64 {
	if s.asking+s.streams > 0 {
		return allOrders
	}
	return s.broken
}

// loadGuard reads the list in dir. One that is damaged is refused: it may
// name accounts that count on it.
func loadGuard(e *Engine, dir string, logger *slog.Logger) (*guard, error) {
	g := &guard{e: e, path: filepath.Join(dir, guardFile), logger: logger, accounts: map[Account]guarded{}}
	data, err := os.ReadFile(g.path)
	if errors.Is(err, fs.ErrNotExist) {
		return g, nil
	}
	if err == nil && (len(data)%12 != 4 || crc32.Checksum(data[:len(data)-4], castagnoli) != binary.LittleEndian.Uint32(data[len(data)-4:])) {
		err = fmt.Errorf("%w: %s: its length or checksum is wrong", ErrCorruptLog, g.path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: this file names the accounts whose open orders are to be canceled at this start, as their streams asked for it and broke. "+
			"Restore the file. Or remove it, and the orders stay open until you or their owners cancel them", err)
	}
	for ; len(data) > 4; data = data[12:] {
		g.accounts[Account(binary.LittleEndian.Uint32(data))] = guarded{broken: binary.LittleEndian.Uint64(data[4:])}
	}
	return g, nil
}

// save returns once the list is on disk as it is now, or as it is later.
// Those who wait for it at the same time share one write.
func (g *guard) save() error {
	g.mu.Lock()
	wanted := g.changes
	g.mu.Unlock()
	g.saving.Lock()
	defer g.saving.Unlock()
	if g.saved >= wanted {
		return nil
	}
	// Not once closed, as for the ids file: another engine may have the
	// directory by then.
	g.e.mu.RLock()
	defer g.e.mu.RUnlock()
	if g.e.closed {
		return ErrClosed
	}
	var data []byte
	g.mu.Lock()
	changes := g.changes
	for _, a := range slices.Sorted(maps.Keys(g.accounts)) {
		data = binary.LittleEndian.AppendUint32(data, uint32(a))
		data = binary.LittleEndian.AppendUint64(data, g.accounts[a].last())
	}
	g.mu.Unlock()
	data = binary.LittleEndian.AppendUint32(data, crc32.Checksum(data, castagnoli))
	if err := replaceFile(g.path, data); err != nil {
		return fmt.Errorf("engine: the list of accounts whose orders are canceled when their stream breaks: %w", err)
	}
	g.saved = changes
	return nil
}

// change has to change what is known of a, and reports whether the file is to
// say something else now.
func (g *guard) change(a Account, to func(*guarded)) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	was := g.accounts[a]
	is := was
	to(&is)
	g.accounts[a] = is
	if is.last() == 0 {
		delete(g.accounts, a)
	}
	if is.last() == was.last() {
		return false
	}
	g.changes++
	return true
}

// add counts a Follower of a that asked, once a is in the file. Until then it
// is no stream: if the last other one breaks meanwhile, the orders go.
func (g *guard) add(a Account) error {
	g.change(a, func(s *guarded) { s.asking++ })
	err := g.save()
	g.change(a, func(s *guarded) {
		s.asking--
		if err == nil {
			s.streams++
		}
	})
	if err != nil {
		_ = g.save() // another's write can have put a in the file; err is the one to report
	}
	return err
}

// CancelsOnDisconnect reports whether a stream of a has still asked for a's
// open orders to go when it breaks, or has broken and they are going now.
func (e *Engine) CancelsOnDisconnect(a Account) bool {
	e.guard.mu.Lock()
	defer e.guard.mu.Unlock()
	_, asked := e.guard.accounts[a]
	return asked
}

// release forgets a Follower of a that asked, and that its account ended. If
// it was the last one, it returns once the file no longer has all orders of a
// canceled. If that fails, nothing has changed.
func (g *guard) release(a Account) error {
	if !g.change(a, func(s *guarded) { s.streams-- }) {
		return nil
	}
	err := g.save()
	if err != nil {
		g.change(a, func(s *guarded) { s.streams++ })
		_ = g.save() // another's write can have taken a out of the file; err is the one to report
	}
	return err
}

// broke forgets a Follower of a that asked, and whose stream broke. If it was
// the last one, it cancels a's open orders. The file is told at once up to
// which one, so that a start leaves those that a places from now on. After an
// error a stays in the file, and the next start cancels what is left.
func (g *guard) broke(a Account) {
	var last bool
	var issued uint64
	g.change(a, func(s *guarded) {
		if s.streams--; s.streams == 0 {
			last, issued = true, g.e.lastIssued.Load()
			s.broken = issued
		}
	})
	if !last {
		return
	}
	var marking sync.WaitGroup // beside the cancels, which must not wait for the disk
	var unmarked error
	marking.Go(func() { unmarked = g.save() })
	n, err := g.cancel(a, issued)
	marking.Wait()
	if err == nil {
		g.change(a, func(s *guarded) {
			if s.broken == issued { // or a later break has more to cancel
				s.broken = 0
			}
		})
		unmarked = g.save()
	}
	g.logger.Info("an account's stream broke, and its open orders were canceled as it had asked", "account", a, "canceled", n, "err", errors.Join(err, unmarked))
}

// finish cancels the orders that the list names at a start: the streams of
// their accounts broke with the engine, or too short a time before it ended.
func (g *guard) finish() error {
	for _, a := range slices.Sorted(maps.Keys(g.accounts)) {
		n, err := g.cancel(a, g.accounts[a].broken)
		if err != nil {
			return fmt.Errorf("engine: canceling the open orders of account %d, whose stream broke with the engine: %w", a, err)
		}
		g.logger.Info("canceled the open orders of an account whose stream broke with the engine, as it had asked", "account", a, "canceled", n)
		g.change(a, func(s *guarded) { s.broken = 0 })
	}
	return g.save()
}

// cancel cancels every open order of a up to the ID number issued, on every
// symbol, in a's name. It returns how many, once that is on disk. A symbol
// that fails does not keep it from the others, and the first failure is
// returned.
func (g *guard) cancel(a Account, issued uint64) (canceled int, err error) {
	ctx := context.Background() // the engine's end ends it
	for _, m := range g.e.markets {
		n, failed := g.e.cancelOpen(ctx, m, a, issued, book.CommandCancel)
		canceled += n
		err = cmp.Or(err, failed)
	}
	for _, m := range g.e.markets { // after the last cancel, as in CancelOpen
		err = cmp.Or(err, g.e.waitSynced(ctx, m))
	}
	return canceled, err
}
