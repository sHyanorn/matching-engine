// Command soak trades against one matching-engine for hours, kills it, and
// compares it with a book of its own. It goes on from its state directory.
package main

import (
	"bufio"
	"bytes"
	"encoding/gob"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	nSym   = 20
	nAcct  = 300
	nCod   = 6   // accounts 1..6 ask for cancel on disconnect
	slowA  = 271 // from here record streams read slowly
	flapA  = 286 // from here they disconnect often
	hourNs = int64(time.Hour)
)

func symName(i int) string { return fmt.Sprintf("SYM%02d", i) }
func symIndex(s string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "SYM"))
	if err != nil {
		return -1
	}
	return n
}

type sample struct {
	Acct, Sym int
	Body      []byte
	OID       uint64
	At        int64
}

type ownRec struct {
	N     uint64
	Sum   uint64
	Pos   int64
	Place string
}

// State is what a piece of the run leaves to the next.
type State struct {
	Active  float64 // seconds run
	N       uint64
	Mid     [nSym]float64
	Books   []*Book
	IDs     []uint64
	MaxID   uint64
	Own     [nAcct + 1][nSym]ownRec
	Samples []sample

	NextKill, NextBackup float64
	KillNo               int
	CodDead              []int
	CodBound             int64
	Journal              int
	Clean                bool

	Orders, Trades, Cancels, Amends, Stops, Retries, Aborts, Skipped uint64
	Kills, Terms, SnapKills, EarlyKills, Starts, Backups, Checks     int
	Floats, Resets, SlowDrops, Flaps, CodBreaks, Resent              uint64
	LongestStart, LongestReady                                       float64
}

type H struct {
	dir, bin, ver string
	stops         bool
	rate          float64
	port, seed    int
	fault         string
	flags         func(active float64) []string
	st            *State
	th            [][]uint64 // trade hashes by symbol, trade i at i-1
	keys          []string
	opKey         string
	hc            *http.Client
	rng           *rand.Rand
	rngMu         sync.Mutex
	mu            sync.Mutex
	view          [nSym][]*vo
	byID          map[uint64]*vo
	seg           []*Cmd
	jf            *os.File
	pending       sync.WaitGroup
	inAcct        [nAcct + 1]atomic.Int32
	paused        [nAcct + 1]atomic.Bool
	gate          atomic.Bool
	ops           chan *Cmd
	proc          *exec.Cmd
	exited        chan error
	up            atomic.Bool
	hurry         atomic.Bool
	began         time.Time
	base          float64
	lat           []float64
	latMu         sync.Mutex
	own           [nAcct + 1]*ownClient
	pubs          []*pubClient
	opers         [nSym]*operClient
	codMu         sync.RWMutex
	codLive       [nCod + 1]atomic.Bool
	ends          []endEv
	endMu         sync.Mutex
	lastStart     time.Time
	diffOnce      sync.Once
	stop          chan struct{}
	backup        *dump
	codScale      float64
	prev          [nSym][]*segment
}

type vo struct {
	id               uint64
	acct, sym        int
	side             int8
	typ              byte
	tif              string
	price, stop, qty int64
	amends           int
	busy, gone       bool
}

type endEv struct {
	acct, sym int
	id        uint64
	ts        int64
	reason    string
}

func (h *H) active() float64 { return h.base + time.Since(h.began).Seconds() }

