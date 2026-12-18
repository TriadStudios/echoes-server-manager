package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "root"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestLoadWritesDefaultsOnFirstRun(t *testing.T) {
	st := openStore(t)
	cfg, created, err := Load(st)
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("first load should report created")
	}
	if cfg.Listen != "127.0.0.1:8740" || cfg.GamePorts != "7777-7786" || cfg.QueryPorts != "27015-27024" ||
		cfg.Supervisor != "auto" || cfg.StopTimeout.D() != 120*time.Second || cfg.ReadyTimeout.D() != 120*time.Second ||
		cfg.KeepPreviousBuilds != 2 || cfg.Backoff.Window.D() != 10*time.Minute || cfg.Backoff.MaxCrashes != 5 ||
		cfg.LogLevel != "info" || cfg.BackupSaveWait.D() != 2*time.Minute || cfg.BehindTLSProxy || cfg.KeepSteamBuilds != 3 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.SocketPath() != filepath.Join(st.Path(), "esm.sock") {
		t.Fatalf("socket %q", cfg.SocketPath())
	}
	b, err := st.ReadFile(FileName)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"behind_tls_proxy": false`) {
		t.Fatalf("behind_tls_proxy should be written, off:\n%s", b)
	}
	if !strings.Contains(string(b), `"stop_timeout": "2m0s"`) {
		t.Fatalf("durations should be written as strings:\n%s", b)
	}
	_, created, err = Load(st)
	if err != nil || created {
		t.Fatalf("second load: created=%v err=%v", created, err)
	}
}

func TestLoadKeepsDefaultsForMissingFields(t *testing.T) {
	st := openStore(t)
	if err := st.WriteFile(FileName, []byte(`{"listen":"127.0.0.1:9000","backoff":{"base":"1s"},"stop_timeout":5,"behind_tls_proxy":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(st)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:9000" || cfg.Backoff.Base.D() != time.Second || cfg.Backoff.Max.D() != 5*time.Minute ||
		cfg.StopTimeout.D() != 5*time.Second || cfg.GamePorts != DefaultGamePorts || !cfg.BehindTLSProxy {
		t.Fatalf("merge wrong: %+v", cfg)
	}
}

