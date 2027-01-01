package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/sHyanorn/matching-engine/internal/auth"
	"github.com/sHyanorn/matching-engine/internal/engine"
)

// keygen makes sure the file KEYFILE holds a key for ACCOUNT, a number or
// the word operator, and that the keys file given with -keys lists it. A
// missing KEYFILE gets a new key from crypto/rand, readable by its owner
// only; an existing one is kept, so running keygen again changes nothing. An
// existing key that the keys file does not list is refused: its line may
// have been taken out because the key leaked (D083). Without -keys the key's
// line for a keys file is printed instead.
func keygen(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("keygen", flag.ContinueOnError)
	keysPath := flags.String("keys", "", "keys file to add the key's line to, created if missing; without it the line is printed")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), "usage: engine keygen [-keys FILE] ACCOUNT KEYFILE")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 2 {
		return errors.New("keygen: want ACCOUNT KEYFILE")
	}
	account, err := auth.ParseHolder(flags.Arg(0))
	if err != nil {
		return fmt.Errorf("keygen: %w", err)
	}
	keyPath := flags.Arg(1)
	key, err := auth.ReadKeyFile(keyPath)
	isNew := errors.Is(err, fs.ErrNotExist)
	if isNew {
		key = auth.NewKey()
		err = write(keyPath, key.String()+"\n", os.O_EXCL, 0o600)
	}
	if err != nil {
		return fmt.Errorf("keygen: %w", err)
	}
	line := auth.Line(account, key)
	if *keysPath == "" {
		_, err := fmt.Fprintln(stdout, line)
		return err
	}
	listed, err := lists(*keysPath, account, key)
	switch {
	case err == nil && !listed && !isNew:
		err = fmt.Errorf("%s holds a key that %s does not list, so it may have leaked or be easy to guess. "+
			"Delete %s, and keygen makes a new key", keyPath, *keysPath, keyPath)
	case err == nil && !listed:
		err = addLine(*keysPath, line)
	}
	if err != nil {
		return fmt.Errorf("keygen: %w", err)
	}
	return nil
}

// write opens the file at path with flags, making it with perm if it is
// missing, writes data to it and fsyncs it.
func write(path, data string, flags int, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|flags, perm)
	if err != nil {
		return err
	}
	_, err = f.WriteString(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// lists reports whether the keys file at path, which may be missing, lists
// key for account. A key listed for another account, or a file that is not a
// keys file, is an error.
func lists(path string, account engine.Account, key auth.Key) (bool, error) {
	keys, err := auth.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, auth.ErrNoKeys):
		return false, nil
	case err != nil:
		return false, err
	}
	a, ok := keys.Holder(key)
	if ok && a != account {
		return false, fmt.Errorf("%s lists this key for account %s, not %s", path, auth.HolderName(a), auth.HolderName(account))
	}
	return ok, nil
}

// addLine appends line to the keys file at path, which it makes if missing.
func addLine(path, line string) error {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(data) > 0 && data[len(data)-1] != '\n' {
		line = "\n" + line
	}
	return write(path, line+"\n", os.O_APPEND, 0o644)
}
