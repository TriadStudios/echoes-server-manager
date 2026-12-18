// Package config loads and validates <root>/esm.json.
//
// A missing file is written with defaults on first run. Unknown fields are
// refused so typos in a hand-edited file are reported.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// FileName is the config file name inside the ESM root.
const FileName = "esm.json"

// Default values.
const (
	DefaultListen     = "127.0.0.1:8740"
	DefaultGamePorts  = "7777-7786"
	DefaultQueryPorts = "27015-27024"
	DefaultSupervisor = "auto"
	// DefaultStopTimeout is how long a stop waits for the server to exit
	// after its one SIGINT.
	DefaultStopTimeout        = 120 * time.Second
	DefaultReadyTimeout       = 120 * time.Second
	DefaultKeepPreviousBuilds = 2
	DefaultLogLevel           = "info"
	DefaultBackoffBase        = 5 * time.Second
	DefaultBackoffMax         = 5 * time.Minute
	DefaultBackoffWindow      = 10 * time.Minute
	DefaultBackoffMaxCrashes  = 5
	// DefaultBackupSaveWait is how long a backup of a running server waits
	// for the next world save before copying the save files anyway.
	DefaultBackupSaveWait = 2 * time.Minute
	// DefaultKeepSteamBuilds is how many builds of a Steam source, the
	// newest by build id, an install from that source leaves in place.
	DefaultKeepSteamBuilds = 3
	// DefaultUpdateCheckEvery is how often the service looks for a newer
	// ESM release at most when update_check_every is not set, and
	// MinUpdateCheckEvery the shortest update_check_every allowed (the
	// release server is not asked more often).
	DefaultUpdateCheckEvery = 5 * time.Minute
	MinUpdateCheckEvery     = 2 * time.Minute
	// DefaultLogRetentionDays is how many days the log files of game
	// servers are kept when log_retention_days is not set, and
	// MaxLogRetentionDays the most it may be set to (the game's own
	// LogRetentionDays has the same limit).
	DefaultLogRetentionDays = 90
	MaxLogRetentionDays     = 3650
	// DefaultClusterSnapshotDays is how many days the daily snapshots of
	// the Weave Data folders of clusters are kept when
	// cluster_snapshot_days is not set, and MaxClusterSnapshotDays the most
	// it may be set to.
	DefaultClusterSnapshotDays = 14
	MaxClusterSnapshotDays     = 3650
	// DefaultRootName is the folder under the user's home used when neither
	// --root nor ESM_ROOT is given. A service install would pass
	// --root /opt/durinn instead.
	DefaultRootName = "durinn"
	// RootEnv names the environment variable that sets the root.
	RootEnv = "ESM_ROOT"
)

// Duration is a time.Duration written as a Go duration string ("30s").
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

func (d Duration) String() string { return time.Duration(d).String() }

// MarshalJSON writes the duration as a string such as "1m30s".
func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

// UnmarshalJSON accepts a duration string ("30s") or a number of seconds.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		v, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q", s)
		}
		*d = Duration(v)
		return nil
	}
	var n float64
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("invalid duration %s", b)
	}
	*d = Duration(time.Duration(n * float64(time.Second)))
	return nil
}

// Backoff controls restarts after crashes: the wait before restart n is
// Base*2^n capped at Max; MaxCrashes crashes within Window means give up.
type Backoff struct {
	Base       Duration `json:"base"`
	Max        Duration `json:"max"`
	Window     Duration `json:"window"`
	MaxCrashes int      `json:"max_crashes"`
}

