//go:build unix

package api_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// smallBuffers returns a socket option setter that shrinks the buffer opt
// (SO_SNDBUF or SO_RCVBUF), so a peer that does not read stalls writes
// after a few kilobytes.
func smallBuffers(opt int) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) { serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, opt, 4096) })
		return errors.Join(err, serr)
	}
}

// slowEnv serves from a listener whose connections have a small send
// buffer.
func slowEnv(t *testing.T, cfg envConfig) *testEnv {
	t.Helper()
	lc := net.ListenConfig{Control: smallBuffers(syscall.SO_SNDBUF)}
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.listener = ln
	return newEnv(t, cfg)
}

// dialNoRead opens a WebSocket connection with a small receive buffer, and
// header in the handshake. The test reads from it only when it chooses to.
func dialNoRead(t *testing.T, env *testEnv, header http.Header) *websocket.Conn {
	t.Helper()
	d := &net.Dialer{Control: smallBuffers(syscall.SO_RCVBUF)}
	client := &http.Client{Transport: &http.Transport{DialContext: d.DialContext}}
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, env.streamURL(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(64 << 20)
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// Snapshots queued for a client that does not read are bounded in bytes:
// past the limit the client is disconnected as a slow consumer, long
// before the write timeout. TestBacklogBound covers the bound beside a
// message over the limit.
func TestStreamBacklogBoundedInBytes(t *testing.T) {
	env := slowEnv(t, envConfig{writeTimeout: 5 * time.Minute})
	restBids(t, env, 2000) // a snapshot of about 80 KB
	conn := dialNoRead(t, env, nil)
	for range 30 {
		writeMsg(t, conn, `{"op":"subscribe","channels":["book:BTC-USD"]}`)
		writeMsg(t, conn, `{"op":"unsubscribe","channels":["book:BTC-USD"]}`)
	}
	// Read nothing until the server has given up on the client. One that
	// reads while a busy server is still queueing snapshots keeps up with it.
	for deadline := time.Now().Add(time.Minute); env.metrics(t).value("matching_engine_ws_disconnects_total", "reason", "slow_consumer_bytes") == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the client is still connected after a minute")
		}
	}
	requireClose(t, newStream(conn).closeError(t), websocket.StatusPolicyViolation, "slow consumer")
	expectDisconnects(t, env, "slow_consumer_bytes", 1)
}

// A message whose write stalls past the write timeout ends the connection
// with a close frame once the client reads again.
func TestStalledWriteEndsWithCloseFrame(t *testing.T) {
	env := slowEnv(t, envConfig{writeTimeout: 200 * time.Millisecond})
	restBids(t, env, 2000)
	conn := dialNoRead(t, env, nil)
	writeMsg(t, conn, `{"op":"subscribe","channels":["book:BTC-USD"]}`)
	time.Sleep(time.Second) // the snapshot's write stalls meanwhile
	requireClose(t, newStream(conn).closeError(t), websocket.StatusPolicyViolation, "slow consumer")
	expectDisconnects(t, env, "slow_consumer_write", 1)
}

// TestOrdersChannelPause: a client of the channel orders that is behind stops
// reading for 6 s, which is less than the write timeout, while the network is
// full. It is not closed, though a ping has to wait all the time behind a
// message, and the WebSocket library gives one up after 5 s.
func TestOrdersChannelPause(t *testing.T) {
	if testing.Short() {
		t.Skip("takes 10 s")
	}
	const timeout, events = 7 * time.Second, 5000
	env := slowEnv(t, envConfig{writeTimeout: timeout})
	env.endAtOnce(t, 0, events)
	conn := dialNoRead(t, env, http.Header{"Authorization": {"Bearer " + env.key.String()}})
	writeMsg(t, conn, `{"op":"subscribe","channels":["orders"],"after":{}}`)
	begun := time.Now()
	if m, raw := readOwn(t, conn); m.Type != "subscribed" {
		t.Fatalf("subscribing: %s", raw)
	}
	var f follows
	for paused := false; f.events < events; {
		m, _ := readOwn(t, conn)
		f.take(t, m)
		switch {
		case paused:
		case time.Since(begun) < timeout/2-300*time.Millisecond:
			time.Sleep(100 * time.Millisecond)
		default: // the first ping of those that come in any case is due
			time.Sleep(6 * time.Second)
			paused = true
		}
	}
}
