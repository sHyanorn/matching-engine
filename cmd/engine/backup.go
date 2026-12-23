package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/sHyanorn/matching-engine/internal/engine"
)

// backup copies the data directory -data, which an engine may be serving, to
// the new directory TO, and prints what the copy holds (D082).
func backup(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	data := flags.String("data", "data", "data directory to copy, while an engine serves it or not")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "usage: engine backup [-data DIR] TO")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("backup: want TO, the directory to make")
	}
	to := flags.Arg(0)
	info, err := engine.Backup(*data, to)
	if err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "backup in %s: symbol_count %d, open_orders %d, commands_replayed %d\n", to, info.Symbols, info.OpenOrders, info.Commands)
	return err
}
