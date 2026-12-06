//go:build prof

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// TestProfReplay replays the benchmark's workload file ME_PROF_WORKLOAD
// through an Engine in this process, with no C boundary, for
// bench-results/profile. Each of ME_PROF_PASSES passes (default 1) runs on
// a new Engine after a full GC and prints its nanoseconds per message and
// what the runtime counted during it. The messages are kept outside the Go
// heap, as the harness keeps them in C memory, so that the collector paces
// itself on the book alone, as in the adapter. Reports collect as
// cmd/harness-adapter collects them, in a buffer emptied at flushAt reports
// and at the end; with ME_PROF_WIRE=1 they are also copied into the layout
// of the benchmark's me_report_t first, as the adapter does before it
// pushes, and with ME_PROF_WIRE=alt in every second pass, starting with the
// second. The test's goroutine keeps its thread, pinned to vCPU
// ME_PROF_PIN if set, as the harness pins its matcher. With ME_PROF_HASH
// set, a first untimed pass must give a canonical report stream with that
// SHA-256. With ME_PROF_CPU set, a CPU profile at 250 samples a second goes
// there, its samples from the timed passes labelled pass=timed or
// pass=wire.
func TestProfReplay(t *testing.T) {
	path := os.Getenv("ME_PROF_WORKLOAD")
	if path == "" {
		t.Skip("ME_PROF_WORKLOAD not set")
	}
	passes := 1
	if s := os.Getenv("ME_PROF_PASSES"); s != "" {
		var err error
		if passes, err = strconv.Atoi(s); err != nil {
			t.Fatal(err)
		}
	}
	wireMode := os.Getenv("ME_PROF_WIRE")
	msgs := offHeap(t, readWorkload(t, path))

	runtime.LockOSThread()
	if s := os.Getenv("ME_PROF_PIN"); s != "" {
		cpu, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		var set unix.CPUSet
		set.Set(cpu)
		if err := unix.SchedSetaffinity(0, &set); err != nil {
			t.Fatal(err)
		}
	}

	if want := os.Getenv("ME_PROF_HASH"); want != "" {
		e, all := New(), []Report(nil)
		var err error
		for _, m := range msgs {
			if all, err = e.Apply(m, all); err != nil {
				t.Fatal(err)
			}
		}
		sum := sha256.Sum256([]byte(canonical(all)))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Fatalf("report stream hash %s, want %s", got, want)
		}
		fmt.Printf("hash %s matches, %d messages, %d reports\n", want, len(msgs), len(all))
	}

	if p := os.Getenv("ME_PROF_CPU"); p != "" {
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		runtime.SetCPUProfileRate(250) // see cmd/harness-adapter/prof.go in prof.diff
		if err := pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		defer func() {
			pprof.StopCPUProfile()
			if err := f.Close(); err != nil {
				t.Error(err)
			}
		}()
	}

	reports := make([]Report, 0, flushAt)
	out := make([]wireReport, flushAt)
	wire := false
	flush := func() {
		if wire {
			if len(reports) > len(out) {
				out = make([]wireReport, len(reports))
			}
			for i, r := range reports {
				out[i] = wireReport{
					typ: uint8(r.Type), side: r.Side, seq: r.Seq, orderID: r.OrderID,
					price: r.Price, qty: r.Qty, makerID: r.MakerID, takerID: r.TakerID,
				}
			}
		}
		reports = reports[:0]
	}
	for p := 1; p <= passes; p++ {
		wire = wireMode == "1" || wireMode == "alt" && p%2 == 0
		label := "timed"
		if wire {
			label = "wire"
		}
		e := New()
		runtime.GC()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		var d time.Duration
		pprof.Do(context.Background(), pprof.Labels("pass", label), func(context.Context) {
			var err error
			t0 := time.Now()
			for _, m := range msgs {
				if reports, err = e.Apply(m, reports); err != nil {
					t.Fatal(err)
				}
				if len(reports) >= flushAt {
					flush()
				}
			}
			flush()
			d = time.Since(t0)
		})
		runtime.ReadMemStats(&m1)
		fmt.Printf("pass %d wire=%t: %.2f ns/msg, %d msgs in %d ns, gc cycles %d, gc pause %d ns, %d bytes in %d objects allocated\n",
			p, wire, float64(d.Nanoseconds())/float64(len(msgs)), len(msgs), d.Nanoseconds(),
			m1.NumGC-m0.NumGC, m1.PauseTotalNs-m0.PauseTotalNs, m1.TotalAlloc-m0.TotalAlloc, m1.Mallocs-m0.Mallocs)
	}
}

// offHeap returns a copy of msgs in memory the Go collector does not
// manage. Msg holds no pointers, so the collector need not see it.
func offHeap(t *testing.T, msgs []Msg) []Msg {
	size := len(msgs) * int(unsafe.Sizeof(Msg{}))
	mem, err := unix.Mmap(-1, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_ANON|unix.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	off := unsafe.Slice((*Msg)(unsafe.Pointer(&mem[0])), len(msgs))
	copy(off, msgs)
	return off
}

// flushAt is cmd/harness-adapter's: the reports that make its buffer go to
// C before a call ends.
const flushAt = 1024

// wireReport has the layout of the benchmark's me_report_t, 64 bytes.
type wireReport struct {
	typ, side        uint8
	_                [6]uint8
	seq, orderID     uint64
	price            int64
	qty              uint32
	_                uint32
	makerID, takerID uint64
	_                uint64
}