// diff records a difference, keeps everything as it is and ends the program.
func (h *H) diff(format string, a ...any) {
	h.diffOnce.Do(func() {
		msg := fmt.Sprintf(format, a...)
		f, _ := os.OpenFile(filepath.Join(h.dir, "DIFF.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, "%s active=%.0fs seed=%d journal=%d\n%s\n", time.Now().UTC().Format(time.RFC3339Nano), h.active(), h.seed, h.st.Journal, msg)
		f.Close()
		log.Printf("DIFF: %.3000s", msg)
		if h.proc != nil {
			h.proc.Process.Signal(syscall.SIGKILL)
		}
		os.Exit(3)
	})
	select {}
}

func main() {
	h := &H{byID: map[uint64]*vo{}, ops: make(chan *Cmd, 64), stop: make(chan struct{})}
	piece := flag.Duration("piece", 100*time.Minute, "how long this piece runs")
	flag.StringVar(&h.dir, "dir", "", "directory of this version's run")
	flag.StringVar(&h.bin, "bin", "", "the engine")
	flag.StringVar(&h.ver, "ver", "", "050 or 070")
	flag.IntVar(&h.port, "port", 0, "base port")
	flag.IntVar(&h.seed, "seed", 1, "seed")
	flag.Float64Var(&h.rate, "rate", 300, "requests a second")
	flag.StringVar(&h.fault, "fault", "", "plant a fault: answer, trade, stream, log")
	killMin := flag.Float64("killmin", 180, "the shortest time between two kills, in seconds")
	killMax := flag.Float64("killmax", 1200, "the longest")
	backupEvery := flag.Float64("backup", 3600, "seconds between two backups")
	checkEvery := flag.Float64("check", 600, "seconds between two comparisons")
	statEvery := flag.Float64("stat", 300, "seconds between two samples")
	phase := flag.String("phase", "", "fixed engine flags, in place of those by time")
	flag.Float64Var(&h.codScale, "codscale", 1, "shortens the time between the breaks of cancel on disconnect, for a test")
	flag.Parse()
	h.stops = h.ver == "070"
	log.SetFlags(log.LstdFlags | log.LUTC | log.Lmicroseconds)
	h.flags = func(a float64) []string {
		switch {
		case *phase != "":
			return strings.Fields(*phase)
		case a < 8*3600: // small segments, so that there are snapshots
			return []string{"-segment-size=2097152"}
		case a < 10*3600: // all defaults
			return nil
		}
		return []string{"-segment-size=2097152", "-client-id-retention=2h"}
	}
	h.rng = rand.New(rand.NewPCG(uint64(h.seed), uint64(time.Now().UnixNano())))
	h.hc = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 128, MaxConnsPerHost: 0, DisableCompression: true}}
	h.load()
	h.began, h.base = time.Now(), h.st.Active
	h.makeKeys()
	h.killOld()
	h.resume()

	h.start()
	for range 24 {
		go h.worker()
	}
	h.startStreams()
	h.resend()
	h.check("start")
	go h.generate()
	h.gate.Store(true)
	go h.stats(*statEvery)

	end := h.base + piece.Seconds()
	nextCheck := h.active() + *checkEvery
	if h.st.NextKill < h.active() {
		h.st.NextKill = h.active() + h.between(*killMin, *killMax)
	}
	if h.st.NextBackup == 0 {
		h.st.NextBackup = h.active() + *backupEvery*0.5
	}
	for h.active() < end {
		time.Sleep(100 * time.Millisecond)
		now := h.active()
		select {
		case err := <-h.exited:
			h.diff("the engine ended by itself: %v", err)
		default:
		}
		switch {
		case now >= h.st.NextKill:
			h.killOnce()
			h.st.NextKill = h.active() + h.between(*killMin, *killMax)
			h.quiesce()
			h.check("restart")
			h.gate.Store(true)
			nextCheck = h.active() + *checkEvery
		case now >= h.st.NextBackup:
			h.doBackup()
			h.quiesce()
			h.check("backup")
			h.gate.Store(true)
			h.st.NextBackup = now + *backupEvery
			nextCheck = h.active() + *checkEvery
		case now >= nextCheck:
			h.quiesce()
			h.check("timer")
			h.gate.Store(true)
			nextCheck = h.active() + *checkEvery
		}
	}
	h.quiesce()
	h.check("end")
	h.stopEngine(syscall.SIGTERM)
	h.st.Clean = true
	h.save()
	log.Printf("PIECE DONE %s", h.summary())
}

func (h *H) between(a, b float64) float64 {
	h.rngMu.Lock()
	defer h.rngMu.Unlock()
	return a + (b-a)*h.rng.Float64()
}
func (h *H) chance(p float64) bool { return h.between(0, 1) < p }

func (h *H) summary() string {
	s := h.st
	return fmt.Sprintf("active=%.2fh orders=%d cancels=%d amends=%d stops=%d trades=%d kill9=%d (in a snapshot %d, within 1 s %d) term=%d starts=%d backups=%d checks=%d retries=%d aborts=%d skipped=%d untold=%d resets=%d slowdrops=%d flaps=%d codbreaks=%d resent=%d longest_ready=%.3fs",
		s.Active/3600, s.Orders, s.Cancels, s.Amends, s.Stops, s.Trades, s.Kills, s.SnapKills, s.EarlyKills, s.Terms, s.Starts, s.Backups, s.Checks, s.Retries, s.Aborts, s.Skipped, s.Floats, s.Resets, s.SlowDrops, s.Flaps, s.CodBreaks, s.Resent, s.LongestReady)
}

