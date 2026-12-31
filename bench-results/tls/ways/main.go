//go:build linux

// Command ways times orders that reach an engine in several ways, such as in
// clear and through TLS, or several engines. run.sh uses it, and
// ../keys/orders.sh.
//
//	ways [-one N] [-each N] [-symbol S] KEYFILE CA.pem ROUNDS WAY...
//
// A WAY is PROTOCOL,NAME,ADDRESS,PROCESSES: http or oe, a name, an address with
// tls: before it for TLS, and the IDs of the processes that serve it, joined
// by +. Each round takes every way once, from another one on, and every second
// round backwards. An order is a limit order with ioc that trades with nothing,
// on the first symbol of the engine, which is -symbol.
//
// It prints a line for each round and way, and at the end how each way
// compares with the first of its protocol in the same round:
//
//	p50, p99   from order to answer on one connection, of -one orders
//	cpu        CPU time of the processes for an order, with 16 connections
//	           that send -each orders
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sHyanorn/matching-engine/book"
	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

const connections = 16

type way struct {
	proto, name, addr string
	pids              []string
	p50, p99, cpu     []float64 // µs, by round
}

var (
	key   auth.Key
	roots = x509.NewCertPool()
	one   = flag.Int("one", 1000, "orders on one connection")
	each  = flag.Int("each", 400, "orders on each of 16 connections")
	on    = flag.String("symbol", "A", "the first symbol of the engine")
)

func main() {
	log.SetFlags(0)
	flag.Parse()
	var err error
	if key, err = auth.ReadKeyFile(flag.Arg(0)); err != nil {
		log.Fatal(err)
	}
	ca, err := os.ReadFile(flag.Arg(1))
	if err != nil {
		log.Fatal(err)
	}
	roots.AppendCertsFromPEM(ca)
	rounds, err := strconv.Atoi(flag.Arg(2))
	if err != nil {
		log.Fatal(err)
	}
	var ways []*way
	for _, arg := range flag.Args()[3:] {
		f := strings.Split(arg, ",")
		ways = append(ways, &way{proto: f[0], name: f[1], addr: f[2], pids: strings.Split(f[3], "+")})
	}
	for r := range rounds + 1 { // round 0 warms up and does not count
		for i := range ways {
			if r%2 == 1 {
				i = len(ways) - 1 - i
			}
			w := ways[(i+r)%len(ways)]
			if err := w.round(); err != nil {
				log.Fatal(w.proto, " ", w.name, ": ", err)
			}
			if r == 0 {
				w.p50, w.p99, w.cpu = nil, nil, nil
				continue
			}
			fmt.Printf("round %d %s %s p50 %.1f p99 %.1f cpu %.1f\n", r, w.proto, w.name, w.p50[r-1], w.p99[r-1], w.cpu[r-1])
		}
	}
	for _, w := range ways {
		first := ways[slices.IndexFunc(ways, func(f *way) bool { return f.proto == w.proto })]
		fmt.Printf("%s %s: p50 %s, p99 %s, cpu %s\n", w.proto, w.name, against(w.p50, first.p50), against(w.p99, first.p99), against(w.cpu, first.cpu))
	}
}

// against writes the median of a, and the median and range of a/b by round.
func against(a, b []float64) string {
	ratios := make([]float64, len(a))
	for i := range a {
		ratios[i] = a[i] / b[i]
	}
	return fmt.Sprintf("%.1f µs, ratio %.4f (%.3f to %.3f)", median(a), median(ratios), slices.Min(ratios), slices.Max(ratios))
}

func median(v []float64) float64 {
	s := slices.Sorted(slices.Values(v))
	return (s[(len(s)-1)/2] + s[len(s)/2]) / 2
}

func (w *way) round() error {
	send, end, err := w.connect()
	if err != nil {
		return err
	}
	took := make([]float64, *one)
	for i := range took {
		start := time.Now()
		if err := send(); err != nil {
			return err
		}
		took[i] = float64(time.Since(start).Nanoseconds()) / 1e3
	}
	end()
	slices.Sort(took)
	w.p50, w.p99 = append(w.p50, took[*one/2]), append(w.p99, took[*one*99/100])

	before := cpu(w.pids)
	errs := make([]error, connections)
	var wg sync.WaitGroup
	for c := range connections {
		wg.Go(func() {
			send, end, err := w.connect()
			for i := 0; i < *each && err == nil; i++ {
				err = send()
			}
			if errs[c] = err; err == nil {
				end()
			}
		})
	}
	wg.Wait()
	w.cpu = append(w.cpu, (cpu(w.pids)-before)/float64(connections**each))
	return errors.Join(errs...)
}

// connect opens a connection of the way. send places an order over it and
// waits for the answer.
func (w *way) connect() (send func() error, end func(), err error) {
	dial := func() (net.Conn, error) {
		if addr, ok := strings.CutPrefix(w.addr, "tls:"); ok {
			return tls.Dial("tcp", addr, &tls.Config{RootCAs: roots, ServerName: "localhost"})
		}
		return net.Dial("tcp", w.addr)
	}
	if w.proto == "http" {
		t := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return dial() }}
		c := &http.Client{Transport: t}
		return func() error { return post(c) }, t.CloseIdleConnections, nil
	}
	nc, err := dial()
	if err != nil {
		return nil, nil, err
	}
	if _, err := nc.Write(oe.Login{Version: oe.Version, Key: key}.Append(nil)); err != nil {
		return nil, nil, err
	}
	in := &frames{nc: nc, buf: make([]byte, 64<<10)}
	if err := in.until(oe.TypeSymbol); err != nil {
		return nil, nil, err
	}
	var seq uint64
	var out []byte
	return func() error {
		seq++
		out = oe.NewOrder{ClientSeq: seq, Side: book.Buy, Type: book.Limit, TIF: book.IOC, Price: 100, Qty: 1}.Append(out[:0])
		if _, err := nc.Write(out); err != nil {
			return err
		}
		return in.until(oe.TypeDone)
	}, func() { _ = nc.Close() }, nil
}

func post(c *http.Client) error {
	req, err := http.NewRequest(http.MethodPost, "http://localhost/v1/orders", strings.NewReader(`{"symbol":"`+*on+`","side":"buy","type":"limit","tif":"ioc","price":100,"qty":1}`)) // dial adds the TLS
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key.String())
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if b, err := io.ReadAll(res.Body); err != nil || res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s %w", res.Status, b, err)
	}
	return nil
}

type frames struct {
	nc   net.Conn
	buf  []byte
	have int
}

// until reads frames up to the first of type t.
func (f *frames) until(t oe.Type) error {
	for {
		got, _, size, err := oe.Next(f.buf[:f.have])
		if err != nil {
			return err
		}
		if size > 0 {
			f.have = copy(f.buf, f.buf[size:f.have])
			if got == t {
				return nil
			}
			continue
		}
		n, err := f.nc.Read(f.buf[f.have:])
		if err != nil {
			return err
		}
		f.have += n
	}
}

// cpu returns the CPU time that the processes have used, in µs, that of
// threads that have ended too.
func cpu(pids []string) (total float64) {
	for _, pid := range pids {
		n, err := strconv.Atoi(pid)
		if err != nil {
			log.Fatal(err)
		}
		var t unix.Timespec
		if err := unix.ClockGettime(int32(^n<<3|2), &t); err != nil { // the clock of process n, as clock_getcpuclockid makes it
			log.Fatal("no process ", pid, ": ", err)
		}
		total += float64(t.Nano()) / 1e3
	}
	return total
}
