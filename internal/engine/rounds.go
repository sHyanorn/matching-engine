package engine

import (
	"sync"
	"sync/atomic"
	"time"
)

// maxOwnRounds is up to how many symbols each log has rounds of its own.
// With more, all logs share theirs (D110). Tests change it.
var maxOwnRounds = 100

// rounds has logs fsynced beside the goroutines that write them. A round
// begins an interval after the one before began, once that is done, and
// takes a turn at each log written to since. What is written during a round
// is for the next. While nothing is written no timer runs (D068).
//
// With rounds of its own a log is fsynced as if on a clock of its own. Rounds
// that many logs share leave a pause between their fsyncs, in which no write
// waits for the journal of the file system.
type rounds struct {
	interval time.Duration
	timer    *time.Timer

	mu  sync.Mutex
	due []*cmdLog // of the next round

	wake    chan struct{} // holds a token once due is no longer empty
	quit    chan struct{}
	stopped chan struct{}
}

func newRounds(interval time.Duration) *rounds {
	r := &rounds{
		interval: interval,
		timer:    time.NewTimer(interval),
		wake:     make(chan struct{}, 1),
		quit:     make(chan struct{}),
		stopped:  make(chan struct{}),
	}
	r.timer.Stop()
	go r.run()
	return r
}

// add has the next round take a turn at l, which is not due already.
func (r *rounds) add(l *cmdLog) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.due = append(r.due, l); len(r.due) == 1 {
		r.wake <- struct{}{}
	}
}

// stop ends the rounds once the one under way is done. It leaves the logs
// still due to their close.
func (r *rounds) stop() {
	close(r.quit)
	<-r.stopped
}

func (r *rounds) run() {
	defer close(r.stopped)
	var logs []*cmdLog
	for began := time.Now(); ; {
		select {
		case <-r.wake:
		case <-r.quit:
			return
		}
		r.timer.Reset(r.interval - time.Since(began))
		select {
		case <-r.timer.C:
		case <-r.quit:
			r.timer.Stop()
			return
		}
		began = time.Now()
		r.mu.Lock()
		logs, r.due = r.due, logs[:0]
		r.mu.Unlock()
		if len(logs) > 1 {
			each(len(logs), func(i int) { logs[i].writeAhead() })
		}
		each(len(logs), func(i int) {
			logs[i].unsynced.Store(false) // before the turn reads mark: a later write is for the next round
			logs[i].turn()
		})
		clear(logs)
	}
}

// each calls do with 0 to n-1, on up to maxSyncs goroutines.
func each(n int, do func(i int)) {
	var next atomic.Int64
	work := func() {
		for i := next.Add(1); i <= int64(n); i = next.Add(1) {
			do(int(i - 1))
		}
	}
	var wg sync.WaitGroup
	for range min(maxSyncs, n) - 1 {
		wg.Go(work)
	}
	work()
	wg.Wait()
}
