package instances

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// On Linux a backslash is an ordinary character of a name, not a path
// separator: a folder and a file so named in a log location are swept like
// any other, not reported as a failure.
func TestLogRetentionSweepsBackslashNames(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	loaded(t, st, "alpha")
	dir := filepath.Join(st.Path(), "instances", "alpha", "data", "Saved", "Logs", `Chat\old`)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, `chat\2020-01-01.log`)
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := now.Add(-400 * day)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	m, _ := sweeper(t, st, nil)
	r := sweepOf(t, m.sweepLogs(now, 90*day), "alpha")
	if r.Files != 1 || r.Failed != 0 || len(r.Skipped) != 0 {
		t.Errorf("sweep: %+v", r)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Errorf("the old file is still there: %v", err)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Errorf("the folder was removed: %v", err)
	}
}
