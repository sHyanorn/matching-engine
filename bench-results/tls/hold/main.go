// Command hold keeps what a client of an engine can have open, and says when
// each ends. proxy.sh uses it.
//
//	hold KEYFILE CA.pem HTTP OE FOR [STREAMS]
//
// HTTP and OE are addresses, with tls: before them for TLS. It places an
// order that rests, and opens
//
//	own     a stream of the channel orders that asks for cancel_on_disconnect
//	quiet   a stream of the trades of a symbol that has none
//	oe      a session of OE1 with nothing but its heartbeats
//
// With STREAMS it opens that many quiet streams and nothing else. It prints
// "open", then a line for each that ends, and after FOR what is still open.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/oe"
)

var (
	key  auth.Key
	conf = &tls.Config{RootCAs: x509.NewCertPool()}
	ends = make(chan string)
)

func main() {
	log.SetFlags(0)
	log.SetOutput(os.Stdout)
	var err error
	if key, err = auth.ReadKeyFile(os.Args[1]); err != nil {
		log.Fatal(err)
	}
	ca, err := os.ReadFile(os.Args[2])
	if err != nil || !conf.RootCAs.AppendCertsFromPEM(ca) {
		log.Fatal("no certificate in ", os.Args[2], err)
	}
	web, orders := os.Args[3], os.Args[4]
	last, err := time.ParseDuration(os.Args[5])
	if err != nil {
		log.Fatal(err)
	}
	open := 3
	if len(os.Args) > 6 {
		if open, err = strconv.Atoi(os.Args[6]); err != nil {
			log.Fatal(err)
		}
		for i := range open {
			stream(fmt.Sprint("quiet ", i), web, `{"op":"subscribe","channels":["trades:ZETA"]}`)
		}
	} else {
		place(web)
		stream("own", web, `{"op":"subscribe","channels":["orders"],"cancel_on_disconnect":true}`)
		stream("quiet", web, `{"op":"subscribe","channels":["trades:ZETA"]}`)
		session(orders)
	}
	start := time.Now()
	log.Print("open")
	for over := time.After(last); ; {
		select {
		case end := <-ends:
			open--
			log.Printf("%s after %.1f s: %s", time.Now().UTC().Format("15:04:05.000"), time.Since(start).Seconds(), end)
		case <-over:
			log.Printf("after %v %d are open", last, open)
			return
		}
	}
}

func scheme(addr, name string) (url string, client *http.Client) {
	if bare, ok := strings.CutPrefix(addr, "tls:"); ok {
		return name + "s://" + bare, &http.Client{Transport: &http.Transport{TLSClientConfig: conf}}
	}
	return name + "://" + addr, &http.Client{}
}

func place(addr string) {
	url, client := scheme(addr, "http")
	req, err := http.NewRequest(http.MethodPost, url+"/v1/orders", strings.NewReader(`{"symbol":"ACME","side":"buy","type":"limit","price":100,"qty":1}`))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key.String())
	res, err := client.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	if b, err := io.ReadAll(res.Body); err != nil || res.StatusCode != http.StatusOK {
		log.Fatalf("placing: %s %s %v", res.Status, b, err)
	}
}

func stream(name, addr, subscribe string) {
	url, client := scheme(addr, "ws")
	c, _, err := websocket.Dial(context.Background(), url+"/v1/stream", &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{"Authorization": {"Bearer " + key.String()}},
	})
	if err == nil {
		err = c.Write(context.Background(), websocket.MessageText, []byte(subscribe))
	}
	if err != nil {
		log.Fatal(name, ": ", err)
	}
	subscribed := make(chan struct{}, 1)
	go func() {
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				ends <- name + ": " + err.Error()
				return
			}
			select {
			case subscribed <- struct{}{}:
			default:
			}
		}
	}()
	<-subscribed
}

func session(addr string) {
	var c net.Conn
	var err error
	if bare, ok := strings.CutPrefix(addr, "tls:"); ok {
		c, err = tls.Dial("tcp", bare, conf)
	} else {
		c, err = net.Dial("tcp", addr)
	}
	if err == nil {
		_, err = c.Write(oe.Login{Version: oe.Version, Key: key}.Append(nil))
	}
	if err != nil {
		log.Fatal("oe: ", err)
	}
	go func() {
		for err == nil {
			time.Sleep(time.Second)
			_, err = c.Write(oe.Heartbeat{}.Append(nil))
		}
	}()
	go func() {
		n, err := io.Copy(io.Discard, c)
		ends <- fmt.Sprintf("oe: the end after %d bytes, %v", n, err)
	}()
}
