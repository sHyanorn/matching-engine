package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestBackupThroughTheProgram copies the directory of a running engine with
// engine backup and starts another engine from the copy. It has the same
// orders, and its log gives the numbers the backup printed (D082).
func TestBackupThroughTheProgram(t *testing.T) {
	bin, dir, c := buildEngine(t), t.TempDir(), newClient(t, true)
	symbols := []string{"-symbols", "ACME,ZETA"}
	p := startProcess(t, bin, dir, symbols...)
	for i := range 30 {
		place(t, c, p.base, fmt.Sprintf(`{"symbol":%q,"side":"buy","type":"limit","price":%d,"qty":2}`, []string{"ACME", "ZETA"}[i%2], 100+i))
	}
	want := listOrders(t, c, p.base)
	to := filepath.Join(t.TempDir(), "copy")
	out, err := exec.Command(bin, "backup", "-data", dir, to).CombinedOutput()
	if err != nil || string(out) != "backup in "+to+": symbol_count 2, open_orders 30, commands_replayed 30\n" {
		t.Fatalf("engine backup: %v, printed %q", err, out)
	}
	place(t, c, p.base, `{"symbol":"ACME","side":"buy","type":"limit","price":1,"qty":1}`) // not in the copy

	restored := startProcess(t, bin, to, symbols...)
	if got := listOrders(t, c, restored.base); !slices.Equal(got, want) {
		t.Errorf("the start from the backup lists\n%+v\nwant\n%+v", got, want)
	}
	restored.kill(t)
	if log := restored.stderr.String(); !strings.Contains(log, `"msg":"recovered","symbol_count":2,"open_orders":30,"commands_replayed":30,`) {
		t.Errorf("the start from the backup logged %s", log)
	}

	if out, err := exec.Command(bin, "backup", "-data", dir, to).CombinedOutput(); err == nil || !strings.Contains(string(out), "exists; a backup makes a new directory") {
		t.Errorf("a second backup to the same directory: %v, printed %q", err, out)
	}
}
