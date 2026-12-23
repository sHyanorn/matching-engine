package engine

import "time"

// The system clock stamps every command, and the time a client_id is held is
// counted in those stamps (D079). A clock that is set ahead ends it early, so
// the engine compares the clock with the time that has passed, apart from
// the commands, and logs and counts each step (D086).

const (
	clockEvery = time.Second
	// clockStep is the least step reported. Within a second, bringing a
	// clock right bit by bit moves it by less than 0.1 s, and a leap second
	// by one second.
	clockStep = 2 * time.Second
)

// systemClocks returns a function that reads the system clock, which can be
// set, and the monotonic one, which only runs, at one moment.
func systemClocks() func() (wall, passed time.Duration) {
	start := time.Now()
	return func() (wall, passed time.Duration) {
		now := time.Now()
		return time.Duration(now.UnixNano()), now.Sub(start)
	}
}

// watchClock compares the two clocks that read returns every clockEvery,
// until the engine closes. A step counted is in the log already.
func (e *Engine) watchClock(read func() (wall, passed time.Duration)) {
	ticker := time.NewTicker(clockEvery)
	defer ticker.Stop()
	wall, passed := read()
	for {
		select {
		case <-e.stopClock:
			return
		case <-ticker.C:
		}
		w, p := read()
		switch step := (w - wall) - (p - passed); {
		case step > clockStep:
			e.logger.Error("the system clock moved ahead of the time that passed: client_ids can run out early, and an order sent again can then be placed twice", "step", step.String())
			e.clockSteps.Add(1)
		case step < -clockStep:
			e.logger.Error("the system clock moved back: commands get earlier timestamps, and client_ids are held longer", "step", step.String())
			e.clockSteps.Add(1)
		}
		wall, passed = w, p
	}
}

// ClockSteps returns how many times the system clock has moved by more than
// two seconds against the time that passed.
func (e *Engine) ClockSteps() uint64 { return e.clockSteps.Load() }
