package instances

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A process of the ESM account that keeps swapping an instance folder for a
// link to ../backups while the sweeps run, uninstrumented: no sweep ever
// deletes a backup, however old. The backup is of an instance named "logs",
// so backups/logs/... is what instances/alpha/logs reaches through the link.
// (OpenDir that Lstatted the joined path at every level from the root and
// then opened the whole path deleted it within two seconds.) The race is
// bounded in time, so a pass is evidence, not proof; the walk tests in the
// store package are the deterministic check.
func TestLogRetentionSweepRaceNeverReachesBackups(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	loaded(t, st, "alpha")
	aged(t, st, "instances/alpha/logs/server.log", 3, now, time.Hour)
	m, _ := sweeper(t, st, nil)
	backup := "backups/logs/20260901-000000/Saved/SaveGames/world.sav"
	meta := "backups/logs/20260901-000000/meta.json"
	aged(t, st, backup, 10, now, 100*day)
	aged(t, st, meta, 10, now, 100*day)
	root := st.Path()
	if err := os.Symlink(filepath.Join("..", "backups"), filepath.Join(root, "instances", "probe")); err != nil {
		t.Skipf("cannot create symlink here: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "instances", "probe")); err != nil {
		t.Fatal(err)
	}

	var stop atomic.Bool
	var flips atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		a, real := filepath.Join(root, "instances", "alpha"), filepath.Join(root, "instances", "alpha.real")
		for !stop.Load() {
			os.Rename(a, real)
			os.Symlink(filepath.Join("..", "backups"), a)
			os.Remove(a)
			os.Rename(real, a)
			flips.Add(1)
		}
	}()
	var sweeps, skipped int
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && st.Exists(backup) && st.Exists(meta) {
		for _, r := range m.sweepLogs(now, 90*day) {
			if r.Instance == "alpha" && len(r.Skipped) > 0 {
				skipped++
			}
		}
		sweeps++
	}
	stop.Store(true)
	<-done
	t.Logf("sweeps %d (alpha skipped in %d), swaps %d", sweeps, skipped, flips.Load())
	for _, rel := range []string{backup, meta} {
		if !st.Exists(rel) {
			t.Errorf("a log retention sweep deleted %s (a backup of instance \"logs\") through instances/alpha swapped for a link to ../backups", rel)
		}
	}
	if sweeps == 0 || flips.Load() == 0 {
		t.Errorf("the race did not run: %d sweeps, %d swaps", sweeps, flips.Load())
	}
}