// --- state

func (h *H) load() {
	os.MkdirAll(filepath.Join(h.dir, "journal"), 0o755)
	os.MkdirAll(filepath.Join(h.dir, "trades"), 0o755)
	if _, err := os.Stat(filepath.Join(h.dir, "DIFF.txt")); err == nil {
		log.Fatal("there is a DIFF.txt: this run has stopped")
	}
	h.st = &State{}
	h.th = make([][]uint64, nSym)
	f, err := os.Open(filepath.Join(h.dir, "state.gob"))
	if os.IsNotExist(err) {
		for i := range nSym {
			h.st.Books = append(h.st.Books, newBook())
			h.st.Mid[i] = 10000
		}
		return
	}
	must(err)
	must(gob.NewDecoder(bufio.NewReader(f)).Decode(h.st))
	f.Close()
	for i, b := range h.st.Books {
		b.Open = map[uint64]*Ord{}
		if b.Acc == nil {
			b.Acc = map[int]*AccSum{}
		}
		for _, ls := range [][]*Level{b.Bids, b.Asks} {
			for _, l := range ls {
				for _, o := range l.Q {
					b.Open[o.ID] = o
				}
			}
		}
		for _, o := range b.Parked {
			b.Open[o.ID] = o
		}
		data, err := os.ReadFile(h.tradeFile(i))
		if err != nil && !os.IsNotExist(err) {
			must(err)
		}
		n := int(b.Trades)
		if len(data) < n*8 {
			log.Fatalf("trade file %d is short", i)
		}
		for j := range n {
			h.th[i] = append(h.th[i], le(data[j*8:]))
		}
		must2(os.Truncate(h.tradeFile(i), int64(n*8)), n)
	}
}

func must2(err error, n int) {
	if n > 0 {
		must(err)
	}
}

func (h *H) tradeFile(i int) string { return filepath.Join(h.dir, "trades", symName(i)) }