// Config is the content of esm.json.
type Config struct {
	Listen  string `json:"listen"`
	Socket  string `json:"socket,omitempty"` // empty means <root>/esm.sock
	TLSCert string `json:"tls_cert,omitempty"`
	TLSKey  string `json:"tls_key,omitempty"`
	// BehindTLSProxy says that browsers reach ESM only through a reverse
	// proxy that speaks TLS to them (ESM itself listens on loopback without
	// TLS). The session cookie is then marked Secure, as with tls_cert and
	// tls_key. Off by default: a Secure cookie is never sent over plain
	// http, so turning this on without such a proxy breaks browser logins.
	BehindTLSProxy bool `json:"behind_tls_proxy"`
	// PublicHosts are the host names (host, or host:port) browsers and
	// clients may use for ESM besides localhost, 127.0.0.1 and [::1] with
	// the listen port and the listen address itself: the name a reverse
	// proxy passes on, for one. A request for any other name is refused,
	// so a page of another site cannot reach ESM by pointing its own name
	// at this box.
	PublicHosts []string `json:"public_hosts,omitempty"`
	// APIListener is a second listener for the API alone, TLS only, for
	// clients on other machines (see APIListener). Nil, and not written to
	// the file, means off.
	APIListener *APIListener `json:"api_listener,omitempty"`
	// BuildImportDir is the folder a local build source (a folder or an
	// archive) must be in. Empty means <root>/imports; a relative path is
	// taken from the root.
	BuildImportDir     string   `json:"build_import_dir,omitempty"`
	GamePorts          string   `json:"game_ports"`
	QueryPorts         string   `json:"query_ports"`
	Supervisor         string   `json:"supervisor"` // auto | systemd | process
	Backoff            Backoff  `json:"backoff"`
	StopTimeout        Duration `json:"stop_timeout"`
	ReadyTimeout       Duration `json:"ready_timeout"`
	KeepPreviousBuilds int      `json:"keep_previous_builds"`
	BackupSaveWait     Duration `json:"backup_save_wait"`
	LogLevel           string   `json:"log_level"`
	// SteamAppID is the game's Steam app id, written next to the server
	// binary of every build ESM installs (see gameserver.SteamAppIDFile).
	// There is no default: unset, nothing is written and doctor warns.
	SteamAppID string `json:"steam_app_id,omitempty"`
	// SteamRuntimeDir is the folder that holds the 64-bit Steam client
	// libraries (gameserver.SteamLibraries); it goes first on every
	// server's LD_LIBRARY_PATH. Empty means <root>/steam/linux64; a
	// relative path is taken from the root.
	SteamRuntimeDir string `json:"steam_runtime_dir,omitempty"`
	// UpdateCheck lets the service look up the newest ESM release (at most
	// every UpdateCheckEvery, and only while someone looks at the box) to
	// say when a newer one is out. It never updates anything by itself. On
	// by default.
	UpdateCheck bool `json:"update_check"`
	// UpdateCheckEvery is how often that look is made at most (see
	// UpdateCheckInterval): default DefaultUpdateCheckEvery, at least
	// MinUpdateCheckEvery. Unset, it is not written to the file.
	UpdateCheckEvery *Duration `json:"update_check_every,omitempty"`
	// SteamCMD is the path of SteamCMD (steamcmd.sh on Linux, steamcmd.exe
	// on Windows), used to download builds of SteamSources. Empty means
	// <root>/steamcmd/steamcmd.sh (or .exe); a relative path is taken from
	// the root.
	SteamCMD string `json:"steamcmd,omitempty"`
	// SteamSources are Steam apps ESM installs builds from (see SteamSource).
	SteamSources []SteamSource `json:"steam_sources,omitempty"`
	// KeepSteamBuilds is how many builds of each Steam source are kept, the
	// newest by build id: after an install from a source, its older builds
	// that no instance uses are removed. At least 1.
	KeepSteamBuilds int `json:"keep_steam_builds"`
	// LogRetentionDays is how many days the log files of game servers are
	// kept: a file in an instance's log folders whose last change is older
	// than that is deleted (see instances, retention.go). 0 keeps them for
	// ever; at most MaxLogRetentionDays. Unset, DefaultLogRetentionDays
	// applies and it is not written to the file, so an older ESM still
	// reads the file.
	LogRetentionDays *int `json:"log_retention_days,omitempty"`
	// ClusterSnapshotDays is how many days the daily snapshots of the
	// shared Weave Data folders of clusters are kept (see instances,
	// clustersnapshot.go): a snapshot older than that is deleted, but the
	// newest of each cluster always stays. 1 to MaxClusterSnapshotDays.
	// Unset, DefaultClusterSnapshotDays applies and it is not written to
	// the file, so an older ESM still reads the file.
	ClusterSnapshotDays *int `json:"cluster_snapshot_days,omitempty"`

	// Root is the ESM root this config was loaded from. Not stored.
	Root string `json:"-"`
}