func TestLoadRefusesBadFiles(t *testing.T) {
	cases := map[string]string{
		"unknown field":    `{"lisen":"127.0.0.1:1"}`,
		"bad listen":       `{"listen":"nonsense"}`,
		"half tls":         `{"tls_cert":"/x.pem"}`,
		"bad range":        `{"game_ports":"10-5"}`,
		"overlap":          `{"game_ports":"7000-7010","query_ports":"7005-7020"}`,
		"bad supervisor":   `{"supervisor":"docker"}`,
		"bad backoff":      `{"backoff":{"base":"10m","max":"1m"}}`,
		"zero crashes":     `{"backoff":{"max_crashes":0}}`,
		"bad duration":     `{"stop_timeout":"soon"}`,
		"zero ready":       `{"ready_timeout":"0s"}`,
		"negative builds":  `{"keep_previous_builds":-1}`,
		"no steam builds":  `{"keep_steam_builds":0}`,
		"bad level":        `{"log_level":"loud"}`,
		"host with path":   `{"public_hosts":["esm.example.com/x"]}`,
		"host with scheme": `{"public_hosts":["https://esm.example.com"]}`,
		"empty host":       `{"public_hosts":[""]}`,
		"bad host port":    `{"public_hosts":["esm.example.com:99999"]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			st := openStore(t)
			if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(st); err == nil {
				t.Fatalf("accepted %s", body)
			}
		})
	}
}

func TestSystemdSupervisorOnlyOnLinux(t *testing.T) {
	cfg := Defaults(t.TempDir())
	cfg.Supervisor = "systemd"
	err := cfg.Validate()
	if runtime.GOOS == "linux" && err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "linux" && err == nil {
		t.Fatal("systemd accepted off Linux")
	}
}

func TestListenRule(t *testing.T) {
	cases := []struct {
		listen, cert, key string
		ok                bool
	}{
		{"127.0.0.1:8740", "", "", true},
		{"127.10.0.5:8740", "", "", true},
		{"[::1]:8740", "", "", true},
		{"localhost:8740", "", "", true},
		{"LOCALHOST:8740", "", "", true},
		{"0.0.0.0:8740", "", "", false},
		{":8740", "", "", false},
		{"[::]:8740", "", "", false},
		{"192.0.2.10:8740", "", "", false},
		{"192.0.2.10:8740", "/c.pem", "", false},
		{"192.0.2.10:8740", "/c.pem", "/k.pem", true},
		{"0.0.0.0:8740", "/c.pem", "/k.pem", true},
		{"example.test:8740", "", "", false},
		{"bad", "", "", false},
	}
	for _, c := range cases {
		err := CheckListen(c.listen, c.cert, c.key)
		if (err == nil) != c.ok {
			t.Errorf("CheckListen(%q, %q, %q) = %v, want ok=%v", c.listen, c.cert, c.key, err, c.ok)
		}
	}
}

func TestParsePortRange(t *testing.T) {
	r, err := ParsePortRange("7777-7786")
	if err != nil || r.Lo != 7777 || r.Hi != 7786 || r.Len() != 10 || !r.Contains(7780) || r.Contains(7787) {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := ParsePortRange("27015"); err != nil || r.Len() != 1 || r.String() != "27015" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, bad := range []string{"", "a-b", "0-10", "10-70000", "20-10", "1-2-3"} {
		if _, err := ParsePortRange(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if !(PortRange{1, 5}).Overlaps(PortRange{5, 9}) || (PortRange{1, 4}).Overlaps(PortRange{5, 9}) {
		t.Fatal("overlap wrong")
	}
}

func TestResolveRoot(t *testing.T) {
	dir := t.TempDir()
	got, err := ResolveRoot(dir)
	if err != nil || got != dir {
		t.Fatalf("flag: %q %v", got, err)
	}
	t.Setenv(RootEnv, filepath.Join(dir, "env"))
	got, err = ResolveRoot("")
	if err != nil || got != filepath.Join(dir, "env") {
		t.Fatalf("env: %q %v", got, err)
	}
	t.Setenv(RootEnv, "")
	got, err = ResolveRoot("")
	if err != nil || filepath.Base(got) != "durinn" || !filepath.IsAbs(got) {
		t.Fatalf("default: %q %v", got, err)
	}
}

func TestRefuseSuperuser(t *testing.T) {
	if runtime.GOOS == "linux" {
		if checkUID(0) == nil {
			t.Fatal("uid 0 accepted")
		}
	}
	if err := checkUID(1000); err != nil {
		t.Fatal(err)
	}
}

func TestPeekWritesNothing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	cfg, found, err := Peek(root)
	if err != nil || found || cfg.Listen != DefaultListen {
		t.Fatalf("peek missing: %+v %v %v", cfg, found, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("peek created the root: %v", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, FileName), []byte(`{"listen":"127.0.0.1:9001"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, found, err = Peek(root)
	if err != nil || !found || cfg.Listen != "127.0.0.1:9001" || cfg.GamePorts != DefaultGamePorts {
		t.Fatalf("peek: %+v %v %v", cfg, found, err)
	}
	if err := os.WriteFile(filepath.Join(root, FileName), []byte(`{"lisen":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Peek(root); err == nil {
		t.Fatal("unknown field accepted")
	}
}

// public_hosts takes host names and addresses, with or without a port.
func TestPublicHostsAccepted(t *testing.T) {
	c := Defaults(t.TempDir())
	c.PublicHosts = []string{"esm.example.com", "esm.example.com:8443", "192.0.2.4", "[2001:db8::1]:443", "[2001:db8::1]"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

// Local build sources come from the import folder: <root>/imports unless
// build_import_dir says otherwise, relative to the root.
func TestImportDir(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	c := Defaults(root)
	if got := c.ImportDir(); got != filepath.Join(root, "imports") {
		t.Errorf("default %q", got)
	}
	c.BuildImportDir = "incoming"
	if got := c.ImportDir(); got != filepath.Join(root, "incoming") {
		t.Errorf("relative %q", got)
	}
	abs := filepath.Join(t.TempDir(), "elsewhere")
	c.BuildImportDir = abs + string(filepath.Separator)
	if got := c.ImportDir(); got != abs {
		t.Errorf("absolute %q", got)
	}
}

// log_retention_days is how long the logs of game servers are kept: 90 days
// when it is not set (and then it is not written to the file, so an older
// ESM still reads it), 0 for ever, at most 3650 days; anything else is
// refused.
func TestLogRetentionDays(t *testing.T) {
	st := openStore(t)
	cfg, _, err := Load(st)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogRetentionDays != nil || cfg.LogRetention() != 90*24*time.Hour || DefaultLogRetentionDays != 90 {
		t.Fatalf("default: %v %s", cfg.LogRetentionDays, cfg.LogRetention())
	}
	if b, _ := st.ReadFile(FileName); strings.Contains(string(b), "log_retention") {
		t.Fatalf("the default file names log_retention_days:\n%s", b)
	}
	for body, want := range map[string]time.Duration{
		`{}`:                          90 * 24 * time.Hour,
		`{"log_retention_days":null}`: 90 * 24 * time.Hour,
		`{"log_retention_days":0}`:    0,
		`{"log_retention_days":1}`:    24 * time.Hour,
		`{"log_retention_days":30}`:   30 * 24 * time.Hour,
		`{"log_retention_days":3650}`: 3650 * 24 * time.Hour,
	} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(st)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := cfg.LogRetention(); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
		// Peek (doctor, the command line) reads it the same way.
		if peeked, _, err := Peek(st.Path()); err != nil || peeked.LogRetention() != want {
			t.Errorf("%s: peek %v %v", body, peeked, err)
		}
	}
	// A config that sets it keeps it when it is written, 0 included.
	cfg = Defaults(t.TempDir())
	zero := 0
	cfg.LogRetentionDays = &zero
	st = openStore(t)
	if err := Save(st, cfg); err != nil {
		t.Fatal(err)
	}
	if b, _ := st.ReadFile(FileName); !strings.Contains(string(b), `"log_retention_days": 0`) {
		t.Fatalf("a set 0 was not written:\n%s", b)
	}
	for _, body := range []string{
		`{"log_retention_days":-1}`,
		`{"log_retention_days":3651}`,
		`{"log_retention_days":1e9}`,
		`{"log_retention_days":1.5}`,
		`{"log_retention_days":"90"}`,
		`{"log_retention_days":"90d"}`,
	} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(st); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

// update_check_every sets how often the service looks for a newer ESM
// release: 5 minutes when it is not set (and then it is not written to the
// file, so an older ESM still reads it), a duration string or a number of
// seconds otherwise, never below 2 minutes.
func TestUpdateCheckEvery(t *testing.T) {
	st := openStore(t)
	cfg, _, err := Load(st)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.UpdateCheckEvery != nil || cfg.UpdateCheckInterval() != 5*time.Minute || DefaultUpdateCheckEvery != 5*time.Minute {
		t.Fatalf("default: %v %s", cfg.UpdateCheckEvery, cfg.UpdateCheckInterval())
	}
	if b, _ := st.ReadFile(FileName); strings.Contains(string(b), "update_check_every") {
		t.Fatalf("the default file names update_check_every:\n%s", b)
	}
	for body, want := range map[string]time.Duration{
		`{"update_check_every":"10m"}`:                       10 * time.Minute,
		`{"update_check_every":"2m"}`:                        2 * time.Minute,
		`{"update_check_every":150}`:                         150 * time.Second,
		`{"update_check_every":"2h","update_check":false}`:   2 * time.Hour,
		`{"update_check":true,"update_check_every":"1h30m"}`: 90 * time.Minute,
	} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(st)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := cfg.UpdateCheckInterval(); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
		if cfg.UpdateCheck != !strings.Contains(body, "false") {
			t.Errorf("%s: update_check %v", body, cfg.UpdateCheck)
		}
	}
	for _, body := range []string{
		`{"update_check_every":"59s"}`,
		`{"update_check_every":"1m"}`,
		`{"update_check_every":"1m59s"}`,
		`{"update_check_every":119}`,
		`{"update_check_every":"0"}`,
		`{"update_check_every":0}`,
		`{"update_check_every":"-5m"}`,
		`{"update_check_every":"often"}`,
	} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := Load(st)
		if err == nil {
			t.Errorf("%s accepted", body)
			continue
		}
		if strings.HasPrefix(body, `{"update_check_every":"often"`) {
			continue
		}
		if !strings.Contains(err.Error(), "config: update_check_every must be at least 2m") {
			t.Errorf("%s: %v", body, err)
		}
	}
	// Peek, which the command line uses, reads it the same way.
	root := filepath.Join(t.TempDir(), "root")
	os.MkdirAll(root, 0o700)
	os.WriteFile(filepath.Join(root, FileName), []byte(`{"update_check_every":"90s"}`), 0o600)
	if _, _, err := Peek(root); err == nil || !strings.Contains(err.Error(), "update_check_every") {
		t.Fatalf("peek of 90s: %v", err)
	}
	os.WriteFile(filepath.Join(root, FileName), []byte(`{"update_check_every":"15m"}`), 0o600)
	if cfg, _, err := Peek(root); err != nil || cfg.UpdateCheckInterval() != 15*time.Minute {
		t.Fatalf("peek of 15m: %v", err)
	}
}

// cluster_snapshot_days is how long the daily snapshots of the Weave Data
// folders of clusters are kept: 14 days when it is not set (and then it is
// not written to the file, so an older ESM still reads it), 1 to 3650 days;
// anything else, 0 included, is refused.
func TestClusterSnapshotDays(t *testing.T) {
	st := openStore(t)
	cfg, _, err := Load(st)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClusterSnapshotDays != nil || cfg.ClusterSnapshotKeep() != 14*24*time.Hour {
		t.Fatalf("default: %v %s", cfg.ClusterSnapshotDays, cfg.ClusterSnapshotKeep())
	}
	if b, _ := st.ReadFile(FileName); strings.Contains(string(b), "cluster_snapshot") {
		t.Fatalf("the default file names cluster_snapshot_days:\n%s", b)
	}
	for body, want := range map[string]time.Duration{
		`{}`:                             14 * 24 * time.Hour,
		`{"cluster_snapshot_days":1}`:    24 * time.Hour,
		`{"cluster_snapshot_days":3650}`: 3650 * 24 * time.Hour,
	} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, _, err := Load(st)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if got := cfg.ClusterSnapshotKeep(); got != want {
			t.Errorf("%s: %s, want %s", body, got, want)
		}
	}
	for _, body := range []string{`{"cluster_snapshot_days":0}`, `{"cluster_snapshot_days":-1}`, `{"cluster_snapshot_days":3651}`,
		`{"cluster_snapshot_days":"14"}`} {
		st := openStore(t)
		if err := st.WriteFile(FileName, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(st); err == nil {
			t.Errorf("%s: taken", body)
		}
	}
}
