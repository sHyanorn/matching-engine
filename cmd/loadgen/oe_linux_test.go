package main

import (
	"context"
	"maps"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sHyanorn/matching-engine/internal/oe"
	"github.com/sHyanorn/matching-engine/internal/spin/spintest"
)

func TestSpinReadAllocatesNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var stop atomic.Bool
	read, ok := spinRead(c, &stop)
	if !ok {
		t.Fatal("spinRead does not spin on a TCP connection")
	}
	pong := oe.Pong{ClientSeq: 1}.Append(nil)
	buf := make([]byte, 64)
	allocs := testing.AllocsPerRun(1000, func() {
		if _, err := s.Write(pong); err != nil {
			t.Fatal(err)
		}
		for got := 0; got < len(pong); {
			n, err := read(buf[got:])
			if err != nil {
				t.Fatal(err)
			}
			got += n
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations per spinning read, want 0", allocs)
	}
}

// A pinned thread does not outlive its run: afterwards every thread of
// the process may run on the CPUs it could run on before.
func TestOEPinningEndsWithTheRun(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a load in real time")
	}
	before := spintest.ThreadMasks(t)
	if len(before) != 1 {
		t.Skipf("threads already differ in where they may run: %v", before)
	}
	cfg := oeConfig(listenOE(t, fakeOE{}))
	cfg.duration = 100 * time.Millisecond
	r, err := runOE(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r.pinned == [2]int{-1, -1} {
		t.Skip("this machine allows no pinning")
	}
	for wait := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		after := spintest.ThreadMasks(t)
		if maps.EqualFunc(after, before, func(_, _ int) bool { return true }) { // the same lists
			return
		}
		if time.Now().After(wait) {
			t.Fatalf("after a run pinned to %v, threads may run on %v; before, %v", r.pinned, after, before)
		}
	}
}
