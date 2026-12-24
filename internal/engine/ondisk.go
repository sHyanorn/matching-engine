package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// flush and holds are what a start does with each file; tests replace them,
// as they have no disk that fails.
var (
	flush = (*os.File).Sync
	holds = onDisk
)

// putOnDisk has the disk hold what a start reads of the logs of symbols in
// dir, the segments after the newest snapshot and the next segment, as files
// lists them. It fsyncs each, as a killed process may have left records only
// in the system's memory. After a failed fsync the memory can still hold
// records that the disk lacks, and the next fsync succeeds without them. So
// it compares the two, and writes a file that differs again, from memory, in
// a new file that takes its name (D121). A snapshot has its name only since
// its fsync succeeded.
func putOnDisk(dir string, symbols []string, files []symbolFiles, logger *slog.Logger, trace tracer) error {
	var paths []string
	for i, s := range symbols {
		f, covered := files[i], uint64(0)
		if n := len(f.snaps); n > 0 {
			covered = f.snaps[n-1]
		}
		for _, first := range f.segs {
			if first > covered {
				paths = append(paths, segPath(dir, s, first))
			}
		}
		if f.next {
			paths = append(paths, nextPath(dir, s))
		}
	}
	var unknown, rewritten atomic.Int64
	// One file is written again at a time: it is whole in the process's
	// memory meanwhile, and a system short of memory drops what it holds of
	// the others.
	var rewriting sync.Mutex
	err := inParallel(len(paths), func(i int) error {
		f, err := os.OpenFile(paths[i], os.O_RDWR, 0) // Windows fsyncs no file open for reading only
		if err != nil {
			return err
		}
		same := false
		if err = flush(f); err == nil {
			same, err = holds(f)
		}
		if err = errors.Join(err, f.Close()); errors.Is(err, errors.ErrUnsupported) {
			unknown.Add(1)
			return nil
		}
		if err != nil || same {
			return err
		}
		rewriting.Lock()
		defer rewriting.Unlock()
		b, err := os.ReadFile(paths[i])
		if err == nil {
			err = checkLog(b)
		}
		if err == nil {
			err = trace.step("create", paths[i], createLog(paths[i], b))
		}
		if err != nil {
			return fmt.Errorf("%s: the disk does not give back what the system holds of this file in memory, as after a failed write, and it could not be written again: %w", paths[i], err)
		}
		rewritten.Add(1)
		logger.Warn("the disk did not give back what the system held of this file in memory, as after a failed write; it is written again", "path", paths[i])
		return nil
	})
	if err == nil && rewritten.Load() > 0 {
		err = trace.step("syncdir", dir, syncDir(dir))
	}
	if n := unknown.Load(); err == nil && n > 0 {
		logger.Warn("this file system does not tell what is on its disk and what only in memory: "+
			"if a write to the disk has failed since the machine started, copy the directory to another disk with engine backup and start on the copy", "dir", filepath.Clean(dir), "files", n)
	}
	return err
}

// checkLog reports damage to b, the contents of a segment, other than a torn
// tail.
func checkLog(b []byte) error {
	r := bytes.NewReader(b)
	h, err := parseHeader(r)
	if err != nil {
		return err
	}
	if h.version >= segVersion {
		h.size += 8 // the number of its first record
	}
	if _, err := r.Seek(h.size, io.SeekStart); err != nil {
		return err
	}
	_, _, err = readRecords(r, h.size, int64(len(b)), func(logRecord) error { return nil })
	return err
}
