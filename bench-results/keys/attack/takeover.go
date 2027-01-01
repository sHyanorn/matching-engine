package main

import (
	"sync"
	"time"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

// takeovers has, every tenth round, 300 clients log in to one session of OE1
// with a stolen key, again and again while the key is removed. After the answer
// the owner takes the session with a key that stays, and has it for 40 ms.
type takeovers struct {
	v       *victim
	runs    bool // this round
	id      uint64
	thieves sync.WaitGroup

	mu       sync.Mutex
	answered time.Time // of this round, zero until then

	rounds, tries, done, lost int
}

func (o *takeovers) begin(round int) {
	o.v.stolen, o.runs, o.answered = auth.NewKey(), round%10 == 5, time.Time{}
}

func (o *takeovers) open() {
	if !o.runs {
		return
	}
	o.rounds++
	r := &round{venue: o.v.venue, key: o.v.stolen}
	c, _, _, body := r.login(0, 0)
	o.id = oe.DecodeLoginAccepted(body).Session
	_ = c.Close()
	for range 300 {
		o.thieves.Go(func() {
			for {
				begin := time.Now()
				c, _, typ, _ := r.login(o.id, 1)
				in := oe.Type(typ) == oe.TypeLoginAccepted
				o.mu.Lock()
				gone := !o.answered.IsZero() && begin.After(o.answered)
				if gone {
					o.tries++
				}
				if gone && in {
					o.done++
				}
				o.mu.Unlock()
				_ = c.Close()
				if gone { // once is enough, as each closes a connection
					return
				}
			}
		})
	}
}

func (o *takeovers) removed(answered time.Time) {
	if !o.runs {
		return
	}
	o.mu.Lock()
	o.answered = answered
	o.mu.Unlock()
	c, in, typ, _ := (&round{venue: o.v.venue, key: o.v.owner}).login(o.id, 1)
	defer func() { _ = c.Close() }()
	kept := oe.Type(typ) == oe.TypeLoginAccepted
	for seq := uint64(1); kept && time.Since(answered) < 40*time.Millisecond; seq++ {
		if _, err := c.Write(oe.Ping{ClientSeq: seq}.Append(nil)); err != nil {
			kept = false
		}
		if typ, _, err := frame(in); err != nil || oe.Type(typ) != oe.TypePong {
			kept = false
		}
		time.Sleep(time.Millisecond)
	}
	if !kept {
		o.lost++
	}
	o.thieves.Wait()
}
