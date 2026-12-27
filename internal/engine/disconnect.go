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
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/sHyanorn/matching-engine/book"
)

// guardFile names the accounts whose open orders are to be canceled once
// their stream breaks: each account in 4 bytes, little-endian, and a CRC-32C
// (D132).
const guardFile = "disconnect"

// guard cancels all open orders of an account when the last of its Followers
// that asked for it breaks. The accounts stand in a file from before they are
// told so until their orders are canceled, so that a start does it for those
// whose streams broke with the engine.
type guard struct {
	e      *Engine
	path   string
	logger *slog.Logger

	mu      sync.Mutex
	streams map[Account]int      // Followers that asked and have not ended
	listed  map[Account]struct{} // in the file once changes is written
	changes uint64               // of listed, so far

	saving sync.Mutex
	saved  uint64 // of changes
}

// loadGuard reads the list in dir. One that is damaged is refused: it may
// name accounts that count on it.
func loadGuard(e *Engine, dir string, logger *slog.Logger) (*guard, error) {
	g := &guard{e: e, path: filepath.Join(dir, guardFile), logger: logger, streams: map[Account]int{}, listed: map[Account]struct{}{}}
	data, err := os.ReadFile(g.path)
	if errors.Is(err, fs.ErrNotExist) {
		return g, nil
	}
	if err == nil && (len(data) < 4 || len(data)%4 != 0 || crc32.Checksum(data[:len(data)-4], castagnoli) != binary.LittleEndian.Uint32(data[len(data)-4:])) {
		err = fmt.Errorf("%w: %s: its length or checksum is wrong", ErrCorruptLog, g.path)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: this file names the accounts whose open orders are to be canceled at this start, as their streams asked for it and broke. "+
			"Restore the file. Or remove it, and the orders stay open until you or their owners cancel them", err)
	}
	for ; len(data) > 4; data = data[4:] {
		g.listed[Account(binary.LittleEndian.Uint32(data))] = struct{}{}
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
	g.mu.Lock()
	changes := g.changes
	accounts := slices.Sorted(maps.Keys(g.listed))
	g.mu.Unlock()
	var data []byte
	for _, a := range accounts {
		data = binary.LittleEndian.AppendUint32(data, uint32(a))
	}
	data = binary.LittleEndian.AppendUint32(data, crc32.Checksum(data, castagnoli))
	if err := replaceFile(g.path, data); err != nil {
		return fmt.Errorf("engine: the list of accounts whose orders are canceled when their stream breaks: %w", err)
	}
	g.saved = changes
	return nil
}

// list puts a on the list or takes it off, for the next save. The caller
// holds g.mu.
func (g *guard) list(a Account, on bool) {
	if _, is := g.listed[a]; is == on {
		return
	}
	g.changes++
	if on {
		g.listed[a] = struct{}{}
	} else {
		delete(g.listed, a)
	}
}

// add counts a Follower of a that asked, and returns once a is in the file.
func (g *guard) add(a Account) error {
	g.mu.Lock()
	g.streams[a]++
	g.list(a, true)
	g.mu.Unlock()
	err := g.save()
	if err != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.streams[a]--; g.streams[a] == 0 {
			delete(g.streams, a)
			g.list(a, false)
		}
	}
	return err
}

// release forgets a Follower of a that asked, and that its account ended. If
// it was the last one, it returns once a is no longer in the file. If that
// fails, nothing has changed.
func (g *guard) release(a Account) error {
	g.mu.Lock()
	last := g.streams[a] == 1
	if last {
		g.list(a, false)
	}
	g.mu.Unlock()
	if last {
		if err := g.save(); err != nil {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.list(a, true)
			return err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.streams[a]--; g.streams[a] == 0 {
		delete(g.streams, a)
	}
	return nil
}

// broke forgets a Follower of a that asked, and whose stream broke. If it was
// the last one, it cancels a's open orders. After an error a stays in the
// file, and the next start cancels what is left.
func (g *guard) broke(a Account) {
	g.mu.Lock()
	g.streams[a]--
	last := g.streams[a] == 0
	if last {
		delete(g.streams, a)
	}
	g.mu.Unlock()
	if !last {
		return
	}
	n, err := g.cancel(a)
	if err == nil {
		g.mu.Lock()
		if g.streams[a] == 0 { // none asked meanwhile
			g.list(a, false)
		}
		g.mu.Unlock()
		err = g.save()
	}
	g.logger.Info("an account's stream broke, and its open orders were canceled as it had asked", "account", a, "canceled", n, "err", err)
}

// finish cancels the open orders of the accounts on the list at a start:
// their streams broke when the engine ended.
func (g *guard) finish() error {
	for _, a := range slices.Sorted(maps.Keys(g.listed)) {
		n, err := g.cancel(a)
		if err != nil {
			return fmt.Errorf("engine: canceling the open orders of account %d, whose stream broke with the engine: %w", a, err)
		}
		g.logger.Info("canceled the open orders of an account whose stream broke with the engine, as it had asked", "account", a, "canceled", n)
		g.list(a, false)
	}
	return g.save()
}

// cancel cancels every order of a that is open when it is called, on every
// symbol, in a's name. It returns how many, once that is on disk. A symbol
// that fails does not keep it from the others, and the first failure is
// returned.
func (g *guard) cancel(a Account) (canceled int, err error) {
	ctx := context.Background()     // the engine's end ends it
	issued := g.e.lastIssued.Load() // once, as in CancelOpen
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
