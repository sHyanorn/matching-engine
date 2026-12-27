// Command streams opens many streams of the channel orders, each with a key
// of its own, and reads them until it is stopped. Then it says how many
// messages came. run.sh uses it.
//
//	streams keys N FILE KEYS   write N keys to FILE, the first that of
//	                           account 1, and the keys file for them to KEYS
//	streams ADDR FILE          open a stream for each key in FILE
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/coder/websocket"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

func main() {
	var err error
	if len(os.Args) == 5 && os.Args[1] == "keys" {
		err = writeKeys(os.Args[2], os.Args[3], os.Args[4])
	} else {
		err = open(os.Args[1], os.Args[2])
	}
	if err != nil {
		log.Fatal(err)
	}
}

func writeKeys(count, file, keysFile string) error {
	n, err := strconv.Atoi(count)
	if err != nil {
		return err
	}
	var secret, lines strings.Builder
	for a := range n {
		key := auth.NewKey()
		fmt.Fprintln(&secret, key)
		fmt.Fprintln(&lines, auth.Line(engine.Account(a+1), key))
	}
	return errors.Join(os.WriteFile(file, []byte(secret.String()), 0o600), os.WriteFile(keysFile, []byte(lines.String()), 0o644))
}

func open(addr, file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var messages atomic.Int64
	var reading sync.WaitGroup
	keys := strings.Fields(string(data))
	for _, key := range keys {
		conn, _, err := websocket.Dial(ctx, "ws://"+addr+"/v1/stream", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
		if err != nil {
			return err
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"op":"subscribe","channels":["orders"]}`)); err != nil {
			return err
		}
		if _, data, err := conn.Read(ctx); err != nil || !strings.Contains(string(data), `"subscribed"`) {
			return fmt.Errorf("subscribing: %s %w", data, err)
		}
		reading.Go(func() {
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					if ctx.Err() == nil {
						log.Print(err) // the engine closed it
					}
					return
				}
				messages.Add(1)
			}
		})
	}
	fmt.Println("open", len(keys)) // run.sh waits for this line
	reading.Wait()
	fmt.Println("messages", messages.Load())
	return nil
}
