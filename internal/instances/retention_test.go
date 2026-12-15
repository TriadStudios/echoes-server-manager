package instances

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/builds"
	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

const day = 24 * time.Hour

// retentionRoot is a fresh ESM root for log retention tests.
func retentionRoot(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "root"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// sweeper is a manager of the root that is never resumed, so no sweep runs
// behind the test's back. It loads the instance folders that hold an
// instance.json.
func sweeper(t *testing.T, st *store.Store, tune func(*config.Config)) (*Manager, *syncBuffer) {
	t.Helper()
	cfg := config.Defaults(st.Path())
	if tune != nil {
		tune(cfg)
	}
	logs := &syncBuffer{}
	m, err := New(Options{Store: st, Config: cfg, Supervisor: &recordSup{},
		Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m, logs
}

// aged writes size bytes to rel and sets its last change to age before
// now.
func aged(t *testing.T, st *store.Store, rel string, size int, now time.Time, age time.Duration) {
	t.Helper()
	if err := st.WriteFile(rel, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
	setAge(t, st, rel, now, age)
}

func setAge(t *testing.T, st *store.Store, rel string, now time.Time, age time.Duration) {
	t.Helper()
	abs, err := st.Abs(rel)
	if err != nil {
		t.Fatal(err)
	}
	at := now.Add(-age)
	if err := os.Chtimes(abs, at, at); err != nil {
		t.Fatal(err)
	}
}

// loaded writes an instance.json, so that New loads the instance.
func loaded(t *testing.T, st *store.Store, name string) {
	t.Helper()
	if err := st.WriteJSON(instFile(name), map[string]any{"name": name}, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sweepOf(t *testing.T, res []LogSweep, name string) LogSweep {
	t.Helper()
	for _, r := range res {
		if r.Instance == name {
			return r
		}
	}
	t.Fatalf("no sweep of %s in %+v", name, res)
	return LogSweep{}
}

// A sweep deletes the files of an instance's log locations whose last
// change is older than the retention, at any depth (the chat log's own
// folder), and nothing else: not a newer log, not a file one minute short
// of the retention, not a file of the instance that is not a log, not the
// saves, backups, builds or the audit log, however old, and no folder.
// Folders ESM did not load are swept the same way.
func TestLogRetentionDeletesOnlyOldLogs(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	keep := 90 * day
	old, young := 91*day, keep-time.Minute
	loaded(t, st, "alpha")
	gone := map[string]int{
		"instances/alpha/logs/server.previous.log":                           100,
		"instances/alpha/logs/server-backup-2026.01.01-00.00.00.log":         110,
		"instances/alpha/logs/server.log.unsafe":                             120,
		"instances/alpha/logs/server.previous.log.unsafe":                    130,
		"instances/alpha/data/Saved/Logs/Chat/chat-2026-01-01.log":           140,
		"instances/alpha/data/Saved/Logs/Chat/chat-2026-01-02.log":           150,
		"instances/alpha/data/Saved/Logs/Echoes_Of_Durinn_v2.log":            160,
		"instances/alpha/data/Saved/Logs/a/b/c/deep.log":                     170,
		"instances/alpha/data/Saved/Crashes/crashinfo-x-pid-1-ab/server.log": 180,
		"instances/alpha/data/Saved/Reports/20260101-000000/report.json":     185,
		"instances/alpha/data/Saved/Reports/20260101-000000/log_tail.txt":    186,
		"instances/alpha/console.log":                                        190,
		"instances/alpha/console.previous.log":                               200,
		"instances/alpha/console.log.unsafe":                                 210,
		"instances/alpha/console.previous.log.unsafe":                        220,
		// An instance folder ESM did not load (no instance.json).
		"instances/orphan/logs/server.log":                   10,
		"instances/orphan/data/Saved/Logs/Chat/chat-old.log": 20,
		"instances/orphan/console.log":                       30,
	}
	kept := []string{
		"instances/alpha/logs/server.log",
		"instances/alpha/data/Saved/Logs/Chat/chat-2026-12-14.log",
		"instances/alpha/console.log.1",
	}
	keptOld := []string{
		"instances/alpha/instance.json",
		"instances/alpha/revision",
		"instances/alpha/secrets.json",
		"instances/alpha/steam-account.json",
		"instances/alpha/other.log",
		"instances/alpha/run/state.json",
		"instances/alpha/run/server-secrets.json",
		"instances/alpha/data/esm-status.json",
		"instances/alpha/data/Saved/SaveGames/Durinn/world.json",
		"instances/alpha/data/Saved/Config/LinuxServer/Game.ini",
		"instances/alpha/data/Saved/Database/durinn.db",
		"instances/alpha/data/Logs/not-saved.log",
		"instances/alpha/logs.log",
		"instances/orphan/instance.json.bad",
		"backups/alpha/20260101T000000Z-manual/meta.json",
		"backups/alpha/20260101T000000Z-manual/Saved/SaveGames/Durinn/world.json",
		"builds/1.0/manifest.json",
		"audit.log",
		"esm.json.old",
		"steam-cache/main.log",
		"secrets/users.json",
	}
	want := 0
	var wantBytes int64
	for rel, size := range gone {
		aged(t, st, rel, size, now, old)
		if strings.HasPrefix(rel, "instances/alpha/") {
			want++
			wantBytes += int64(size)
		}
	}
	for _, rel := range kept {
		aged(t, st, rel, 5, now, young)
	}
	for _, rel := range keptOld {
		if rel == "instances/alpha/instance.json" {
			setAge(t, st, rel, now, 400*day)
			continue
		}
		aged(t, st, rel, 5, now, 400*day)
	}
	m, _ := sweeper(t, st, nil)
	if m.lookup("alpha") == nil || m.lookup("orphan") != nil {
		t.Fatal("alpha should be loaded and orphan not")
	}
	res := m.sweepLogs(now, keep)
	alpha := sweepOf(t, res, "alpha")
	if alpha.Files != want || alpha.Bytes != wantBytes || alpha.Failed != 0 || alpha.Busy || len(alpha.Skipped) != 0 {
		t.Errorf("alpha: %+v, want %d files, %d bytes", alpha, want, wantBytes)
	}
	if orphan := sweepOf(t, res, "orphan"); orphan.Files != 3 || orphan.Bytes != 60 || orphan.Failed != 0 {
		t.Errorf("orphan: %+v", orphan)
	}
	for rel := range gone {
		if st.Exists(rel) {
			t.Errorf("%s is still there", rel)
		}
	}
	for _, rel := range append(slices.Clone(kept), keptOld...) {
		if !st.Exists(rel) {
			t.Errorf("%s was deleted", rel)
		}
	}
	for _, dir := range []string{"instances/alpha/logs", "instances/alpha/data/Saved/Logs/Chat", "instances/alpha/data/Saved/Logs/a/b/c",
		"instances/alpha/data/Saved/Crashes/crashinfo-x-pid-1-ab", "instances/alpha/data/Saved/Reports/20260101-000000",
		"instances/orphan/logs"} {
		if fi, err := st.Lstat(dir); err != nil || !fi.IsDir() {
			t.Errorf("the folder %s is gone: %v", dir, err)
		}
	}
	// Nothing is old any more: the next sweep deletes nothing.
	for _, r := range m.sweepLogs(now, keep) {
		if r.Files != 0 || r.Failed != 0 {
			t.Errorf("a second sweep: %+v", r)
		}
	}
	// A shorter retention reaches the younger logs (console.log.1 is no log
	// ESM knows).
	if r := sweepOf(t, m.sweepLogs(now, time.Hour), "alpha"); r.Files != 2 || !st.Exists("instances/alpha/console.log.1") {
		t.Errorf("one hour: %+v", r)
	}
}

// Retention 0 (log_retention_days 0) keeps every log: no sweep deletes
// anything, and the start says that retention is off.
func TestLogRetentionOff(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	aged(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2020-01-01.log", 5, now, 2000*day)
	aged(t, st, "instances/alpha/console.log", 5, now, 2000*day)
	m, logs := sweeper(t, st, func(c *config.Config) { zero := 0; c.LogRetentionDays = &zero })
	if m.cfg.LogRetention() != 0 {
		t.Fatalf("retention %s", m.cfg.LogRetention())
	}
	if res := m.retainLogs(true); res != nil {
		t.Errorf("a sweep ran: %+v", res)
	}
	for _, keep := range []time.Duration{0, -time.Hour} {
		if res := m.sweepLogs(now, keep); res != nil {
			t.Errorf("keep %s swept: %+v", keep, res)
		}
	}
	for _, rel := range []string{"instances/alpha/data/Saved/Logs/Chat/chat-2020-01-01.log", "instances/alpha/console.log"} {
		if !st.Exists(rel) {
			t.Errorf("%s was deleted with retention off", rel)
		}
	}
	if !strings.Contains(logs.String(), "log retention is off") {
		t.Errorf("the start does not say that retention is off:\n%s", logs.String())
	}
}

// An instance that a life-cycle operation holds is left for the next
// sweep (a start renames its logs); the other instances are swept.
func TestLogRetentionSkipsBusyInstance(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	loaded(t, st, "alpha")
	loaded(t, st, "beta")
	aged(t, st, "instances/alpha/logs/server.previous.log", 5, now, 100*day)
	aged(t, st, "instances/beta/logs/server.previous.log", 5, now, 100*day)
	m, _ := sweeper(t, st, nil)
	in := m.lookup("alpha")
	in.op.Lock()
	res := m.sweepLogs(now, 90*day)
	if a := sweepOf(t, res, "alpha"); !a.Busy || a.Files != 0 || !st.Exists("instances/alpha/logs/server.previous.log") {
		t.Errorf("a busy instance was swept: %+v", a)
	}
	if b := sweepOf(t, res, "beta"); b.Busy || b.Files != 1 {
		t.Errorf("beta: %+v", b)
	}
	in.op.Unlock()
	if a := sweepOf(t, m.sweepLogs(now, 90*day), "alpha"); a.Busy || a.Files != 1 || st.Exists("instances/alpha/logs/server.previous.log") {
		t.Errorf("alpha once free: %+v", a)
	}
}

// link makes a symbolic link at at to target (relative to the link's
// folder, or absolute), or on Windows without the right to make one, a
// junction for a folder. It skips the test when it can make neither.
func link(t *testing.T, target, at string, dir bool) {
	t.Helper()
	err := os.Symlink(target, at)
	if err == nil {
		return
	}
	if runtime.GOOS == "windows" && dir {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(at), target)
		}
		if out, jerr := exec.Command("cmd", "/c", "mklink", "/J", at, target).CombinedOutput(); jerr == nil {
			return
		} else {
			t.Logf("mklink /J: %v %s", jerr, out)
		}
	}
	t.Skipf("cannot make a link here: %v", err)
}

// Links are never followed and never deleted: a link to a file or a folder
// inside a log folder (pointing out of the root or at the saves), a log
// location that is a link, a link on the way to a log location, and an
// instance folder that is a link. What they point at stays, however old.
// The links into the root are relative, as os.Root itself follows those
// (an absolute link it refuses as leaving the root).
func TestLogRetentionNeverFollowsLinks(t *testing.T) {
	now := time.Now()
	keep := 90 * day
	old := 400 * day
	type setup struct {
		name string
		dir  bool
		make func(t *testing.T, st *store.Store, outside string) (kept []string)
		// skipped are the log locations the sweep of instance is to report
		// as skipped.
		instance string
		skipped  []string
	}
	abs := func(t *testing.T, st *store.Store, rel string) string {
		t.Helper()
		p, err := st.Abs(rel)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	mkdir := func(t *testing.T, st *store.Store, rel string) {
		t.Helper()
		if err := st.MkdirAll(rel, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []setup{
		{name: "file link out of the root", instance: "alpha", make: func(t *testing.T, st *store.Store, outside string) []string {
			target := filepath.Join(outside, "elsewhere.log")
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := now.Add(-old)
			os.Chtimes(target, at, at)
			mkdir(t, st, "instances/alpha/logs")
			link(t, target, abs(t, st, "instances/alpha/logs/server.previous.log"), false)
			return []string{target, abs(t, st, "instances/alpha/logs/server.previous.log")}
		}},
		{name: "file link to the saves", instance: "alpha", make: func(t *testing.T, st *store.Store, _ string) []string {
			aged(t, st, "instances/alpha/data/Saved/SaveGames/Durinn/world.json", 5, now, old)
			mkdir(t, st, "instances/alpha/data/Saved/Logs/Chat")
			link(t, filepath.FromSlash("../../SaveGames/Durinn/world.json"),
				abs(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2020-01-01.log"), false)
			return []string{abs(t, st, "instances/alpha/data/Saved/SaveGames/Durinn/world.json"),
				abs(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2020-01-01.log")}
		}},
		{name: "folder link inside a log folder", dir: true, instance: "alpha", make: func(t *testing.T, st *store.Store, _ string) []string {
			aged(t, st, "instances/alpha/data/Saved/SaveGames/Durinn/world.json", 5, now, old)
			aged(t, st, "backups/alpha/1/meta.json", 5, now, old)
			mkdir(t, st, "instances/alpha/data/Saved/Logs")
			link(t, filepath.FromSlash("../SaveGames"), abs(t, st, "instances/alpha/data/Saved/Logs/Chat"), true)
			link(t, filepath.FromSlash("../../../../../backups"), abs(t, st, "instances/alpha/data/Saved/Logs/backups"), true)
			return []string{abs(t, st, "instances/alpha/data/Saved/SaveGames/Durinn/world.json"), abs(t, st, "backups/alpha/1/meta.json")}
		}},
		{name: "log folder is a link", dir: true, instance: "beta", skipped: []string{"instances/beta/data/Saved/Logs"},
			make: func(t *testing.T, st *store.Store, _ string) []string {
				aged(t, st, "instances/beta/data/Saved/SaveGames/Durinn/world.json", 5, now, old)
				link(t, "SaveGames", abs(t, st, "instances/beta/data/Saved/Logs"), true)
				return []string{abs(t, st, "instances/beta/data/Saved/SaveGames/Durinn/world.json")}
			}},
		{name: "link on the way to a log folder", dir: true, instance: "gamma",
			skipped: []string{"instances/gamma/data/Saved/Logs", "instances/gamma/data/Saved/Crashes", "instances/gamma/data/Saved/Reports"},
			make: func(t *testing.T, st *store.Store, outside string) []string {
				target := filepath.Join(outside, "Saved", "Logs", "Chat", "chat-2020-01-01.log")
				if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
				at := now.Add(-old)
				os.Chtimes(target, at, at)
				mkdir(t, st, "instances/gamma")
				link(t, outside, abs(t, st, "instances/gamma/data"), true)
				return []string{target}
			}},
		{name: "instance folder is a link", dir: true, instance: "delta", skipped: []string{"instances/delta"}, make: func(t *testing.T, st *store.Store, outside string) []string {
			target := filepath.Join(outside, "logs", "server.previous.log")
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			at := now.Add(-old)
			os.Chtimes(target, at, at)
			mkdir(t, st, "instances")
			link(t, outside, abs(t, st, "instances/delta"), true)
			return []string{target}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := retentionRoot(t)
			outside := t.TempDir()
			kept := c.make(t, st, outside)
			m, _ := sweeper(t, st, nil)
			res := m.sweepLogs(now, keep)
			for _, p := range kept {
				if _, err := os.Lstat(p); err != nil {
					t.Errorf("%s: %v", p, err)
				}
			}
			for _, r := range res {
				if r.Files != 0 || r.Failed != 0 {
					t.Errorf("%s: %+v", r.Instance, r)
				}
			}
			if r := sweepOf(t, res, c.instance); !slices.Equal(r.Skipped, c.skipped) {
				t.Errorf("skipped %q, want %q", r.Skipped, c.skipped)
			}
		})
	}
}

// An instances folder that is itself a link (here to a folder inside the
// root, which os.Root would follow) is not listed through: no instance is
// swept and the service log says why.
func TestLogRetentionInstancesFolderIsALink(t *testing.T) {
	now := time.Now()
	st := retentionRoot(t)
	aged(t, st, "elsewhere/alpha/logs/server.previous.log", 3, now, 400*day)
	// The manager starts on a plain instances folder (it lists it through
	// the root, which refuses a junction), which is then made a link.
	m, logs := sweeper(t, st, nil)
	if err := st.Remove("instances"); err != nil {
		t.Fatal(err)
	}
	abs, err := st.Abs("instances")
	if err != nil {
		t.Fatal(err)
	}
	link(t, "elsewhere", abs, true)
	if res := m.sweepLogs(now, 90*day); len(res) != 0 {
		t.Errorf("swept through a link: %+v", res)
	}
	if !st.Exists("elsewhere/alpha/logs/server.previous.log") {
		t.Error("an old log behind the link was deleted")
	}
	if !strings.Contains(logs.String(), "cannot list the instances folder") {
		t.Errorf("no warning in the service log:\n%s", logs.String())
	}
}

// The service sweeps once when it starts and then every LogSweepInterval.
// A sweep that deleted something says so in the service log and writes an
// audit entry by the system; one that deleted nothing writes none.
func TestLogRetentionSweepsAtStartAndOnTicks(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	loaded(t, st, "alpha")
	aged(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2026-01-01.log", 40, now, 120*day)
	aged(t, st, "instances/alpha/logs/server.previous.log", 60, now, 95*day)
	aged(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2026-12-14.log", 7, now, day)
	a, err := audit.Open(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	logs := &syncBuffer{}
	m, err := New(Options{Store: st, Config: config.Defaults(st.Path()), Supervisor: &recordSup{}, Audit: a,
		Logger:           slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		LogSweepInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.Resume(); err != nil {
		t.Fatal(err)
	}
	testkit.Eventually(t, 10*time.Second, func() bool {
		return !st.Exists("instances/alpha/logs/server.previous.log") && !st.Exists("instances/alpha/data/Saved/Logs/Chat/chat-2026-01-01.log")
	}, "the sweep at the start did not delete the old logs")
	if !st.Exists("instances/alpha/data/Saved/Logs/Chat/chat-2026-12-14.log") {
		t.Fatal("a young chat log was deleted")
	}
	prunes := func() []audit.Entry {
		entries, err := a.Recent(100)
		if err != nil {
			t.Fatal(err)
		}
		var out []audit.Entry
		for _, e := range entries {
			if e.Action == "instance.logs.prune" {
				out = append(out, e)
			}
		}
		return out
	}
	var got []audit.Entry
	testkit.Eventually(t, 5*time.Second, func() bool { got = prunes(); return len(got) == 1 }, "no audit entry for the sweep")
	e := got[0]
	if e.Actor.Kind != audit.ActorSystem || e.Actor.ID != "log-retention" || !e.OK || e.Error != "" ||
		e.Target != "alpha: 2 files, 100 bytes, older than 90 days" {
		t.Errorf("audit entry %+v", e)
	}
	// A file that turns old is deleted by a later sweep.
	setAge(t, st, "instances/alpha/data/Saved/Logs/Chat/chat-2026-12-14.log", now, 91*day)
	testkit.Eventually(t, 10*time.Second, func() bool {
		return !st.Exists("instances/alpha/data/Saved/Logs/Chat/chat-2026-12-14.log")
	}, "a later sweep did not delete a log that turned old")
	testkit.Eventually(t, 5*time.Second, func() bool { got = prunes(); return len(got) == 2 }, "no audit entry for the later sweep")
	// Sweeps that delete nothing write nothing to the audit log.
	time.Sleep(300 * time.Millisecond)
	if got = prunes(); len(got) != 2 {
		t.Errorf("%d audit entries after sweeps that deleted nothing: %+v", len(got), got)
	}
	for _, want := range []string{`"msg":"log retention sweep"`, `"retention_days":90`, `"files_deleted":2`, `"bytes_deleted":100`,
		`"msg":"old logs deleted"`, `"instance":"alpha"`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the service log does not have %s:\n%s", want, logs.String())
		}
	}
}

// A file that cannot be deleted is counted and tried again by every
// sweep. The failure is warned about and written to the audit log once,
// not at every sweep while it stays the same; the deletion, once it works,
// is written as usual.
func TestLogRetentionReportsAFailureOnce(t *testing.T) {
	st := retentionRoot(t)
	now := time.Now()
	rel := "instances/alpha/logs/server.previous.log"
	aged(t, st, rel, 5, now, 100*day)
	unblock := blockDelete(t, st, rel)
	a, err := audit.Open(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	logs := &syncBuffer{}
	m, err := New(Options{Store: st, Config: config.Defaults(st.Path()), Supervisor: &recordSup{}, Audit: a,
		Logger: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for i := range 3 {
		if r := sweepOf(t, m.retainLogs(i == 0), "alpha"); r.Failed != 1 || r.Err == nil || r.Files != 0 {
			t.Fatalf("sweep %d of a file that cannot be deleted: %+v", i, r)
		}
	}
	if !st.Exists(rel) {
		t.Fatal("the file is gone")
	}
	prunes := func() []audit.Entry {
		entries, err := a.Recent(100)
		if err != nil {
			t.Fatal(err)
		}
		var out []audit.Entry
		for _, e := range entries {
			if e.Action == "instance.logs.prune" {
				out = append(out, e)
			}
		}
		return out
	}
	got := prunes()
	if len(got) != 1 || got[0].OK || !strings.HasPrefix(got[0].Error, "1 could not be deleted or read: ") ||
		got[0].Target != "alpha: 0 files, 0 bytes, older than 90 days" {
		t.Fatalf("audit entries of the failure: %+v", got)
	}
	if n := strings.Count(logs.String(), "old logs could not all be deleted"); n != 1 {
		t.Fatalf("the failure was warned about %d times:\n%s", n, logs.String())
	}
	unblock()
	if r := sweepOf(t, m.retainLogs(false), "alpha"); r.Failed != 0 || r.Files != 1 || st.Exists(rel) {
		t.Fatalf("once it can be deleted: %+v", r)
	}
	if got = prunes(); len(got) != 2 || !got[1].OK || got[1].Target != "alpha: 1 files, 5 bytes, older than 90 days" {
		t.Fatalf("audit entries after the deletion: %+v", got)
	}
}

// Every start begins a new console output and keeps the one before beside
// it, like the server log, so each file holds one run and ages out with
// the retention.
func TestConsoleOutputNewAtEveryStart(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	r.create("alpha", nil)
	ctx := context.Background()
	if _, err := r.m.Start(ctx, "alpha", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Stop(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if r.st.Exists(previousConsoleFile("alpha")) {
		t.Fatal("a first start left a previous console output")
	}
	f, err := r.st.OpenAppend(consoleFile("alpha"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("end of the first run\n")
	f.Close()
	if _, err := r.m.Start(ctx, "alpha", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Stop(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	prev, err := r.st.ReadFile(previousConsoleFile("alpha"))
	if err != nil || !bytes.Contains(prev, []byte("end of the first run")) {
		t.Fatalf("the previous console output: %v %q", err, prev)
	}
	cur, err := r.st.ReadFile(consoleFile("alpha"))
	if err != nil || len(cur) == 0 || bytes.Contains(cur, []byte("end of the first run")) {
		t.Fatalf("the console output of the second run: %v %q", err, cur)
	}
	if lines, err := r.m.Logs("alpha", SourceConsole, 1000, true); err != nil || slices.Contains(lines, "end of the first run") {
		t.Fatalf("the console tail shows the run before: %v %q", err, lines)
	}
	// Set aside with the rest when an instance stops passing passwords on
	// the command line.
	if err := r.m.setAsideOutput("alpha"); err != nil {
		t.Fatal(err)
	}
	if r.st.Exists(previousConsoleFile("alpha")) || !r.st.Exists(previousConsoleFile("alpha")+unsafeSuffix) {
		t.Fatal("the previous console output was not set aside")
	}
	if _, err := os.Stat(filepath.Join(r.st.Path(), "instances", "alpha", "console.previous.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("console.previous.log: %v", err)
	}
}

// brokenBuild installs a build whose server cannot be run: its executable
// is not a program, so every start of it fails after the supervisor made
// the console output file.
func (r *rig) brokenBuild(version string) {
	r.t.Helper()
	dir := filepath.Join(r.src, version)
	exes := map[string]string{"linux": "bin/server", "windows": "bin/server.exe"}
	files := map[string]string{}
	for _, rel := range exes {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("not a program\n"), 0o755); err != nil {
			r.t.Fatal(err)
		}
		sum, err := testkit.FileSHA256(p)
		if err != nil {
			r.t.Fatal(err)
		}
		files[rel] = sum
	}
	b, _ := json.Marshal(builds.Manifest{Version: version, Commit: "broken", Channel: "live", DefaultMap: testkit.DefaultMap,
		Executables: exes, Files: files})
	if err := os.WriteFile(filepath.Join(dir, builds.ManifestName), b, 0o644); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.b.Install(context.Background(), dir, ""); err != nil {
		r.t.Fatal(err)
	}
}

// Starts that fail before the server wrote anything leave the console
// output of the last run that wrote any where it was: the supervisor makes
// an empty console.log before it starts the server, and an empty one is
// not kept as the previous output. The next server appends to it. Here the
// failed starts are those of two updates to a build that cannot run (an
// update of a stopped instance starts it once to see it ready, and rolls
// back when it does not start).
func TestFailedStartsKeepTheLastConsoleOutput(t *testing.T) {
	r := newRig(t, nil)
	r.install(testkit.BuildOptions{Version: "1.0"})
	r.create("alpha", nil)
	r.brokenBuild("2.0-broken")
	ctx := context.Background()
	if _, err := r.m.Start(ctx, "alpha", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Stop(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	f, err := r.st.OpenAppend(consoleFile("alpha"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("end of the good run\n")
	f.Close()
	for i := range 2 {
		if _, err := r.m.Update(ctx, "alpha", "2.0-broken"); err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("update %d to a build that cannot run: %v", i+1, err)
		}
		if fi, err := r.st.Stat(consoleFile("alpha")); err != nil || fi.Size() != 0 {
			t.Fatalf("after failed start %d the console output is %v (%v), want there and empty", i+1, fi, err)
		}
		prev, err := r.st.ReadFile(previousConsoleFile("alpha"))
		if err != nil || !bytes.Contains(prev, []byte("end of the good run")) || !bytes.Contains(prev, []byte("Command line: ")) {
			t.Fatalf("after failed start %d the previous console output is %q (%v), want the good run's", i+1, prev, err)
		}
	}
	// The next good start writes into the empty file and keeps the good
	// run's output as the previous one.
	if _, err := r.m.Start(ctx, "alpha", true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Stop(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	if prev, err := r.st.ReadFile(previousConsoleFile("alpha")); err != nil || !bytes.Contains(prev, []byte("end of the good run")) {
		t.Fatalf("after a good start the previous console output is %q (%v)", prev, err)
	}
	if cur, err := r.st.ReadFile(consoleFile("alpha")); err != nil || !bytes.Contains(cur, []byte("Command line: ")) ||
		bytes.Contains(cur, []byte("end of the good run")) {
		t.Fatalf("the console output of the good start: %q (%v)", cur, err)
	}
}
