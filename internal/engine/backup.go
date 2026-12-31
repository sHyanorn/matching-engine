package engine

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// BackupInfo is what a backup holds. A start from it logs the same numbers
// as recovered.
type BackupInfo struct {
	Symbols    int
	OpenOrders int
	Commands   uint64 // that the start replays after the snapshots
}

// backupBatch is how many symbols' files a backup holds open at once.
const backupBatch = 64

// Backup copies the data directory dir to the new directory to, while an
// engine may be serving dir, on the same machine. The copy holds, for each
// symbol, every command answered before Backup began, and may hold later
// ones. Backup only reads in dir and takes no lock there (D082). A start
// from the copy gives out no order ID that the engine of dir has given out or
// gives out later (D153).
//
// An engine renames and removes files as it seals segments and takes
// snapshots. So Backup lists dir, opens the files a start would read, and
// lists dir again: if a symbol's segments and snapshots are the same in both
// lists, its open files belong together, and stay readable whatever happens
// to their names. Otherwise it tries that symbol again.
//
// A target disk that is too small is refused before the first byte is copied.
//
// Each copy is then opened as a start opens it, one symbol at a time. Until
// all are checked and durable the directory is named to with .partial added,
// which a failure removes.
func Backup(dir, to string) (BackupInfo, error) { return backup(dir, to, freeSpace) }

// backup is Backup with the function that returns the bytes free on the disk
// of a directory, or false if it cannot tell.
func backup(dir, to string, free func(path string) (uint64, bool)) (info BackupInfo, err error) {
	to = filepath.Clean(to)
	symbols, layout, err := loggedSymbols(dir)
	if err != nil {
		return info, err
	}
	if _, err := os.Lstat(to); !errors.Is(err, fs.ErrNotExist) {
		return info, cmp.Or(err, fmt.Errorf("engine: %s exists; a backup makes a new directory", to))
	}
	// Opened through an os.Root a file can be renamed and removed on Windows
	// too, as the engine does.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return info, err
	}
	defer func() { _ = root.Close() }() // only read from
	part := to + ".partial"
	if err := os.Mkdir(part, 0o755); errors.Is(err, fs.ErrExist) {
		return info, fmt.Errorf("engine: %s exists: a backup was cut short there, or still runs. If none runs, delete it", part)
	} else if err != nil {
		return info, err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(part) // err is the one to report
		}
	}()
	cfg := Config{Symbols: symbols, DataDir: part, QueueSize: 1}
	if err := cfg.normalize(); err != nil {
		return info, err
	}

	files, err := scanDir(dir, symbols)
	if err != nil {
		return info, err
	}
	if err := checkSpace(root, symbols, files, to, part, free); err != nil {
		return info, err
	}
	// Before the logs, so that the copy cancels the open orders of every
	// account that had asked for it when the backup began (D132).
	var list, ids []byte
	err = patiently(time.Second, func() (err error) { list, err = root.ReadFile(guardFile); return err })
	if err == nil {
		err = writeFileSync(filepath.Join(part, guardFile), list)
	}
	if err == nil {
		_, err = loadGuard(nil, part, nil)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return info, err
	}
	var todo []int
	for i := range symbols {
		todo = append(todo, i)
	}
	for len(todo) > 0 {
		n := min(len(todo), backupBatch)
		var again []int
		if again, files, err = backupSymbols(root, dir, todo[:n], files, layout, cfg, &info); err != nil {
			return info, err
		}
		todo = append(todo[n:], again...)
	}
	// After the logs: every order ID in them was reserved before.
	var reserved uint64
	err = patiently(time.Second, func() (err error) { ids, err = root.ReadFile("ids"); return err })
	if err == nil {
		reserved, err = idStore{path: filepath.Join(dir, "ids")}.parse(ids)
	}
	if err == nil {
		// Fsyncs the directory too.
		err = idStore{path: filepath.Join(part, "ids")}.store(reserved + backupIDs)
	}
	if err == nil {
		err = os.Rename(part, to)
	}
	if err == nil {
		err = syncDir(filepath.Dir(to))
	}
	return info, err
}

// backupSymbols copies the symbols numbered batch, whose files are those of
// before, the last list of dir. It returns the symbols whose files changed
// meanwhile, which are to be tried again, and the list it made of dir.
func backupSymbols(root *os.Root, dir string, batch []int, before []symbolFiles, layout idLayout, cfg Config, info *BackupInfo) (again []int, after []symbolFiles, err error) {
	open := make([][]openFile, len(batch))
	gone := make([]error, len(batch)) // why a listed file could not be opened
	defer func() {
		for _, files := range open {
			closeFiles(files)
		}
	}()
	for k, i := range batch {
		if open[k], err = openSymbol(root, cfg.Symbols[i], before[i]); errors.Is(err, fs.ErrNotExist) {
			gone[k] = err
		} else if err != nil {
			return nil, nil, err
		}
	}
	if after, err = scanDir(dir, cfg.Symbols); err != nil {
		return nil, nil, err
	}
	for k, i := range batch {
		if !slices.Equal(before[i].segs, after[i].segs) || !slices.Equal(before[i].snaps, after[i].snaps) {
			again = append(again, i)
			continue
		}
		if gone[k] != nil {
			return nil, nil, gone[k]
		}
		if len(after[i].segs) == 0 {
			return nil, nil, noSegment(dir, cfg.Symbols[i])
		}
		if err := copySymbol(i, open[k], layout, cfg, info); err != nil {
			return nil, nil, err
		}
	}
	return again, after, nil
}

