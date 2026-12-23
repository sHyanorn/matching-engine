package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestConnectionsLeaveSymbolsTheirFiles: with the limit on open files at
// what 100 symbols need and the 32 network connections the engine leaves
// room for, 80 WebSocket clients take no file a symbol's log needs. The
// engine, a process of its own under that limit, holds 32 connections
// across its listeners and closes the others at once; 30 orders on each
// symbol, which have each create its next segment, leave every symbol
// serving; and a closed connection frees its place.
func TestConnectionsLeaveSymbolsTheirFiles(t *testing.T) {
	const n, own, conns, clients = 100, 28, 32, 80
	limit := 2*n + 32 + own + conns // openFiles(100), then the connections
	bin := buildEngine(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pprofAddr := l.Addr().String() // free for the engine, almost surely
	_ = l.Close()
	dir, keys := t.TempDir(), keysFile(t)
	if err := keygen([]string{"-keys", keys, "operator", filepath.Join(t.TempDir(), "operator")}, nil); err != nil {
		t.Fatal(err)
	}
	p := &process{cmd: exec.Command("sh", "-c", `ulimit -n "$0" && exec "$@"`, strconv.Itoa(limit), bin,
		"-addr", "127.0.0.1:0", "-data", dir, "-symbols-file", writeSymbols(t, n), "-keys", keys,
		"-segment-size", "2048", "-oe-addr", "127.0.0.1:0", "-operator-addr", "127.0.0.1:0", "-pprof", pprofAddr)}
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
			t.Logf("stderr of the engine:\n%s", &p.stderr)
		}
	})
	lines := make(chan []string, 1)
	go func() {
		br := bufio.NewReader(stdout)
		var got []string
		for range 2 {
			line, _ := br.ReadString('\n')
			got = append(got, strings.TrimSpace(line))
		}
		lines <- got
		_, _ = br.WriteTo(io.Discard) // until the process exits
	}()
	var addr, oeAddr string
	select {
	case got := <-lines:
		var ok1, ok2 bool
		addr, ok1 = strings.CutPrefix(got[0], "listening on ")
		oeAddr, ok2 = strings.CutPrefix(got[1], "oe listening on ")
		if !ok1 || !ok2 {
			t.Fatalf("stdout %q, want the listening lines", got)
		}
	case <-time.After(waitFor):
		t.Fatalf("the engine wrote no listening lines within %v", waitFor)
	}
	base := "http://" + addr

	// Each symbol holds its segment open now. Of the engine's own files the
	// snapshotter's and the order IDs' are missing, a connection each of the
	// four listeners refuses, and two for each of four scrapes.
	files, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", p.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(files) - n + 2 + 4 + 2*4; got > own {
		t.Errorf("the engine can hold %d files of its own open, and openFiles counts %d", got, own)
	}

	c := newClient(t, true)
	if o := get(t, c, base+"/healthz"); o.status != http.StatusOK { // opens the connection the orders use
		t.Fatalf("/healthz: %d %s", o.status, o.body)
	}
	stream := "ws" + strings.TrimPrefix(base, "http") + "/v1/stream"
	dial := func() (*websocket.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), waitFor)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, stream, nil)
		return conn, err
	}
	var open []*websocket.Conn
	defer func() {
		for _, conn := range open {
			_ = conn.CloseNow()
		}
	}()
	for range clients {
		if conn, err := dial(); err == nil {
			open = append(open, conn)
		}
	}
	if len(open) != conns-1 {
		t.Errorf("%d of %d WebSocket clients connected beside the REST client, want %d", len(open), clients, conns-1)
	}
	// Every place is taken: OE1 and pprof refuse too.
	if conn, err := net.Dial("tcp", oeAddr); err == nil {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err = conn.Read(make([]byte, 1))
		_ = conn.Close()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("the OE1 listener served a connection with every place taken")
		}
	}
	pc := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: waitFor}
	if resp, err := pc.Get("http://" + pprofAddr + "/debug/pprof/cmdline"); err == nil {
		_ = resp.Body.Close()
		t.Errorf("pprof answered %s with every place taken", resp.Status)
	}

	failed := 0
	for i := range n {
		for j := range 30 {
			o := post(c, base, fmt.Sprintf(`{"symbol":"S%d","side":"buy","type":"limit","price":%d,"qty":1}`, i, 100+j))
			if o.err != nil {
				t.Fatalf("POST: %v", o.err)
			}
			if o.status != http.StatusOK {
				failed++
			}
		}
	}
	// Every symbol is past half its segment and creates the next one.
	nexts := func() int {
		m, err := filepath.Glob(filepath.Join(dir, "*.next"))
		if err != nil {
			t.Fatal(err)
		}
		return len(m)
	}
	for deadline := time.Now().Add(3 * waitFor); nexts() < n && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if o := get(t, c, base+"/healthz"); failed > 0 || nexts() < n || string(o.body) != `{"status":"ok"}`+"\n" {
		t.Errorf("%d orders failed, %d of %d symbols made their next segment, /healthz %s; want every symbol serving", failed, nexts(), n, o.body)
	}

	for _, conn := range open {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}
	open = nil
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		conn, err := dial()
		if err == nil {
			_ = conn.CloseNow()
			break
		}
		if time.Since(start) > waitFor {
			t.Fatalf("no WebSocket client connected within %v of the others closing: %v", waitFor, err)
		}
	}
}