func le(b []byte) (x uint64) {
	for i := range 8 {
		x |= uint64(b[i]) << (8 * i)
	}
	return
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func (h *H) save() {
	h.st.Active = h.active()
	open := make([]map[uint64]*Ord, nSym)
	for i, b := range h.st.Books {
		open[i], b.Open = b.Open, nil
	}
	p := filepath.Join(h.dir, "state.gob")
	f, err := os.Create(p + ".tmp")
	must(err)
	w := bufio.NewWriter(f)
	must(gob.NewEncoder(w).Encode(h.st))
	must(w.Flush())
	must(f.Sync())
	must(f.Close())
	must(os.Rename(p+".tmp", p))
	for i, b := range h.st.Books {
		b.Open = open[i]
	}
}

type jrec struct {
	C *Cmd   `json:"c,omitempty"`
	N uint64 `json:"n,omitempty"`
	T int    `json:"t,omitempty"`
	S int    `json:"s,omitempty"`
	A int64  `json:"a,omitempty"`
	B string `json:"b,omitempty"`
}

func (h *H) journalPath(n int) string {
	return filepath.Join(h.dir, "journal", fmt.Sprintf("%06d.jsonl", n))
}

func (h *H) journal(r jrec) { // with h.mu
	b, _ := json.Marshal(r)
	_, err := h.jf.Write(append(b, '\n'))
	must(err)
}

func (h *H) rotate() { // with h.mu
	if h.jf != nil {
		h.jf.Close()
	}
	h.st.Journal++
	f, err := os.Create(h.journalPath(h.st.Journal))
	must(err)
	h.jf = f
	os.Remove(h.journalPath(h.st.Journal - 60))
}

// resume reads the commands since the last check, if the last piece was cut.
func (h *H) resume() {
	f, err := os.Open(h.journalPath(h.st.Journal))
	if h.st.Journal == 0 || err != nil {
		h.rotate()
		return
	}
	byN := map[uint64]*Cmd{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	n := 0
	for sc.Scan() {
		var r jrec
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			break
		}
		if r.C != nil {
			r.C.Tries = 1 // it may have been sent
			h.seg = append(h.seg, r.C)
			byN[r.C.N] = r.C
			h.st.N = max(h.st.N, r.C.N)
		} else if c := byN[r.N]; c != nil {
			c.Tries = r.T
			c.answer(r.S, []byte(r.B), r.A)
			n++
		}
	}
	f.Close()
	h.jf, err = os.OpenFile(h.journalPath(h.st.Journal), os.O_APPEND|os.O_WRONLY, 0o644)
	must(err)
	if len(h.seg) > 0 {
		log.Printf("the last piece was cut: %d commands since the last check, %d with an answer", len(h.seg), n)
		for a := 1; a <= nCod; a++ {
			h.st.CodDead = nil // not known
		}
	}
}

// resend sends again what the cut piece had no answer to.
func (h *H) resend() {
	for _, c := range h.seg {
		if c.Code == 0 {
			h.pending.Add(1)
			h.inAcct[c.Acct].Add(1)
			h.ops <- c
		}
	}
	h.pending.Wait()
}

func (h *H) makeKeys() {
	h.keys = make([]string, nAcct+1)
	kd := filepath.Join(h.dir, "keys")
	os.MkdirAll(kd, 0o700)
	get := func(who, file string) string {
		if _, err := os.Stat(file); err != nil {
			out, err := exec.Command(h.bin, "keygen", "-keys", filepath.Join(kd, "keys"), who, file).CombinedOutput()
			if err != nil {
				log.Fatalf("keygen: %v %s", err, out)
			}
		}
		b, err := os.ReadFile(file)
		must(err)
		return strings.TrimSpace(string(b))
	}
	for a := 1; a <= nAcct; a++ {
		h.keys[a] = get(strconv.Itoa(a), filepath.Join(kd, strconv.Itoa(a)+".key"))
	}
	h.opKey = get("operator", filepath.Join(kd, "operator.key"))
}

// --- the engine

func (h *H) addr() string   { return fmt.Sprintf("127.0.0.1:%d", h.port) }
func (h *H) opAddr() string { return fmt.Sprintf("127.0.0.1:%d", h.port+1) }

func allSymbols() string {
	var s []string
	for i := range nSym {
		s = append(s, symName(i))
	}
	return strings.Join(s, ",")
}

func (h *H) command(data string, port int, extra []string, logName string) *exec.Cmd {
	args := append([]string{"-keys", filepath.Join(h.dir, "keys", "keys"), "-data", data, "-symbols", allSymbols(),
		"-addr", fmt.Sprintf("127.0.0.1:%d", port), "-operator-addr", fmt.Sprintf("127.0.0.1:%d", port+1)}, extra...)
	c := exec.Command(h.bin, args...)
	f, err := os.OpenFile(filepath.Join(h.dir, logName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	must(err)
	c.Stdout, c.Stderr = f, f
	return c
}

// killOld ends an engine that a cut piece left, and only that one.
func (h *H) killOld() {
	b, err := os.ReadFile(filepath.Join(h.dir, "engine.pid"))
	if err != nil {
		return
	}
	pid, _ := strconv.Atoi(string(b))
	cl, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if pid > 1 && strings.Contains(string(cl), h.dir) && strings.HasPrefix(string(cl), h.bin) {
		log.Printf("ending the engine that the cut piece left, pid %d", pid)
		syscall.Kill(pid, syscall.SIGKILL)
		time.Sleep(time.Second)
	}
}

func (h *H) spawn() {
	h.proc = h.command(filepath.Join(h.dir, "data"), h.port, h.flags(h.active()), "engine.log")
	h.lastStart = time.Now()
	must(h.proc.Start())
	os.WriteFile(filepath.Join(h.dir, "engine.pid"), []byte(strconv.Itoa(h.proc.Process.Pid)), 0o644)
	ex := make(chan error, 1)
	h.exited = ex
	go func(p *exec.Cmd) { ex <- p.Wait() }(h.proc)
	h.st.Starts++
}

func healthy(addr string) bool {
	c := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	r, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode == 200 && bytes.Contains(b, []byte(`"ok"`))
}

func (h *H) start() {
	h.spawn()
	for !healthy(h.addr()) {
		select {
		case err := <-h.exited:
			h.diff("the engine did not start: %v, see engine.log", err)
		case <-time.After(3 * time.Millisecond):
		}
		if time.Since(h.lastStart) > 5*time.Minute {
			h.diff("not ready after five minutes")
		}
	}
	t := time.Since(h.lastStart).Seconds()
	h.st.LongestReady = max(h.st.LongestReady, t)
	h.up.Store(true)
	h.stat("start", map[string]any{"ready_s": t, "flags": h.flags(h.active())})
}

func (h *H) stopEngine(sig syscall.Signal) {
	h.up.Store(false)
	h.codMu.Lock()
	h.st.CodDead = nil
	for a := 1; a <= nCod; a++ {
		if h.codLive[a].Load() {
			h.st.CodDead = append(h.st.CodDead, a)
		}
	}
	h.st.CodBound = time.Now().UnixNano()
	h.codMu.Unlock()
	h.proc.Process.Signal(sig)
	t := time.Now()
	select {
	case err := <-h.exited:
		if sig == syscall.SIGTERM && err != nil {
			h.diff("after SIGTERM the engine ended with %v", err)
		}
	case <-time.After(60 * time.Second):
		h.diff("the engine did not end in 60 s after %v", sig)
	}
	h.stat("stop", map[string]any{"signal": sig.String(), "took_s": time.Since(t).Seconds()})
}

// killOnce ends the engine in one of several ways and starts it again.
func (h *H) killOnce() {
	h.st.KillNo++
	n := h.st.KillNo
	how := "kill9"
	switch {
	case n%7 == 5:
		how = "term"
	case n%4 == 2:
		how = "snapshot"
		if name := h.waitSnapshot(240 * time.Second); name == "" {
			how = "kill9"
		} else {
			if n%8 == 2 {
				time.Sleep(time.Duration(h.between(0, 8) * float64(time.Millisecond)))
			}
			h.st.SnapKills++
			log.Printf("killing while %s is written", name)
		}
	}
	h.gate.Store(false)
	if how == "term" {
		h.st.Terms++
		h.stopEngine(syscall.SIGTERM)
	} else {
		h.st.Kills++
		h.stopEngine(syscall.SIGKILL)
		tmp, _ := filepath.Glob(filepath.Join(h.dir, "data", "*.tmp"))
		if how == "snapshot" {
			log.Printf("files left half written: %v", tmp)
		}
	}
	if n%6 == 3 { // and once or twice more within a second of the start
		for range 1 + n%2 {
			h.spawn()
			time.Sleep(time.Duration(h.between(0, 1) * float64(time.Second)))
			h.proc.Process.Signal(syscall.SIGKILL)
			<-h.exited
			h.st.Kills++
			h.st.EarlyKills++
		}
	}
	time.Sleep(time.Duration(h.between(0, 1.5) * float64(time.Second)))
	if h.fault == "log" {
		h.cutLog()
	}
	h.start()
	log.Printf("%s no %d, ready in %.3f s", how, n, time.Since(h.lastStart).Seconds())
}

// waitSnapshot returns once the engine begins to write a snapshot.
func (h *H) waitSnapshot(d time.Duration) string {
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	must(err)
	defer syscall.Close(fd)
	_, err = syscall.InotifyAddWatch(fd, filepath.Join(h.dir, "data"), syscall.IN_CREATE)
	must(err)
	buf := make([]byte, 65536)
	for t := time.Now(); time.Since(t) < d; time.Sleep(time.Millisecond) {
		n, _ := syscall.Read(fd, buf)
		if n > 0 {
			s := string(buf[:n])
			if i := strings.Index(s, ".snap.tmp"); i >= 0 {
				return s[max(0, i-22) : i+9]
			}
		}
	}
	return ""
}

// cutLog is a planted fault: the last answered commands of SYM00
// are not in the log.
func (h *H) cutLog() {
	segs, _ := filepath.Glob(filepath.Join(h.dir, "data", "SYM00.*.seg"))
	p := segs[len(segs)-1]
	b, err := os.ReadFile(p)
	must(err)
	n := len(bytes.TrimRight(b, "\x00"))
	log.Printf("planted: %s cut by 200 of %d bytes", p, n)
	must(os.Truncate(p, int64(n-200)))
	h.fault = ""
}
