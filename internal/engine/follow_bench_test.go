package engine_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

func init() {
	openFollowers = func(b *testing.B, e *engine.Engine) func() (events, resets int) {
		var at, resets atomic.Int64 // over all accounts: the numbers of the last events told, and the resets
		var readers sync.WaitGroup
		ctx, cancel := context.WithCancel(context.Background())
		for a := range benchAccounts {
			f, err := e.Follow(ctx, engine.Account(a+1), map[string]engine.Place{}, false)
			if err != nil {
				b.Fatal(err)
			}
			readers.Go(func() {
				defer f.Broke()
				last := uint64(0)
				for {
					n, err := f.Next(ctx)
					if err != nil {
						return
					}
					to := n.Place.N
					if n.Lost != nil {
						resets.Add(1)
					} else {
						to = n.Events[len(n.Events)-1].Place.N
					}
					at.Add(int64(to - last))
					last = to
				}
			})
		}
		return func() (int, int) {
			events := int64(0)
			for a := range benchAccounts {
				f, err := e.Follow(ctx, engine.Account(a+1), nil, false)
				if err != nil {
					b.Fatal(err)
				}
				places, _ := f.Places()
				f.Broke()
				events += int64(places[e.Symbols()[0]].N)
			}
			for at.Load() < events {
				time.Sleep(100 * time.Microsecond)
			}
			cancel()
			readers.Wait()
			return int(events), int(resets.Load())
		}
	}
}
