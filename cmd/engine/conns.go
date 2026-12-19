package main

import (
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
)

// connLimit caps the network connections all of the engine's listeners
// hold open at once, so that no connection takes a file a symbol's log
// needs (engine.Engine.MaxConns). A listener accepts each connection and
// closes it at once while max are open.
type connLimit struct {
	max    int64
	open   atomic.Int64
	full   atomic.Bool // a connection was refused since the last one served
	logger *slog.Logger
}

// listen returns ln, a TCP listener, with its connections counted against
// c. A nil c leaves ln as it is.
func (c *connLimit) listen(ln net.Listener) net.Listener {
	if c == nil {
		return ln
	}
	return &limitListener{TCPListener: ln.(*net.TCPListener), c: c}
}

type limitListener struct {
	*net.TCPListener
	c *connLimit
}

func (l *limitListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptTCP()
		if err != nil {
			return nil, err
		}
		if l.c.open.Add(1) <= l.c.max {
			l.c.full.Store(false)
			return &limitConn{TCPConn: conn, c: l.c}, nil
		}
		l.c.open.Add(-1)
		_ = conn.Close() // refused; nothing was read or written
		if !l.c.full.Swap(true) {
			l.c.logger.Warn("refusing network connections: the limit on open files leaves room for no more", "open", l.c.max)
		}
	}
}

// limitConn keeps every method of the TCP connection, so that OE1's spin
// still reaches its socket, and gives its place back once closed.
type limitConn struct {
	*net.TCPConn
	c    *connLimit
	once sync.Once
}

func (c *limitConn) Close() error {
	err := c.TCPConn.Close()
	c.once.Do(func() { c.c.open.Add(-1) })
	return err
}
