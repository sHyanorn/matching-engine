package engine

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestClockStepIsReported: a system clock set 25 hours ahead and then back
// is logged and counted each time, and one that a leap second or a slow
// correction moves is not (D086).
func TestClockStepIsReported(t *testing.T) {
	var logs lockedBuffer
	var offset atomic.Int64
	read := systemClocks()
	e, err := New(Config{Symbols: []string{"A"}, DataDir: t.TempDir(), Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		clocks: func() (wall, passed time.Duration) {
			wall, passed = read()
			return wall + time.Duration(offset.Load()), passed
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer mustClose(t, e)
	for want, move := range []struct {
		by      time.Duration
		message string
	}{
		{time.Second, ""},
		{25 * time.Hour, "moved ahead of the time that passed"},
		{-25 * time.Hour, "moved back"},
	} {
		offset.Add(int64(move.by))
		for deadline := time.Now().Add(10 * time.Second); want > 0 && e.ClockSteps() < uint64(want) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		if want == 0 {
			time.Sleep(clockEvery + clockEvery/2)
		}
		if n := e.ClockSteps(); n != uint64(want) {
			t.Fatalf("after the clock moved by %v: %d steps counted, want %d", move.by, n, want)
		}
		if !strings.Contains(logs.String(), move.message) || (want == 0 && strings.Contains(logs.String(), "system clock")) {
			t.Errorf("after the clock moved by %v: logs %s\nwant %q", move.by, logs.String(), move.message)
		}
	}
}
