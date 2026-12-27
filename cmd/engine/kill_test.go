package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// buildEngine compiles this command, with any extra flags of go build, into
// a temporary directory.
func buildEngine(t *testing.T, flags ...string) string {
	t.Helper()
	gotool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command to build the engine with")
	}
	bin := filepath.Join(t.TempDir(), "engine")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	args := append([]string{"build", "-o", bin}, flags...)
	if out, err := exec.Command(gotool, append(args, ".")...).CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// process is the engine running as a child process.
type process struct {
	cmd    *exec.Cmd
	base   string // http://host:port
	ops    string // the same of the operator's port, with -operator-addr
	stderr bytes.Buffer
}

// startProcess runs the engine binary on dir, with any extra flags, and
// waits for its listening line. An engine that finds dir still locked is
// started again: Windows releases the lock of a killed process some time
// after it exits. The process is killed when the test ends, if it still
// runs, and its stderr logged if the test failed.
func startProcess(t *testing.T, bin, dir string, flags ...string) *process {
	t.Helper()
	for deadline := time.Now().Add(waitFor); ; time.Sleep(50 * time.Millisecond) {
		p, line := tryStart(t, bin, dir, flags...)
		if addr, ok := strings.CutPrefix(strings.TrimSpace(line), "listening on "); ok {
			p.base = "http://" + addr
			return p
		}
		p.exited() // or it hangs before listening
		if !strings.Contains(p.stderr.String(), "in use by another engine") || time.Now().After(deadline) {
			t.Fatalf("stdout %q, want \"listening on HOST:PORT\"", line)
		}
	}
}

// tryStart starts the engine and returns its first line of stdout, or what
// it wrote before it exited or waitFor passed.
func tryStart(t *testing.T, bin, dir string, flags ...string) (*process, string) {
	t.Helper()
	args := append([]string{"-addr", "127.0.0.1:0", "-data", dir, "-symbols", symbol, "-keys", keysFile(t)}, flags...)
	p := &process{cmd: exec.Command(bin, args...)}
	p.cmd.Stderr = &p.stderr
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.kill(t)
		if t.Failed() {
			t.Logf("stderr of engine %d:\n%s", p.cmd.Process.Pid, &p.stderr)
		}
	})
	lines := make(chan string, 1)
	go func() {
		br := bufio.NewReader(stdout)
		line, _ := br.ReadString('\n')
		if slices.Contains(flags, "-operator-addr") {
			second, _ := br.ReadString('\n')
			p.ops = "http://" + strings.TrimPrefix(strings.TrimSpace(second), "operator listening on ")
		}
		lines <- line
		_, _ = br.WriteTo(io.Discard) // until the process exits
	}()
	select {
	case line := <-lines:
		return p, line
	case <-time.After(waitFor):
		return p, ""
	}
}

// kill ends the process at once, as a crash would: SIGKILL on Unix,
// TerminateProcess on Windows. Nothing runs in it afterwards, so no
// buffer is flushed and no log is synced or closed.
func (p *process) kill(t *testing.T) {
	t.Helper()
	if p.cmd.ProcessState != nil {
		return
	}
	if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill: %v", err)
	}
	_ = p.cmd.Wait() // reports the kill
	if p.cmd.ProcessState.ExitCode() == 2 {
		t.Error("the engine had crashed before it was killed")
	}
}

// exited waits, for waitFor at most, until the process ends by itself, kills
// it if it does not, and reports which. On Windows kill fails on a process
// that has ended and that nothing has waited for.
func (p *process) exited() bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = p.cmd.Wait() // the caller reads ProcessState
	}()
	select {
	case <-done:
		return true
	case <-time.After(waitFor):
		_ = p.cmd.Process.Kill()
		<-done
		return false
	}
}

func deleteOrder(c *http.Client, base string, id uint64) outcome {
	return change(c, http.MethodDelete, orderURL(base, id), "")
}

// change sends a request that is neither GET nor POST.
func change(c *http.Client, method, url, body string) outcome {
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		return outcome{err: err}
	}
	resp, err := c.Do(req)
	if err != nil {
		return outcome{err: err}
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close() // the read error, if any, is the one to report
	if err != nil {
		return outcome{err: err}
	}
	return outcome{status: resp.StatusCode, body: b}
}