// Defaults returns the default configuration for root.
func Defaults(root string) *Config {
	return &Config{
		Listen:     DefaultListen,
		GamePorts:  DefaultGamePorts,
		QueryPorts: DefaultQueryPorts,
		Supervisor: DefaultSupervisor,
		Backoff: Backoff{
			Base:       Duration(DefaultBackoffBase),
			Max:        Duration(DefaultBackoffMax),
			Window:     Duration(DefaultBackoffWindow),
			MaxCrashes: DefaultBackoffMaxCrashes,
		},
		StopTimeout:        Duration(DefaultStopTimeout),
		ReadyTimeout:       Duration(DefaultReadyTimeout),
		KeepPreviousBuilds: DefaultKeepPreviousBuilds,
		KeepSteamBuilds:    DefaultKeepSteamBuilds,
		BackupSaveWait:     Duration(DefaultBackupSaveWait),
		LogLevel:           DefaultLogLevel,
		UpdateCheck:        true,
		Root:               root,
	}
}

// Load reads esm.json from the store root. Fields missing from the file keep
// their defaults. When the file does not exist the defaults are written and
// created is true.
func Load(st *store.Store) (cfg *Config, created bool, err error) {
	cfg = Defaults(st.Path())
	err = st.ReadJSON(FileName, cfg)
	if errors.Is(err, fs.ErrNotExist) {
		if err := cfg.Validate(); err != nil {
			return nil, false, err
		}
		if err := Save(st, cfg); err != nil {
			return nil, false, err
		}
		return cfg, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("config: %w", err)
	}
	cfg.Root = st.Path()
	if err := cfg.Validate(); err != nil {
		return nil, false, err
	}
	return cfg, false, nil
}

// Peek reads <root>/esm.json without creating or writing anything (for
// read-only callers such as doctor and the command line). A missing file
// gives the defaults and found=false.
func Peek(root string) (cfg *Config, found bool, err error) {
	cfg = Defaults(root)
	b, err := os.ReadFile(filepath.Join(root, FileName))
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("config: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(cfg); err != nil {
		return nil, true, fmt.Errorf("config: decode %s: %w", FileName, err)
	}
	cfg.Root = root
	if err := cfg.Validate(); err != nil {
		return nil, true, err
	}
	return cfg, true, nil
}

// Save writes cfg to esm.json.
func Save(st *store.Store, cfg *Config) error {
	return st.WriteJSON(FileName, cfg, 0o600)
}

// SocketPath returns the unix socket path, defaulting to <root>/esm.sock.
func (c *Config) SocketPath() string {
	if c.Socket != "" {
		return c.Socket
	}
	return filepath.Join(c.Root, "esm.sock")
}

// UpdateCheckInterval is how often the service looks for a newer ESM
// release at most: UpdateCheckEvery, or DefaultUpdateCheckEvery when it is
// not set.
func (c *Config) UpdateCheckInterval() time.Duration {
	if c.UpdateCheckEvery == nil {
		return DefaultUpdateCheckEvery
	}
	return c.UpdateCheckEvery.D()
}

