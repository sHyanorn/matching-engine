package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestKillWhileSymbolsAreMade kills the engine while it makes the files of
// 300 new symbols, once some of the logs are there. No log may stand without
// its first segment, which a start refuses as an incomplete copy (D081), and
// the next start must serve.
func TestKillWhileSymbolsAreMade(t *testing.T) {
	bin := buildEngine(t)
	var symbols []string
	for i := range 300 {
		symbols = append(symbols, fmt.Sprintf("S%03d", i))
	}
	keys := keysFile(t)
	list := func(dir, ext string) []string {
		paths, err := filepath.Glob(filepath.Join(dir, "*"+ext))
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}
	partial := 0
	for kill := range 10 {
		dir := t.TempDir()
		cmd := exec.Command(bin, "-addr", "127.0.0.1:0", "-data", dir, "-symbols", strings.Join(symbols, ","), "-keys", keys)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(waitFor); len(list(dir, ".log")) < 1+20*kill && time.Now().Before(deadline); {
			time.Sleep(100 * time.Microsecond)
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait() // reports the kill
		logs := list(dir, ".log")
		if n := len(logs); n > 0 && n < len(symbols) {
			partial++
		}
		for _, log := range logs {
			seg := strings.TrimSuffix(log, ".log") + ".0000000000000001.seg"
			if _, err := os.Stat(seg); err != nil {
				t.Fatalf("after kill %d, with %d logs: %v", kill, len(logs), err)
			}
		}
		startProcess(t, bin, dir, "-symbols", strings.Join(symbols, ",")).kill(t)
	}
	if partial == 0 {
		t.Error("no kill came while the logs were being made")
	}
	t.Logf("%d of 10 kills came while the logs were being made", partial)
}
