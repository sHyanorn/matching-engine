package engine_test

import (
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// benchAccounts is how many accounts BenchmarkAccounts trades for.
const benchAccounts = 1000

// openFollowers follows every account on e and returns a function that waits
// until each has been told of all its events, and says how many those are and
// how many resets there were: a reader that falls too far behind has one.
// It is nil where this file is copied into the engine before D130, for
// bench-results/account-stream/run.sh.
var openFollowers func(b *testing.B, e *engine.Engine) (told func() (events, resets int))

// BenchmarkAccounts sends one pass of BenchmarkEngineSymbols on one symbol
// from 1,000 accounts that trade with each other, by themselves and while each
// has a stream whose reader takes its events as they come (D134). cmds/s
// counts from the first command sent to the last answer.
func BenchmarkAccounts(b *testing.B) {
	for name, follow := range map[string]bool{"streams=0": false, "streams=1000": true} {
		b.Run(name, func(b *testing.B) {
			if follow && openFollowers == nil {
				b.Skip("this engine has no streams")
			}
			streams, orders := symbolStreams(1, false)
			var events, resets int
			var behind time.Duration
			for range b.N {
				b.StopTimer()
				e, err := engine.New(engine.Config{Symbols: symbolNames(1), DataDir: b.TempDir()})
				if err != nil {
					b.Fatal(err)
				}
				told := func() (int, int) { return 0, 0 }
				if follow {
					told = openFollowers(b, e)
				}
				b.StartTimer()
				_, err = runSenders(e, func(j int, s *windowSender) error {
					ids := make([]book.OrderID, 1, orders[j][0]+1)
					for i := range streams[j] {
						op := &streams[j][i]
						a := engine.Account(1 + (int(op.order)*symbolSenders+j)%benchAccounts)
						if op.cancel {
							if err := s.cancel(a, ids[op.order]); err != nil {
								return err
							}
							continue
						}
						id, err := s.order(engineOrder(a, symbolNames(1)[0], op))
						if err != nil {
							return err
						}
						ids = append(ids, id)
					}
					return nil
				})
				b.StopTimer()
				if err != nil {
					b.Fatal(err)
				}
				answered := time.Now()
				ev, re := told()
				events, resets = events+ev, resets+re
				behind += time.Since(answered)
				if err := e.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(b.N)*symbolsPass/b.Elapsed().Seconds(), "cmds/s")
			b.ReportMetric(float64(events)/float64(b.N), "events")
			b.ReportMetric(float64(resets)/float64(b.N), "resets")
			b.ReportMetric(behind.Seconds()*1e3/float64(b.N), "behind-ms")
		})
	}
}