// LogRetention is how long the log files of game servers are kept: 0 means
// for ever (log_retention_days is 0), otherwise log_retention_days, or
// DefaultLogRetentionDays when it is not set, in days of 24 hours.
func (c *Config) LogRetention() time.Duration {
	days := DefaultLogRetentionDays
	if c.LogRetentionDays != nil {
		days = *c.LogRetentionDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// ClusterSnapshotKeep is how long the snapshots of the Weave Data folders
// of clusters are kept: cluster_snapshot_days, or DefaultClusterSnapshotDays
// when it is not set, in days of 24 hours.
func (c *Config) ClusterSnapshotKeep() time.Duration {
	days := DefaultClusterSnapshotDays
	if c.ClusterSnapshotDays != nil {
		days = *c.ClusterSnapshotDays
	}
	return time.Duration(days) * 24 * time.Hour
}

// DefaultImportDir is the import folder inside the root.
const DefaultImportDir = "imports"

// ImportDir returns the absolute import folder for local build sources
// (see BuildImportDir).
func (c *Config) ImportDir() string {
	dir := c.BuildImportDir
	if dir == "" {
		dir = DefaultImportDir
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(c.Root, dir)
	}
	return filepath.Clean(dir)
}

// DefaultSteamRuntimeDir is the Steam runtime folder inside the root.
const DefaultSteamRuntimeDir = "steam/linux64"

// SteamRuntime returns the absolute Steam runtime folder (see
// SteamRuntimeDir).
func (c *Config) SteamRuntime() string {
	dir := c.SteamRuntimeDir
	if dir == "" {
		dir = filepath.FromSlash(DefaultSteamRuntimeDir)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(c.Root, dir)
	}
	return filepath.Clean(dir)
}

// Validate checks every field and returns the first problem found.
func (c *Config) Validate() error {
	if _, _, err := SplitListen(c.Listen); err != nil {
		return fmt.Errorf("config: listen: %w", err)
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return errors.New("config: tls_cert and tls_key must be set together")
	}
	for _, h := range c.PublicHosts {
		if err := checkPublicHost(h); err != nil {
			return fmt.Errorf("config: public_hosts: %w", err)
		}
	}
	if c.APIListener != nil {
		if err := c.APIListener.Validate(c.Listen); err != nil {
			return fmt.Errorf("config: api_listener: %w", err)
		}
	}
	g, err := ParsePortRange(c.GamePorts)
	if err != nil {
		return fmt.Errorf("config: game_ports: %w", err)
	}
	q, err := ParsePortRange(c.QueryPorts)
	if err != nil {
		return fmt.Errorf("config: query_ports: %w", err)
	}
	if g.Overlaps(q) {
		return errors.New("config: game_ports and query_ports overlap")
	}
	switch c.Supervisor {
	case "auto", "process":
	case "systemd":
		if runtime.GOOS != "linux" {
			return errors.New("config: supervisor \"systemd\" is only available on Linux")
		}
	default:
		return fmt.Errorf("config: supervisor must be auto, systemd or process, not %q", c.Supervisor)
	}
	b := c.Backoff
	if b.Base <= 0 || b.Max < b.Base || b.Window <= 0 || b.MaxCrashes < 1 {
		return errors.New("config: backoff needs base > 0, max >= base, window > 0, max_crashes >= 1")
	}
	if c.StopTimeout <= 0 {
		return errors.New("config: stop_timeout must be positive")
	}
	if c.ReadyTimeout <= 0 {
		return errors.New("config: ready_timeout must be positive")
	}
	if c.KeepPreviousBuilds < 0 {
		return errors.New("config: keep_previous_builds must not be negative")
	}
	if c.KeepSteamBuilds < 1 {
		return errors.New("config: keep_steam_builds must be at least 1")
	}
	if c.BackupSaveWait < 0 {
		return errors.New("config: backup_save_wait must not be negative")
	}
	if c.UpdateCheckEvery != nil && c.UpdateCheckEvery.D() < MinUpdateCheckEvery {
		return errors.New("config: update_check_every must be at least 2m (to stop looking, set update_check to false)")
	}
	if d := c.LogRetentionDays; d != nil && (*d < 0 || *d > MaxLogRetentionDays) {
		return fmt.Errorf("config: log_retention_days must be 0 (keep the logs of game servers for ever) to %d", MaxLogRetentionDays)
	}
	if d := c.ClusterSnapshotDays; d != nil && (*d < 1 || *d > MaxClusterSnapshotDays) {
		return fmt.Errorf("config: cluster_snapshot_days must be 1 to %d", MaxClusterSnapshotDays)
	}
	if c.SteamAppID != "" && !steamAppIDRe.MatchString(c.SteamAppID) {
		return errors.New("config: steam_app_id must be the app id's digits (1 to 10 of them)")
	}
	if strings.ContainsFunc(c.SteamRuntimeDir, func(r rune) bool { return r < 0x20 || r == 0x7f }) ||
		runtime.GOOS != "windows" && strings.Contains(c.SteamRuntimeDir, ":") {
		return errors.New(`config: steam_runtime_dir must be a folder path without control characters or ":"`)
	}
	if strings.ContainsFunc(c.SteamCMD, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("config: steamcmd must be a file path without control characters")
	}
	seen := map[string]bool{}
	for i, s := range c.SteamSources {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("config: steam_sources[%d]: %w", i, err)
		}
		if seen[s.Name] {
			return fmt.Errorf("config: steam_sources: %q is named twice", s.Name)
		}
		seen[s.Name] = true
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("config: log_level must be debug, info, warn or error, not %q", c.LogLevel)
	}
	return nil
}

var steamAppIDRe = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)

