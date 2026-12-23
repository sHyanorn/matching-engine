package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// TestRefusedAccessNamesTheUser: an access to a file that is refused says
// which user needs the directory, and a refused port does not.
func TestRefusedAccessNamesTheUser(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no user IDs on Windows")
	}
	refused := fmt.Errorf("engine: %w", &fs.PathError{Op: "open", Path: "/data/LOCK", Err: syscall.EACCES})
	want := fmt.Sprintf("open /data/LOCK: permission denied: the engine runs as user %d, to whom the directory must belong", os.Getuid())
	if got := withOwner(refused); !strings.Contains(got.Error(), want) || !errors.Is(got, fs.ErrPermission) {
		t.Errorf("got %q, want it to hold %q", got, want)
	}
	for _, err := range []error{nil, errors.New("other"), &net.OpError{Op: "listen", Net: "tcp", Err: os.NewSyscallError("bind", syscall.EACCES)}} {
		if got := withOwner(err); fmt.Sprint(got) != fmt.Sprint(err) {
			t.Errorf("%v became %v", err, got)
		}
	}
}
