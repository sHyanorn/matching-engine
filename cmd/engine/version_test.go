package main

import (
	"os/exec"
	"strings"
	"testing"
)

// TestVersion: engine -version prints the version the image's build gives
// it and needs no keys, and the start log and /metrics carry the same.
// Without one it prints what the go command recorded.
func TestVersion(t *testing.T) {
	print := func(bin string) string {
		t.Helper()
		out, err := exec.Command(bin, "-data=/data", "-version").CombinedOutput()
		if err != nil {
			t.Fatalf("engine -version: %v\n%s", err, out)
		}
		return string(out)
	}
	bin := buildEngine(t, "-ldflags=-X main.version=v9.8.7")
	if got := print(bin); got != "v9.8.7\n" {
		t.Errorf("engine -version printed %q, want v9.8.7", got)
	}
	p := startProcess(t, bin, t.TempDir())
	metrics := get(t, newClient(t, true), p.base+"/metrics")
	if want := `matching_engine_build_info{version="v9.8.7"} 1`; !strings.Contains(string(metrics.body), want+"\n") {
		t.Errorf("/metrics lacks %s", want)
	}
	p.kill(t)
	if log := p.stderr.String(); !strings.Contains(log, `"msg":"listening","version":"v9.8.7",`) {
		t.Errorf("the listening line lacks the version:\n%s", log)
	}

	if got := print(buildEngine(t)); !strings.HasPrefix(got, "v") && got != "(devel)\n" {
		t.Errorf("engine -version of a plain build printed %q, want a version", got)
	}
}
