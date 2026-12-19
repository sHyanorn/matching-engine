package engine

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// startupLogs starts an engine on cfg, closes it and returns the records
// its logger got at the given level.
func startupLogs(t *testing.T, cfg Config, level slog.Level) []map[string]any {
	t.Helper()
	var logs lockedBuffer
	cfg.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	return logRecords(t, logs.String(), level)
}

// logRecords returns the records at the given level of a JSON log.
func logRecords(t *testing.T, logs string, level slog.Level) []map[string]any {
	t.Helper()
	var recs []map[string]any
	for line := range strings.Lines(logs) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["level"] == level.String() {
			recs = append(recs, rec)
		}
	}
	return recs
}

// TestFreshStartLogsEmptyBook checks that a first start on an empty data
// directory says, at info level, that the symbol's log was not found.
func TestFreshStartLogsEmptyBook(t *testing.T) {
	cfg := Config{Symbols: []string{"A"}, DataDir: t.TempDir()}
	infos := startupLogs(t, cfg, slog.LevelInfo)
	if len(infos) != 1 || infos[0]["symbol"] != "A" || !strings.Contains(infos[0]["msg"].(string), "empty book") {
		t.Fatalf("info logs = %v, want one naming symbol A and the empty book", infos)
	}
	if warns := startupLogs(t, cfg, slog.LevelWarn); len(warns) != 0 {
		t.Fatalf("restart with the log in place warned: %v", warns)
	}
}

// TestMissingLogWithEarlierStateWarned deletes a symbol's log and segment
// and keeps the ids file, as a wrong volume or a deleted log would. The engine still
// starts, and warns that the directory holds earlier state.
func TestMissingLogWithEarlierStateWarned(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Symbols: []string{"A"}, DataDir: dir}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustClose(t, e)
	if err := errors.Join(os.Remove(logPath(dir, "A")), os.Remove(segPath(dir, "A", 1))); err != nil {
		t.Fatal(err)
	}
	warns := startupLogs(t, cfg, slog.LevelWarn)
	if len(warns) != 1 || warns[0]["symbol"] != "A" || !strings.Contains(warns[0]["msg"].(string), "earlier state") {
		t.Fatalf("warnings = %v, want one naming symbol A and the earlier state", warns)
	}
}