// TestKillUnderLoad kills the engine process six times while all that changes
// an order goes on at once, on two symbols: traders of three accounts, whose
// orders stop at their own, send orders that trade with each other, amends and
// cancels, those of the last account also stop orders, which the trades of all
// trigger, the operator halts and resumes the symbols and cancels all orders
// of account 2, and streams of account 1 that ask for cancel_on_disconnect
// break. After each restart on the same data directory every acknowledged
// command has survived (D017, D031): every trade, each account's list of open
// orders, every order and the books, as floor.check says. An order or an amend
// whose answer was lost is sent again and must not be done twice, and no order
// is open that a cancel of all had to reach.
//
// Three programs that have only the stream of one account, over a network
// that is cut again and again, and an operator that follows the trades are
// compared with that at the end. Each stream told of its account's side of
// every trade, once and in order, of no other, and of the end of each of its
// orders. It does not cover a machine crash, which can lose the last unsynced
// interval.
func TestKillUnderLoad(t *testing.T) { eachWay(t, killUnderLoad) }

func killUnderLoad(t *testing.T, idle []string) {
	const kills, ackTarget = 6, 1000 // acknowledged orders before each kill, at least
	bin := buildEngine(t)
	dir := t.TempDir()
	f, flags := newFloor(t, 16, idle, "BTC-USD", "ETH-USD")
	flags = append(flags, "-segment-size", "16384") // snapshots all the time
	stream, operator := f.streamSweeper(1), f.operatorSweeper(2)
	f.sweepers = []*sweeper{stream, operator}
	network := newBadNetwork(t)
	reading, streams, stopStreams := f.followAll(t, network)
	start := func() *process {
		p := startProcess(t, bin, dir, flags...)
		addr := strings.TrimPrefix(p.base, "http://")
		network.to.Store(&addr)
		f.settle(t, p)
		f.check(t, p)
		return p
	}
	r := rand.New(rand.NewPCG(11, 12))
	p := start()
	acked, thrown, amends := int64(0), 0, 0 // answers thrown away
	for kill := range kills {
		cuts := network.cuts.Load()
		acks, wait := f.run(t, p)
		for deadline := time.Now().Add(waitFor); acks.Load() < ackTarget || (network.cuts.Load() < cuts+10 && reading.Err() == nil); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%d orders acknowledged and %d connections cut within %v, want %d and 10", acks.Load(), network.cuts.Load()-cuts, waitFor, ackTarget)
			}
		}
		time.Sleep(time.Duration(r.IntN(200)) * time.Millisecond)
		if kill%2 == 1 {
			// The next kill comes while the engine cancels for a stream that
			// has just been cut.
			select {
			case stream.finish <- struct{}{}:
				time.Sleep(time.Duration(r.IntN(4000)) * time.Microsecond)
			case <-time.After(waitFor):
				t.Fatal("account 1 has no stream to cut")
			}
		}
		p.kill(t)
		wait()
		acked += acks.Load()
		for _, w := range f.traders {
			for _, o := range w.amended {
				if o.lost.thrown {
					amends++
				}
			}
			for _, o := range w.unanswered {
				if o.thrown != 0 {
					thrown++
				}
			}
		}
		p = start()
	}
	f.checkEveryOrder(t, p.base)
	stopStreams()
	joins := f.checkStreams(t, p, network, streams)

	if thrown == 0 || amends == 0 {
		t.Errorf("%d answers to orders and %d to amends were thrown away, want some of both", thrown, amends)
	}
	if len(f.tape["BTC-USD"]) < 500 || len(f.tape["ETH-USD"]) < 500 {
		t.Errorf("%d and %d trades, want the orders to trade", len(f.tape["BTC-USD"]), len(f.tape["ETH-USD"]))
	}
	if f.partly < 50 || f.stopped < f.partly+50 {
		t.Errorf("%d orders stopped at one of their account, %d of them after a trade; want many of both", f.stopped, f.partly)
	}
	if f.amends < 100 {
		t.Errorf("%d amends done, want many", f.amends)
	}
	if stream.killed == 0 || stream.sweeps == stream.killed || operator.count < 50 {
		t.Errorf("%d streams that asked for the cancels broke, %d of them by a kill, want some of both; the operator canceled %d orders, want many", stream.sweeps, stream.killed, operator.count)
	}
	if s := f.stops; s.triggered < 100 || s.canceled < 20 || s.amended < 30 || s.refused < 2 {
		t.Errorf("%v; want many of each", &s)
	}
	t.Log(&f.stops)
	t.Logf("%d orders acknowledged, %d of the answers thrown away; %d amends, %d answers thrown away; %d and %d trades; %d orders stopped at one of their account, %d of them after a trade; %d streams broke that asked for the cancels, %d by a kill; the operator canceled %d orders in %d requests; %d connections cut, %d subscriptions",
		acked, thrown, f.amends, amends, len(f.tape["BTC-USD"]), len(f.tape["ETH-USD"]), f.stopped, f.partly, stream.sweeps, stream.killed, operator.count, operator.sweeps, network.cuts.Load(), joins)
}