// checkSpace refuses to copy files, those of symbols, to the disk of to if it
// has less than spaceFor asks for. part is the directory made there.
func checkSpace(root *os.Root, symbols []string, files []symbolFiles, to, part string, free func(string) (uint64, bool)) error {
	have, ok := free(part)
	if !ok {
		return nil
	}
	var size uint64
	for i, symbol := range symbols {
		for _, name := range startFiles(symbol, files[i]) {
			var info fs.FileInfo
			err := patiently(time.Second, func() (err error) { info, err = root.Stat(name); return err })
			if errors.Is(err, fs.ErrNotExist) {
				continue // no next segment, or renamed or removed since the list
			}
			if err != nil {
				return err
			}
			size += uint64(info.Size())
		}
	}
	if want := spaceFor(size); have < want {
		const mb = 1e6
		return fmt.Errorf("engine: the disk of %s has %.1f MB free, and a copy of %.1f MB needs %.1f MB, as the data can grow while it is made",
			to, float64(have)/mb, float64(size)/mb, float64(want)/mb)
	}
	return nil
}

// spaceFor returns the free space that a copy of size bytes needs on its
// disk. If that is the disk of the data, a full one stops every symbol whose
// log cannot grow, until a restart. So there must be room for what an engine
// at full load writes meanwhile: with 16 symbols on 4 CPUs its logs and new
// snapshots came to half the size of the copy at most. As much again as the
// copy is twice that. For a small copy the fsyncs take the time and not the
// bytes, so the room is at least a segment of the default size.
func spaceFor(size uint64) uint64 { return size + max(size, 64<<20) }

// loggedSymbols returns the symbols whose logs dir holds, each at its index,
// and the layout of their order IDs.
func loggedSymbols(dir string) ([]string, idLayout, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, 0, err
	}
	var logs []logHeader
	for _, e := range entries {
		symbol, kind, _, ok := parseName(e.Name())
		if !ok || kind != ".log" || !validSymbol(symbol) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		h, err := readFile(path, parseHeader)
		if err != nil {
			return nil, 0, err
		}
		if h.version < segVersion {
			return nil, 0, fmt.Errorf("engine: %s is of version %d, which an earlier engine writes: stop that engine and copy the directory", path, h.version)
		}
		logs = append(logs, h)
	}
	if len(logs) == 0 {
		return nil, 0, fmt.Errorf("engine: %s holds no symbol's log", dir)
	}
	slices.SortFunc(logs, func(a, b logHeader) int { return cmp.Compare(a.index, b.index) })
	var symbols []string
	for i, h := range logs {
		if h.index != i {
			return nil, 0, fmt.Errorf("engine: %s holds no log of the symbol at index %d", dir, i)
		}
		symbols = append(symbols, h.symbol)
	}
	return symbols, logs[0].layout, nil
}

// openFile is a file of a data directory, open for reading, and its size
// when it was opened. Files only grow.
type openFile struct {
	name string
	f    *os.File
	size int64
}

func closeFiles(files []openFile) {
	for _, o := range files {
		_ = o.f.Close() // only read from
	}
}

// startFiles names the files a start reads of symbol, of which a directory
// holds files: its log, its next segment, which need not be there, its newest
// snapshot and the segments after that.
func startFiles(symbol string, files symbolFiles) []string {
	names := []string{logPath("", symbol), nextPath("", symbol)}
	var covered uint64
	if n := len(files.snaps); n > 0 {
		covered = files.snaps[n-1]
		names = append(names, snapPath("", symbol, covered))
	}
	for _, first := range files.segs {
		if first > covered {
			names = append(names, segPath("", symbol, first))
		}
	}
	return names
}

// openSymbol opens the files a start reads of symbol, of which root holds
// files. If the last segment is sealed meanwhile, the next one can lack the
// records before it, and copySymbol drops it as a start does: it then holds
// only commands taken since Backup began.
func openSymbol(root *os.Root, symbol string, files symbolFiles) (open []openFile, err error) {
	for i, name := range startFiles(symbol, files) {
		var f *os.File
		err := patiently(time.Second, func() (err error) { f, err = root.Open(name); return err })
		if i == 1 && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var info fs.FileInfo
		if err == nil {
			open = append(open, openFile{name: name, f: f})
			info, err = f.Stat()
		}
		if err != nil {
			closeFiles(open)
			return nil, err
		}
		open[len(open)-1].size = info.Size()
	}
	return open, nil
}

// copySymbol copies files, those of symbol i, to cfg.DataDir and opens the
// copy as a start does, which checks every record and removes a torn tail
// and an unused next segment. It adds what the copy holds to info.
func copySymbol(i int, files []openFile, layout idLayout, cfg Config, info *BackupInfo) error {
	var copied symbolFiles
	for _, o := range files {
		if err := copyFile(filepath.Join(cfg.DataDir, o.name), o); err != nil {
			return err
		}
		switch _, kind, n, _ := parseName(o.name); kind {
		case ".next":
			copied.next = true
		case ".snap":
			copied.snaps = append(copied.snaps, n)
		case ".seg":
			copied.segs = append(copied.segs, n)
		}
	}
	m, covered, _, err := openMarket(cfg.DataDir, cfg.Symbols[i], i, layout, copied, cfg, make(chan struct{}, 1), newClientIDs(0))
	if err != nil {
		return fmt.Errorf("engine: no start is possible from the copy: %w", err)
	}
	info.Symbols++
	info.OpenOrders += len(m.orders.open)
	info.Commands += m.log.records - covered
	return m.log.close()
}

// copyFile writes the first o.size bytes of o to a new file at path and
// fsyncs it.
func copyFile(path string, o openFile) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.CopyN(f, o.f, o.size)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