// checkPublicHost checks one public_hosts entry: a host name or address,
// with an optional port.
func checkPublicHost(h string) error {
	bad := fmt.Errorf("%q must be a host name, or host:port, without a scheme or path", h)
	if h == "" || len(h) > 255 || strings.ContainsAny(h, "/\\ \t@?#,;") {
		return bad
	}
	if host, port, err := net.SplitHostPort(h); err == nil {
		if n, ok := ParsePort(port); host == "" || !ok || n < 1 {
			return bad
		}
	} else if strings.Contains(strings.Trim(h, "[]"), ":") && net.ParseIP(strings.Trim(h, "[]")) == nil {
		return bad
	}
	return nil
}

// CheckListen enforces the exposure rule: a listen address that is not
// loopback needs both tls_cert and tls_key.
func (c *Config) CheckListen() error {
	return CheckListen(c.Listen, c.TLSCert, c.TLSKey)
}

// CheckListen is the exposure rule for an arbitrary address.
func CheckListen(listen, cert, key string) error {
	host, _, err := SplitListen(listen)
	if err != nil {
		return err
	}
	if IsLoopback(host) {
		return nil
	}
	if cert == "" || key == "" {
		return fmt.Errorf("refusing to listen on %s without TLS: set tls_cert and tls_key, or listen on 127.0.0.1 and put a reverse proxy in front", listen)
	}
	return nil
}

// SplitListen splits and checks a host:port listen address.
func SplitListen(listen string) (host string, port int, err error) {
	h, p, err := net.SplitHostPort(listen)
	if err != nil {
		return "", 0, fmt.Errorf("invalid address %q: %w", listen, err)
	}
	n, ok := ParsePort(p)
	if !ok {
		return "", 0, fmt.Errorf("invalid port in %q", listen)
	}
	return h, n, nil
}

// ParsePort reads a port: 0 to 65535 in decimal digits only (no sign, no
// spaces, at most five digits).
func ParsePort(p string) (int, bool) {
	if p == "" || len(p) > 5 || strings.Trim(p, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(p)
	return n, err == nil && n <= 65535
}

// IsLoopback reports whether host is "localhost" or a loopback IP
// (127.0.0.0/8 or ::1). An empty host means every interface: not loopback.
func IsLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// PortRange is an inclusive range of ports.
type PortRange struct{ Lo, Hi int }

// ParsePortRange parses "7777-7786" or a single port "7777".
func ParsePortRange(s string) (PortRange, error) {
	lo, hi, found := strings.Cut(strings.TrimSpace(s), "-")
	if !found {
		hi = lo
	}
	a, err1 := strconv.Atoi(strings.TrimSpace(lo))
	b, err2 := strconv.Atoi(strings.TrimSpace(hi))
	if err1 != nil || err2 != nil {
		return PortRange{}, fmt.Errorf("invalid port range %q", s)
	}
	if a < 1 || b > 65535 || a > b {
		return PortRange{}, fmt.Errorf("port range %q must be within 1-65535 and low-high", s)
	}
	return PortRange{a, b}, nil
}

// Len returns the number of ports in the range.
func (r PortRange) Len() int { return r.Hi - r.Lo + 1 }

// Contains reports whether p is in the range.
func (r PortRange) Contains(p int) bool { return p >= r.Lo && p <= r.Hi }

// Overlaps reports whether the two ranges share a port.
func (r PortRange) Overlaps(o PortRange) bool { return r.Lo <= o.Hi && o.Lo <= r.Hi }

func (r PortRange) String() string {
	if r.Lo == r.Hi {
		return strconv.Itoa(r.Lo)
	}
	return fmt.Sprintf("%d-%d", r.Lo, r.Hi)
}

// ResolveRoot picks the ESM root: the flag value, else $ESM_ROOT, else
// ~/durinn. The result is absolute.
func ResolveRoot(flagValue string) (string, error) {
	root := flagValue
	if root == "" {
		root = os.Getenv(RootEnv)
	}
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot find the home directory; pass --root: %w", err)
		}
		root = filepath.Join(home, DefaultRootName)
	}
	return filepath.Abs(root)
}

// CheckNotRoot refuses to run as the Linux superuser.
func CheckNotRoot() error {
	return checkUID(os.Geteuid())
}

func checkUID(uid int) error {
	if runtime.GOOS == "linux" && uid == 0 {
		return errors.New("esm refuses to run as root: create an unprivileged user for it (for a service install, own /opt/durinn by that user and pass --root /opt/durinn)")
	}
	return nil
}
