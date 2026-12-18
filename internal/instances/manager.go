package instances

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/builds"
	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/events"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/netbind"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
	"github.com/TriadStudios/echoes-server-manager/internal/supervisor"
)

// Folders inside the ESM root.
const (
	instancesDir = "instances"
	backupsDir   = "backups"
)

func instDir(name string) string      { return instancesDir + "/" + name }
func instFile(name string) string     { return instDir(name) + "/instance.json" }
func revisionFile(name string) string { return instDir(name) + "/revision" }
func secretsFile(name string) string  { return instDir(name) + "/secrets.json" }
func dataDir(name string) string      { return instDir(name) + "/data" }
func consoleFile(name string) string  { return instDir(name) + "/console.log" }
func stateFile(name string) string    { return instDir(name) + "/run/state.json" }
func serverLog(name string) string    { return instDir(name) + "/" + gameserver.ServerLogRel }

// previousServerLog is where the server log of the run before the current
// one is kept: each start begins a new server log.
func previousServerLog(name string) string { return instDir(name) + "/logs/server.previous.log" }

// previousConsoleFile is where the console output of the run before the
// current one is kept: each start begins a new console.log, so that old
// output ages out with log_retention_days (see retention.go) instead of
// staying in a file that grows for as long as the instance exists.
func previousConsoleFile(name string) string { return instDir(name) + "/console.previous.log" }

// runSecretsFile is the secrets file a server is started with (the
// adapter's format). It is written before each start and removed once the
// server has stopped.
func runSecretsFile(name string) string {
	return instDir(name) + "/run/" + gameserver.SecretsFileName
}

// ErrClosed is returned once the manager is closed.
var ErrClosed = fault.New(fault.Conflict, "shutting_down", "ESM is shutting down")

// Options configure a Manager.
type Options struct {
	Store      *store.Store
	Config     *config.Config
	Supervisor supervisor.Supervisor
	Builds     *builds.Manager
	Bus        *events.Bus
	Logger     *slog.Logger

	// WatchInterval is how often running servers are checked (default 1s).
	WatchInterval time.Duration
	// SchedulerInterval is how often schedules are checked (default 15s).
	SchedulerInterval time.Duration
	// LogSweepInterval is how often the log folders of the instances are
	// swept of files older than log_retention_days (default an hour); the
	// first sweep runs when Resume is called. See retention.go.
	LogSweepInterval time.Duration
	// ClusterSnapshotInterval is how often ESM looks whether a snapshot of
	// a cluster's Weave Data folder is due (default an hour); the first
	// look is 5 minutes after Resume is called, or this long when it is
	// shorter. See clustersnapshot.go.
	ClusterSnapshotInterval time.Duration
	// ProbeTimeout bounds one query-port probe (default 200ms).
	ProbeTimeout time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time
	// SteamTarget, when set, returns the newest installed build of a Steam
	// source and when it was first seen (see steam.Manager.Target): what
	// instances that follow the source update to.
	SteamTarget func(source string) (version string, since time.Time, ok bool)
	// Audit records automatic updates.
	Audit *audit.Log
	// SteamAccounts makes the Steam game server accounts of official
	// instances (nil: none can be made).
	SteamAccounts SteamAccounts
}

// View is an instance as the API shows it: settings, which secrets are set,
// the live status, what ESM can read about the running server right now,
// the next scheduled work, and warnings (codes, see WarningText) about
// things an operator should know.
type View struct {
	Instance
	// Revision is the instance's revision (see Condition): it counts the
	// stored changes of the instance, from 1.
	Revision  int64       `json:"revision"`
	Secrets   SecretFlags `json:"secrets"`
	Status    Status      `json:"status"`
	Live      Live        `json:"live"`
	Scheduled Scheduled   `json:"scheduled"`
	Warnings  []string    `json:"warnings"`
	// UnsafeStoredSettings names the settings of the warning
	// unsafe_stored_settings (see Instance.storedUnsafe); never a value.
	UnsafeStoredSettings []string `json:"unsafe_stored_settings,omitempty"`
	// UpdateAvailable says that the Steam source the instance's build came
	// from has a newer installed build of its channel; Update has the
	// details.
	UpdateAvailable bool       `json:"update_available"`
	Update          UpdateInfo `json:"update"`
	// SteamAccount is the Steam game server account ESM made for the
	// instance (an official instance), null when it has none. Its login
	// token is the secret steam_login_token, never shown.
	SteamAccount *SteamAccount `json:"steam_account"`
	// WeaveData and ShareTribes are the instance's Weave Data settings (see
	// weave.go), which are kept beside instance.json.
	WeaveData   bool `json:"weave_data"`
	ShareTribes bool `json:"share_tribes"`
}

// LogLine is the data of a "log" event.
type LogLine struct {
	Source string `json:"source"` // server | console
	Line   string `json:"line"`
}

// Manager runs the instances of one ESM root.
type Manager struct {
	st     *store.Store
	cfg    *config.Config
	sup    supervisor.Supervisor
	builds *builds.Manager
	bus    *events.Bus
	log    *slog.Logger
	opts   Options
	games  config.PortRange
	query  config.PortRange

	mu     sync.Mutex // guards insts and port and build bookkeeping
	insts  map[string]*rt
	closed bool
	quit   chan struct{}
	wg     sync.WaitGroup

	// logSweepNotes are the problems the last log retention sweep had, by
	// instance folder, so the same problem is reported once (see
	// retainLogs). Guarded by logSweepMu.
	logSweepMu    sync.Mutex
	logSweepNotes map[string]string
}

// rt is the runtime record of one instance.
type rt struct {
	name string
	op   sync.Mutex // serializes life-cycle operations

	mu           sync.Mutex // guards everything below
	cfg          Instance
	revision     int64 // the instance's revision, 1 or more (see storeRevision)
	status       Status
	crashes      []time.Time
	gen          uint64 // bumped whenever the current run ends or is replaced
	cur          *run
	restartTimer *time.Timer
	nextRestart  time.Time
	nextBackup   time.Time
	deleted      bool
	// launching is set while a start of this instance writes the secrets
	// file and starts the server, so a watcher that sees the earlier server
	// gone does not remove the file under the new one.
	launching bool
	// current are the passwords now set and started the ones the last
	// started server was given; filter masks both in server output.
	current []string
	started []string
	filter  *gameserver.Scrubber
	// hiddenGen counts how often the instance was set to pass its
	// passwords on the command line. A reader of its output for the read
	// role checks that it did not change while it read.
	hiddenGen uint64
	// serverID is the Steam server id the running server logged, "" while
	// none is known. It is new at every start unless the server logged on
	// with a Steam login token, and is never stored.
	serverID string
	// auto is the scheduler's state of an automatic update.
	auto autoState
	// unverified is an automatic update that switched the build while the
	// instance was stopped; the next start checks it (see unverified.go).
	unverified unverified
	// updating are the builds an update under way may still need: the one
	// the instance ran when the update began, which a failed update goes
	// back to, and the one it updates to. Pruning keeps both until the
	// update ends (see holdBuilds). Set with m.mu held as well.
	updating []string
}

// setFilterLocked rebuilds the filter for server output. in.mu must be
// held.
func (in *rt) setFilterLocked() {
	in.filter = gameserver.NewScrubber(append(slices.Clone(in.current), in.started...))
}

// outputFilter returns the filter for the instance's server output.
func (in *rt) outputFilter() *gameserver.Scrubber {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.filter
}

// showOutput prepares one line a server wrote for showing. By design the
// line holds no password: a server gets its passwords in a file, not on its
// command line. As a second line of defence, should a server print them
// itself, the passwords now set and the ones it was started with are
// masked, like anything that looks like a password switch or an API token.
// Then the line is cut.
//
// Only what a server wrote is filtered like this. What ESM says itself
// (state reasons, errors) holds no password and is never matched against
// one: masking a password out of ESM's own words would only show where it
// was.
//
// A line longer than maxScrubBytes is cut to that before it is masked, so
// a huge line costs no more than a long one. The cut may split a password,
// leaving its start unmasked at the end of the piece; that end is never
// shown as long as the masked piece is longer than what is shown plus the
// longest password form. When masks shrank it more than that, the whole
// line is masked instead.
func showOutput(filter *gameserver.Scrubber, line string) string {
	mask := func(s string) string { return audit.Scrub(filter.Scrub(s)) }
	if len(line) > maxScrubBytes {
		guard := max(filter.Longest(), scrubGuard)
		if out := mask(line[:maxScrubBytes]); len(out) >= maxLineBytes+guard {
			return showLine(out)
		}
	}
	return showLine(mask(line))
}

// run is one start of a server process.
type run struct {
	gen         uint64
	autoRestart bool // a crash before ready leads to a restart
	done        chan struct{}
	once        sync.Once
	err         error
}

func (r *run) finish(err error) {
	r.once.Do(func() {
		r.err = err
		close(r.done)
	})
}

// New loads every instance under the root. Call Resume to adopt running
// servers and begin watching.
func New(opts Options) (*Manager, error) {
	if opts.WatchInterval <= 0 {
		opts.WatchInterval = time.Second
	}
	if opts.SchedulerInterval <= 0 {
		opts.SchedulerInterval = 15 * time.Second
	}
	if opts.LogSweepInterval <= 0 {
		opts.LogSweepInterval = DefaultLogSweepInterval
	}
	if opts.ClusterSnapshotInterval <= 0 {
		opts.ClusterSnapshotInterval = DefaultClusterSnapshotInterval
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = 200 * time.Millisecond
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Bus == nil {
		opts.Bus = events.NewBus(1)
	}
	g, err := config.ParsePortRange(opts.Config.GamePorts)
	if err != nil {
		return nil, err
	}
	q, err := config.ParsePortRange(opts.Config.QueryPorts)
	if err != nil {
		return nil, err
	}
	m := &Manager{
		st: opts.Store, cfg: opts.Config, sup: opts.Supervisor, builds: opts.Builds, bus: opts.Bus,
		log: opts.Logger, opts: opts, games: g, query: q,
		insts: make(map[string]*rt), quit: make(chan struct{}),
	}
	if err := m.st.MkdirAll(instancesDir, 0o700); err != nil {
		return nil, err
	}
	entries, err := m.st.ReadDir(instancesDir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() || !ValidName(e.Name()) {
			continue
		}
		var in Instance
		if err := m.st.ReadJSON(instFile(e.Name()), &in); err != nil {
			m.log.Warn("skipping unreadable instance", "instance", e.Name(), "err", err)
			continue
		}
		in.normalize()
		if in.SecretDelivery == "" {
			in.SecretDelivery = gameserver.SecretDelivery
		}
		if in.Name != e.Name() {
			m.log.Warn("skipping instance whose name does not match its folder", "folder", e.Name(), "name", in.Name)
			continue
		}
		// Weave Data that cannot be read stays off: its server trades with
		// no cluster until the file is put right and ESM starts again.
		if in.Weave, err = m.readWeave(in.Name); err != nil {
			m.log.Warn("cannot read the Weave Data settings of an instance; Weave Data stays off for it", "instance", in.Name, "err", err)
			in.Weave = WeaveSettings{}
		}
		r := &rt{name: in.Name, cfg: in, revision: m.loadRevision(in.Name)}
		sec, err := m.readSecrets(in.Name)
		if err != nil {
			m.log.Warn("cannot read the secrets of an instance", "instance", in.Name, "err", err)
		}
		r.current = sec.forServer().Values()
		// A server that is still running was given what its secrets file
		// holds.
		if b, err := m.st.ReadFile(runSecretsFile(in.Name)); err == nil {
			if given, err := gameserver.ParseSecretsFile(b); err == nil {
				r.started = given.Values()
			}
		}
		r.setFilterLocked()
		r.auto, r.unverified = m.loadAuto(in.Name)
		if r.unverified.build != in.Build {
			// The build was changed since: nothing is left to check.
			r.unverified = unverified{}
		}
		r.status = Status{Name: in.Name, State: Stopped, Since: m.now(), Build: in.Build,
			UpdateUnverified: r.unverified.build != "", UpdateRollbackBuild: r.unverified.from}
		var last Status
		if err := m.st.ReadJSON(stateFile(in.Name), &last); err == nil {
			if last.GaveUp || last.State == Failed {
				r.status.State, r.status.Reason, r.status.GaveUp = Failed, audit.Scrub(last.Reason), last.GaveUp
			} else if last.State.active() {
				r.status.Reason = "found not running when ESM started"
			}
		}
		m.insts[in.Name] = r
	}
	return m, nil
}

func (m *Manager) now() time.Time { return m.opts.Now().UTC() }

// Resume adopts servers that are still running from an earlier ESM run,
// starts the autostart instances that are not running, and starts the
// scheduler. Call it once after New.
func (m *Manager) Resume() error {
	procs, err := m.sup.Adopt()
	if err != nil {
		m.log.Warn("cannot look for running servers", "err", err)
	}
	adopted := map[string]bool{}
	for _, p := range procs {
		in := m.lookup(p.Name)
		if in == nil {
			continue
		}
		adopted[p.Name] = true
		m.adoptRun(in, p)
	}
	for _, in := range m.all() {
		in.mu.Lock()
		auto := in.cfg.Autostart && !in.status.GaveUp
		if err == nil && !adopted[in.name] {
			// Its server stopped while ESM was away: the secrets file it
			// was started with goes.
			m.dropRunSecretsLocked(in)
			in.started = nil
			in.setFilterLocked()
		}
		unsafe := in.cfg.OutputHidden()
		in.mu.Unlock()
		if unsafe {
			m.warnUnsafe(in.name)
		}
		if auto && !adopted[in.name] {
			go func(name string) {
				if _, err := m.Start(context.Background(), name, false); err != nil {
					m.log.Warn("autostart failed", "instance", name, "err", err)
				}
			}(in.name)
		}
	}
	if m.track() {
		go m.schedLoop()
	}
	if m.track() {
		go m.logSweepLoop()
	}
	if m.track() {
		go m.clusterSnapshotLoop()
	}
	return nil
}

// Close stops watching and scheduling. Game servers keep running; Close
// returns how many are still running.
func (m *Manager) Close() int {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0
	}
	m.closed = true
	close(m.quit)
	all := m.allLocked()
	m.mu.Unlock()
	for _, in := range all {
		in.mu.Lock()
		if in.restartTimer != nil {
			in.restartTimer.Stop()
			in.restartTimer = nil
		}
		in.mu.Unlock()
	}
	m.wg.Wait()
	n := 0
	for _, in := range all {
		if pr, err := m.sup.Status(in.name); err == nil && pr.Running {
			n++
		}
	}
	return n
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// track registers a goroutine that Close waits for. It returns false once
// the manager is closed; checking and adding under one lock keeps Add from
// racing with Close's Wait.
func (m *Manager) track() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.wg.Add(1)
	return true
}

func (m *Manager) lookup(name string) *rt {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.insts[name]
}

func (m *Manager) get(name string) (*rt, error) {
	if in := m.lookup(name); in != nil {
		return in, nil
	}
	return nil, fault.NotFoundf("instance %q not found", name)
}

// lockLive takes the lifecycle lock of in (in.op) and checks that in is
// still the instance its name lists. A call that got the instance before a
// delete and waited for the lock behind it finds it gone (not found), and
// so never starts, stops, backs up, changes or deletes what is no longer
// there, nor a newer instance of the same name. On an error the lock is not
// held.
func (m *Manager) lockLive(in *rt) error {
	in.op.Lock()
	if m.lookup(in.name) != in {
		in.op.Unlock()
		return fault.NotFoundf("instance %q not found", in.name)
	}
	return nil
}

func (m *Manager) all() []*rt {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.allLocked()
}

func (m *Manager) allLocked() []*rt {
	out := make([]*rt, 0, len(m.insts))
	for _, in := range m.insts {
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b *rt) int {
		if a.name < b.name {
			return -1
		}
		if a.name > b.name {
			return 1
		}
		return 0
	})
	return out
}

// setLocked changes the state, then mirrors and publishes it. in.mu must
// be held.
func (m *Manager) setLocked(in *rt, s State, reason string) {
	in.status.State = s
	in.status.Reason = reason
	in.status.Since = m.now()
	m.emitLocked(in)
}

// emitLocked mirrors the status to state.json and publishes it. in.mu must
// be held so events and the file follow the order of changes.
func (m *Manager) emitLocked(in *rt) {
	in.status.Reason = audit.Scrub(in.status.Reason)
	st := in.status
	if in.deleted {
		return
	}
	if err := m.st.WriteJSON(stateFile(in.name), st, 0o600); err != nil {
		m.log.Warn("cannot write state file", "instance", in.name, "err", err)
	}
	m.publishState(in.name, st, in.cfg.OutputHidden())
	m.log.Info("instance state", "instance", in.name, "state", st.State, "reason", st.Reason)
}

// publishState publishes a state event. When the instance's output is
// hidden from the read role the event is restricted: that role gets it
// with the notice in place of the reason, also when it asks for remembered
// events later, whatever the instance is set to by then.
func (m *Manager) publishState(name string, st Status, hidden bool) {
	if hidden {
		m.bus.PublishRestricted(events.TypeState, name, st, st.ForRead())
		return
	}
	m.bus.Publish(events.TypeState, name, st)
}

func (m *Manager) view(in *rt) View {
	in.mu.Lock()
	v := View{Instance: in.cfg.clone(), Revision: in.revision, Status: in.status, Scheduled: m.scheduledLocked(in),
		WeaveData: in.cfg.Weave.WeaveData, ShareTribes: in.cfg.Weave.ShareTribes}
	serverID := in.serverID
	auto := in.auto
	in.mu.Unlock()
	v.Update = m.updateInfo(v.Instance, auto)
	v.UpdateAvailable = v.Update.Target != ""
	sec, _ := m.readSecrets(in.name)
	v.Secrets = sec.flags()
	v.SteamAccount, _ = m.readSteamAccount(in.name)
	v.Status.SteamLoginTokenSet = v.Secrets.SteamLoginTokenSet
	if v.SteamAccount != nil {
		v.Status.SteamID = v.SteamAccount.SteamID
	}
	v.UnsafeStoredSettings = v.Instance.storedUnsafe(sec)
	v.Live = m.live(v, serverID)
	v.Warnings = m.warnings(v, m.lineLength(v.Instance, sec) > gameserver.MaxLineLength)
	return v
}

// warnings lists, as codes, what an operator should know about an instance
// on this box. longLine says that its server command line is longer than a
// change may make it. It is never nil.
func (m *Manager) warnings(v View, longLine bool) []string {
	w := []string{}
	switch {
	case v.OutputHidden():
		w = append(w, WarnSecretsOnCommandLine)
	case v.Status.State == Running && v.Secrets.any() && !m.serverConfirms(v):
		w = append(w, WarnSecretsUnconfirmed)
	}
	if !m.sup.LimitsEnforced() && (v.Limits.MemoryMax != "" || v.Limits.CPUQuotaPercent > 0) {
		w = append(w, WarnLimitsNotEnforced)
	}
	if v.MaxPlayers > gameserver.MaxPlayersLimit {
		w = append(w, WarnMaxPlayersAboveGame)
	}
	if len(v.UnsafeStoredSettings) > 0 {
		w = append(w, WarnUnsafeStoredSettings)
	}
	if longLine {
		w = append(w, WarnCommandLineTooLong)
	}
	if v.Weave.WeaveData && v.Cluster == "" {
		w = append(w, WarnWeaveDataWithoutCluster)
	}
	return w
}

// serverConfirms reports whether the running server of v says, in its
// status file, that it took every password that is set. No status file, or
// one of another process, is no confirmation. A file that cannot be read
// right now says nothing, and counts as confirmation rather than raise a
// false alarm.
func (m *Manager) serverConfirms(v View) bool {
	b, err := m.st.ReadFile(dataDir(v.Name) + "/" + gameserver.StatusFileRel)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	var s gameserver.Status
	if err != nil || json.Unmarshal(b, &s) != nil {
		return true
	}
	if s.PID != 0 && v.Status.PID != 0 && s.PID != v.Status.PID {
		return false
	}
	return (!v.Secrets.ServerPasswordSet || s.ServerPasswordSet) && (!v.Secrets.AdminPasswordSet || s.AdminPasswordSet) &&
		(!v.Secrets.AnnouncementsTokenSet || s.AnnouncementsTokenSet) && (!v.Secrets.ProblemReportTokenSet || s.ProblemReportTokenSet) &&
		(!v.Secrets.SteamLoginTokenSet || s.SteamLoginTokenSet)
}

// List returns every instance, sorted by name.
func (m *Manager) List() []View {
	out := []View{}
	for _, in := range m.all() {
		out = append(out, m.view(in))
	}
	return out
}

// Get returns one instance.
func (m *Manager) Get(name string) (View, error) {
	in, err := m.get(name)
	if err != nil {
		return View{}, err
	}
	return m.view(in), nil
}

// Status returns the live status of one instance.
func (m *Manager) Status(name string) (Status, error) {
	in, err := m.get(name)
	if err != nil {
		return Status{}, err
	}
	in.mu.Lock()
	st := in.status
	in.mu.Unlock()
	// What the stored state never holds (see Status.SteamID): read now.
	if sec, err := m.readSecrets(name); err == nil {
		st.SteamLoginTokenSet = sec.SteamLoginToken != ""
	}
	if a, _ := m.readSteamAccount(name); a != nil {
		st.SteamID = a.SteamID
	}
	return st, nil
}

// Create makes a new instance. It is stopped until started.
//
// An official instance (req.Official) also gets a Steam game server
// account of its own, whose login token becomes its steam_login_token (see
// makeOfficial). That needs a Steam Web API key and steam_app_id, which are
// checked first; the instance is then made as any other, and the account
// made for it with the instance's lifecycle lock held. When Steam does not
// make the account, or it cannot be stored, the new instance is removed
// again and Create fails.
func (m *Manager) Create(req CreateRequest) (View, error) {
	if req.Official {
		if err := m.steamReady(); err != nil {
			return View{}, err
		}
	}
	r, err := m.create(req)
	if err != nil {
		return View{}, err
	}
	if req.Official {
		defer r.op.Unlock()
		if err := m.makeOfficial(r); err != nil {
			m.removeLocal(r, "creation failed")
			m.log.Warn("official instance not created: its Steam game server account could not be made", "instance", r.name, "err", err)
			return View{}, err
		}
	}
	v := m.view(r)
	if v.OutputHidden() {
		m.warnUnsafe(r.name)
	}
	return v, nil
}

// create makes the instance of req, holding m.mu. For an official instance
// it returns with the new instance's lifecycle lock (op) held.
func (m *Manager) create(req CreateRequest) (*rt, error) {
	if !ValidName(req.Name) {
		return nil, invalid("name", "must match %s", nameRe)
	}
	// The name is in the folders ESM puts on the server command line.
	if found, ok := gameserver.SearchedName(req.Name); ok {
		return nil, fault.New(fault.Invalid, "unsafe_argument",
			"name: an instance name may not hold %q: the server's engine searches its whole command line for that as plain text, and the instance's folders are on that line", found)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if _, ok := m.insts[req.Name]; ok || m.st.Exists(instDir(req.Name)) {
		return nil, fault.New(fault.Conflict, "instance_exists", "instance %s already exists", req.Name)
	}
	channel := builds.ChannelLive
	if req.Channel != nil {
		channel = *req.Channel
	}
	var b builds.Build
	if req.Build == "" {
		list, err := m.builds.List()
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(list, func(b builds.Build) bool { return b.Channel == channel })
		if i < 0 {
			return nil, fault.New(fault.Invalid, "no_build", "no %s build is installed; install one first", channel)
		}
		b = list[i]
	} else {
		var err error
		if b, err = m.builds.Get(req.Build); err != nil {
			if fault.Is(err, fault.NotFound) {
				return nil, fault.New(fault.Invalid, "no_build", "build %s is not installed", req.Build)
			}
			return nil, err
		}
		if req.Channel == nil {
			channel = b.Channel
		}
	}
	if b.Channel != channel {
		return nil, invalid("channel", "build %s is a %s build; the instance channel must match", b.Version, b.Channel)
	}
	now := m.now()
	in := Instance{
		Name: req.Name, DisplayName: req.Name, Channel: channel, Build: b.Version, World: req.Name,
		MaxPlayers: DefaultMaxPlayers, Listed: channel == builds.ChannelLive, RestartOnCrash: true,
		Backup: BackupPolicy{Keep: DefaultBackupKeep}, SecretDelivery: gameserver.SecretDelivery,
		Created: now, Updated: now,
	}
	in.normalize()
	req.Settings.apply(&in)
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if err := in.checkChanges(nil, now); err != nil {
		return nil, err
	}
	if err := in.checkWeave(nil, req.ConfirmShareTribes); err != nil {
		return nil, err
	}
	ports, err := m.allocPortsLocked(in.BindIP, in.Ports, "", nil)
	if err != nil {
		return nil, err
	}
	in.Ports = ports
	if err := m.checkLine(nil, Secrets{}, in, Secrets{}); err != nil {
		return nil, err
	}
	for _, d := range []string{dataDir(in.Name), instDir(in.Name) + "/run"} {
		if err := m.st.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	// Weave Data that is on is written first: an instance.json without it
	// would load with it off.
	if in.Weave != (WeaveSettings{}) {
		if err := m.storeWeave(in.Name, in.Weave); err != nil {
			m.st.RemoveAll(instDir(in.Name))
			return nil, err
		}
	}
	if err := m.st.WriteJSON(instFile(in.Name), in, 0o600); err != nil {
		m.st.RemoveAll(instDir(in.Name))
		return nil, err
	}
	// A revision file is made by the first change: none is revision 1.
	r := &rt{name: in.Name, cfg: in, revision: 1}
	r.setFilterLocked()
	r.status = Status{Name: in.Name, Build: in.Build}
	if req.Official {
		// Nobody else can hold the lock of an instance not yet listed.
		r.op.Lock()
	}
	m.insts[in.Name] = r
	r.mu.Lock()
	m.setLocked(r, Stopped, "created")
	r.mu.Unlock()
	m.log.Info("instance created", "instance", in.Name, "build", in.Build, "game_port", ports.Game, "query_port", ports.Query,
		"official", req.Official)
	return r, nil
}

// warnUnsafe writes the warning about an instance that passes its
// passwords on the server command line to the service log.
func (m *Manager) warnUnsafe(name string) {
	m.log.Warn("instance passes its passwords on the server command line: "+WarningText(WarnSecretsOnCommandLine), "instance", name)
}

// outputSetAside is the state reason of an instance right after its
// server output was set aside.
const outputSetAside = "server output set aside: secret_delivery changed to file"

// Patch changes settings. Changes to a running instance take effect at the
// next start; restartRequired says so.
//
// One change is refused while the instance runs: secret_delivery from
// "command_line" back to "file". What the server wrote until then holds its
// command line with the passwords. The read role, kept from that output so
// far, may see the instance's output again after the change, so the change
// sets the output files aside (see setAsideOutput), and that needs the
// server stopped.
func (m *Manager) Patch(name string, req PatchRequest) (v View, restartRequired bool, err error) {
	return m.PatchIf(name, req, Condition{})
}

// PatchIf is Patch that is made only when the instance meets cond (see
// Condition): a stored change since the caller read the instance, by anyone,
// is refused (fault.Precondition, code ErrChangedCode) and nothing is done.
// The condition is checked once the instance's operation lock is held and
// before the change is checked itself (what is wrong with the request
// whatever the instance is, a Build in it, is refused before that), and the
// change is written under the same lock, so of several changes made for the
// same revision exactly one is made. The view returned carries the revision
// the change made. The revision is stored (storeRevision) before the
// settings are, and shown (in.revision) in the same step as the settings: a
// view never shows a revision with the settings of the one before.
func (m *Manager) PatchIf(name string, req PatchRequest, cond Condition) (v View, restartRequired bool, err error) {
	in, err := m.get(name)
	if err != nil {
		return View{}, false, err
	}
	if req.Build != nil {
		return View{}, false, invalid("build", "is changed with an update, not here")
	}
	if err := m.lockLive(in); err != nil {
		return View{}, false, err
	}
	defer in.op.Unlock()
	in.mu.Lock()
	old := in.cfg.clone()
	revision := in.revision
	active := in.status.State.active()
	in.mu.Unlock()
	if err := cond.check(name, revision); err != nil {
		return View{}, false, err
	}
	cfg := old.clone()
	portsGiven := req.Settings.apply(&cfg)
	if err := cfg.Validate(); err != nil {
		return View{}, false, err
	}
	if err := cfg.checkChanges(&old, m.now()); err != nil {
		return View{}, false, err
	}
	if err := cfg.checkWeave(&old, req.ConfirmShareTribes); err != nil {
		return View{}, false, err
	}
	secrets, err := m.readSecrets(name)
	if err != nil {
		return View{}, false, err
	}
	if err := checkPasswordsInSettings(cfg, secrets); err != nil {
		return View{}, false, err
	}
	toFile := old.OutputHidden() && !cfg.OutputHidden()
	toCommandLine := !old.OutputHidden() && cfg.OutputHidden()
	// On the command line a secret is a value like any other there.
	if field, why, bad := secrets.commandLineProblem(); toCommandLine && bad {
		return View{}, false, fault.New(fault.Invalid, "unsafe_argument",
			"secret_delivery: cannot be %q while the %s cannot go on the server command line: it %s; set another %s first, or keep %q",
			gameserver.DeliveryCommandLine, field, why, field, gameserver.DeliveryFile)
	}
	if toFile && (active || m.alive(name)) {
		return View{}, false, fault.New(fault.Conflict, "instance_running",
			"instance %s is running; stop it before changing secret_delivery to %q: its server output so far holds the passwords and is set aside at the change",
			name, cfg.SecretDelivery)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.Channel != old.Channel {
		b, err := m.builds.Get(cfg.Build)
		if err == nil && b.Channel != cfg.Channel {
			return View{}, false, invalid("channel", "build %s is a %s build; update to a %s build instead", b.Version, b.Channel, cfg.Channel)
		}
	}
	if portsGiven {
		// The running server of this instance holds its current ports, so
		// those are not checked for binding.
		own := map[int]bool{}
		if active && cfg.BindIP == old.BindIP {
			own[old.Ports.Game], own[old.Ports.Query] = true, true
		}
		ports, err := m.allocPortsLocked(cfg.BindIP, cfg.Ports, name, own)
		if err != nil {
			return View{}, false, err
		}
		cfg.Ports = ports
	}
	if err := m.checkLine(&old, secrets, cfg, secrets); err != nil {
		return View{}, false, err
	}
	if toFile {
		// First the files and the reason, then the setting: if ESM stops
		// in between, the instance is still hidden from the read role, and
		// nothing from before the change is left to show afterwards.
		if err := m.setAsideOutput(name); err != nil {
			return View{}, false, fault.Wrap(fault.Conflict, "busy", err, "cannot set aside the server output of instance %s", name)
		}
		// The reason so far may repeat what the server or a supervisor's
		// tool said.
		in.mu.Lock()
		in.status.Reason = outputSetAside
		m.emitLocked(in)
		in.mu.Unlock()
	}
	cfg.Updated = m.now()
	// The revision file first, then the settings; the instance shows both at
	// once, below. When the settings cannot be written, the instance goes on
	// with the revision it had, as its settings do, and the file may be
	// ahead of it: only a caller's condition can fail for that.
	if err := m.storeRevision(name, revision+1); err != nil {
		return View{}, false, err
	}
	// The Weave Data settings, when they change, before the settings: when
	// instance.json then cannot be written, the ones before are put back,
	// so that neither file holds a change the instance does not show.
	weaveChanged := cfg.Weave != old.Weave
	if weaveChanged {
		if err := m.storeWeave(name, cfg.Weave); err != nil {
			return View{}, false, err
		}
	}
	if err := m.st.WriteJSON(instFile(name), cfg, 0o600); err != nil {
		if weaveChanged {
			if rerr := m.storeWeave(name, old.Weave); rerr != nil {
				m.log.Warn("cannot put back the Weave Data settings of an instance after a failed change", "instance", name, "err", rerr)
			}
		}
		return View{}, false, err
	}
	in.mu.Lock()
	in.cfg = cfg
	in.revision = revision + 1
	in.nextRestart, in.nextBackup = time.Time{}, time.Time{}
	if toCommandLine {
		in.hiddenGen++
	}
	if active {
		in.status.RestartRequired = true
	}
	if active || toFile || toCommandLine {
		m.emitLocked(in)
	}
	in.mu.Unlock()
	if toCommandLine {
		m.warnUnsafe(name)
	}
	return m.view(in), active, nil
}

// Delete removes a stopped instance. Its backups are kept unless
// purgeBackups is set.
//
// The Steam game server account ESM made for the instance, if any, is
// deleted first (see SteamToken). When that fails, the instance is still
// deleted here, and the result says that the account was not deleted and
// which it is, so that it is never left behind unsaid.
func (m *Manager) Delete(ctx context.Context, name string, purgeBackups bool) (DeleteResult, error) {
	in, err := m.get(name)
	if err != nil {
		return DeleteResult{}, err
	}
	if err := m.lockLive(in); err != nil {
		return DeleteResult{}, err
	}
	defer in.op.Unlock()
	in.mu.Lock()
	state := in.status.State
	in.mu.Unlock()
	if pr, err := m.sup.Status(name); state.active() || (err == nil && pr.Running) {
		return DeleteResult{}, fault.New(fault.Conflict, "instance_running", "instance %s is running; stop it first", name)
	}
	res := DeleteResult{Deleted: name}
	switch acct, err := m.readSteamAccount(name); {
	case err != nil:
		// The record of its account cannot be read: the instance is still
		// deleted, and the result says that an account may be left in Steam
		// and that ESM does not know which.
		m.log.Warn("the Steam game server account file of a deleted instance cannot be read; an account may be left in Steam",
			"instance", name, "err", err)
		res.SteamAccount = &SteamAccountDeletion{Error: "the record of its Steam game server account cannot be read, so it is not known " +
			"which account it had: look for one with the memo esm:" + name + " in Steam's list of game server accounts"}
	case acct != nil:
		res.SteamAccount = m.deleteSteamAccount(context.WithoutCancel(ctx), name, acct.SteamID)
	}
	if err := m.removeLocal(in, "deleted"); err != nil {
		return DeleteResult{}, err
	}
	if purgeBackups {
		if err := m.st.RemoveAll(backupsDir + "/" + name); err != nil {
			return DeleteResult{}, err
		}
	}
	m.log.Info("instance deleted", "instance", name, "purge_backups", purgeBackups)
	return res, nil
}

// removeLocal removes the instance in from this box: its record and its
// folder. It publishes the state deleted with reason. in.op must be held,
// and the server not run.
func (m *Manager) removeLocal(in *rt, reason string) error {
	name := in.name
	m.mu.Lock()
	if m.insts[name] == in {
		delete(m.insts, name)
	}
	m.mu.Unlock()
	in.mu.Lock()
	in.gen++
	if in.restartTimer != nil {
		in.restartTimer.Stop()
		in.restartTimer = nil
	}
	in.deleted = true
	st := in.status
	hidden := in.cfg.OutputHidden()
	in.mu.Unlock()
	if err := m.st.RemoveAll(instDir(name)); err != nil {
		return err
	}
	st.State, st.Reason, st.Since, st.PID = Deleted, reason, m.now(), 0
	m.publishState(name, st, hidden)
	return nil
}

// usedPortsLocked maps the ports of every other instance to its name.
func (m *Manager) usedPortsLocked(except string) map[int]string {
	used := map[int]string{}
	for name, in := range m.insts {
		if name == except {
			continue
		}
		in.mu.Lock()
		used[in.cfg.Ports.Game] = name
		used[in.cfg.Ports.Query] = name
		in.mu.Unlock()
	}
	return used
}

// allocPortsLocked fills in zero ports from the ranges and checks every
// port: not used by another instance and, unless it is in own, bindable now
// (UDP and TCP) on bindIP. m.mu must be held.
func (m *Manager) allocPortsLocked(bindIP string, want Ports, except string, own map[int]bool) (Ports, error) {
	used := m.usedPortsLocked(except)
	check := func(p int) error {
		if p < 1 || p > 65535 {
			return invalid("ports", "%d is not a port number", p)
		}
		if other, ok := used[p]; ok {
			return fault.New(fault.Conflict, "port_in_use", "port %d is used by instance %s", p, other)
		}
		if own[p] {
			return nil
		}
		if err := netbind.PortFree(bindIP, p); err != nil {
			return fault.New(fault.Conflict, "port_in_use", "port %d is busy on this box: %v", p, err)
		}
		return nil
	}
	first := func(r config.PortRange, not int) (int, error) {
		for p := r.Lo; p <= r.Hi; p++ {
			if p != not && check(p) == nil {
				return p, nil
			}
		}
		return 0, fault.New(fault.Conflict, "no_free_ports", "no free port in %s", r)
	}
	switch {
	case want.Game != 0 && want.Query != 0:
		if want.Game == want.Query {
			return Ports{}, invalid("ports", "game and query port must differ")
		}
		if err := check(want.Game); err != nil {
			return Ports{}, err
		}
		if err := check(want.Query); err != nil {
			return Ports{}, err
		}
		return want, nil
	case want.Game != 0:
		if err := check(want.Game); err != nil {
			return Ports{}, err
		}
		q, err := first(m.query, want.Game)
		return Ports{Game: want.Game, Query: q}, err
	case want.Query != 0:
		if err := check(want.Query); err != nil {
			return Ports{}, err
		}
		g, err := first(m.games, want.Query)
		return Ports{Game: g, Query: want.Query}, err
	}
	for i := 0; ; i++ {
		g, q := m.games.Lo+i, m.query.Lo+i
		if !m.games.Contains(g) || !m.query.Contains(q) {
			break
		}
		if check(g) == nil && check(q) == nil {
			return Ports{Game: g, Query: q}, nil
		}
	}
	return Ports{}, fault.New(fault.Conflict, "no_free_ports",
		"no free game/query port pair in %s and %s", m.games, m.query)
}

// checkPortsBindable re-checks an instance's ports right before a start.
func checkPortsBindable(in Instance) error {
	for _, p := range []int{in.Ports.Game, in.Ports.Query} {
		if err := netbind.PortFree(in.BindIP, p); err != nil {
			return fault.New(fault.Conflict, "port_in_use", "port %d is busy on this box: %v", p, err)
		}
	}
	return nil
}

// readSecrets loads secrets.json (empty when missing).
func (m *Manager) readSecrets(name string) (Secrets, error) {
	var s Secrets
	err := m.st.ReadJSON(secretsFile(name), &s)
	if errors.Is(err, fs.ErrNotExist) {
		return Secrets{}, nil
	}
	return s, err
}

func (m *Manager) secretFlags(name string) SecretFlags {
	s, _ := m.readSecrets(name)
	return s.flags()
}

// SetSecrets changes the server and admin passwords and the announcements,
// problem report and Steam login tokens. They are used from the next
// start; restartRequired says the instance is running.
func (m *Manager) SetSecrets(name string, req SecretsRequest) (flags SecretFlags, restartRequired bool, err error) {
	flags, _, restartRequired, err = m.SetSecretsIf(name, req, Condition{})
	return flags, restartRequired, err
}

// SetSecretsIf is SetSecrets that is made only when the instance meets cond
// (see PatchIf). A change of secrets is a stored change of the instance,
// which adds 1 to its revision: the revision is stored before the secrets
// file, so a failure in between can only make a caller's condition fail
// without a change, never let one pass after a change, and the instance
// shows the new revision only once the secrets file is written (a view
// reads that file after the revision, so it finds it as new as the
// revision, or newer). It returns the revision the change made.
func (m *Manager) SetSecretsIf(name string, req SecretsRequest, cond Condition) (flags SecretFlags, revision int64, restartRequired bool, err error) {
	in, err := m.get(name)
	if err != nil {
		return SecretFlags{}, 0, false, err
	}
	if err := req.check(); err != nil {
		return SecretFlags{}, 0, false, err
	}
	if err := m.lockLive(in); err != nil {
		return SecretFlags{}, 0, false, err
	}
	defer in.op.Unlock()
	in.mu.Lock()
	revision = in.revision
	in.mu.Unlock()
	if err := cond.check(name, revision); err != nil {
		return SecretFlags{}, 0, false, err
	}
	return m.setSecretsLocked(in, req)
}

// setSecretsLocked makes the change of SetSecretsIf, without a condition.
// in.op must be held and req checked.
func (m *Manager) setSecretsLocked(in *rt, req SecretsRequest) (flags SecretFlags, revision int64, restartRequired bool, err error) {
	name := in.name
	in.mu.Lock()
	cfg := in.cfg.clone()
	revision = in.revision
	in.mu.Unlock()
	s, err := m.readSecrets(name)
	if err != nil {
		return SecretFlags{}, 0, false, err
	}
	before := s
	s.change(req)
	// With command-line delivery a new secret is a value on the command
	// line like any other. One stored before is passed as it is, and named
	// in the warning unsafe_stored_settings.
	if field, why, bad := req.given().commandLineProblem(); cfg.OutputHidden() && bad {
		return SecretFlags{}, 0, false, fault.New(fault.Invalid, "unsafe_argument",
			"%s: cannot go on the server command line, where this instance passes its secrets (secret_delivery %q): it %s",
			field, gameserver.DeliveryCommandLine, why)
	}
	if err := checkPasswordsInSettings(cfg, s); err != nil {
		return SecretFlags{}, 0, false, err
	}
	if err := m.checkLine(&cfg, before, cfg, s); err != nil {
		return SecretFlags{}, 0, false, err
	}
	if err := m.storeRevision(name, revision+1); err != nil {
		return SecretFlags{}, 0, false, err
	}
	if err := m.st.WriteJSON(secretsFile(name), s, 0o600); err != nil {
		return SecretFlags{}, 0, false, err
	}
	revision++
	in.mu.Lock()
	in.revision = revision
	// A running server keeps the passwords it was started with; the new
	// ones reach it with its next start.
	in.current = s.forServer().Values()
	in.setFilterLocked()
	active := in.status.State.active()
	if active {
		in.status.RestartRequired = true
		m.emitLocked(in)
	}
	in.mu.Unlock()
	return m.secretFlags(name), revision, active, nil
}

// loadRevision reads the revision of the instance name from its revision
// file. A file that is not there is revision 1: the instance was made, or
// last changed, by a release without revisions, or has not been changed
// since it was made. One that cannot be read or is not a revision (ESM
// never writes one: it replaces the file whole) is revision 1 too, with a
// warning in the log.
func (m *Manager) loadRevision(name string) int64 {
	b, err := m.st.ReadFile(revisionFile(name))
	if errors.Is(err, fs.ErrNotExist) {
		return 1
	}
	if err != nil {
		m.log.Warn("cannot read the revision of an instance; taking it as 1", "instance", name, "err", err)
		return 1
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || n < 1 {
		m.log.Warn("the revision file of an instance does not hold a revision; taking it as 1", "instance", name)
		return 1
	}
	return n
}

// storeRevision writes the revision file of the instance name, a decimal
// number and a line break, in place of the one there, whole or not at all
// (store.WriteFile replaces it atomically). A change calls it before the file
// it is stored in (instance.json, secrets.json) is written, so a failure in
// between can only leave a revision no change was made for, which makes a
// caller's condition fail without a change, and never a change that no
// revision stands for. It does not change what the instance shows
// (rt.revision): the change does that, under in.mu, in the same step as it
// shows what the revision stands for (for secrets, once secrets.json is
// written), so that no view shows a revision before its change. Releases from
// before revisions read only the files they know in an instance's folder
// (instance.json, secrets.json and what is under run, data and logs), so the
// extra file does not matter to them.
func (m *Manager) storeRevision(name string, rev int64) error {
	return m.st.WriteFile(revisionFile(name), []byte(strconv.FormatInt(rev, 10)+"\n"), 0o600)
}

// Cluster groups instance names by their cluster field.
type Cluster struct {
	Name      string   `json:"name"`
	Instances []string `json:"instances"`
	// WeaveData are the instances of the cluster with Weave Data on, and
	// ShareTribes those of them with shared tribes on as well (see
	// weave.go). The game needs shared tribes the same on every server of
	// a cluster.
	WeaveData   []string `json:"weave_data"`
	ShareTribes []string `json:"share_tribes"`
}

// Clusters lists the clusters named by instances, sorted by name.
func (m *Manager) Clusters() []Cluster {
	byName := map[string]*Cluster{}
	for _, in := range m.all() {
		in.mu.Lock()
		c, w := in.cfg.Cluster, in.cfg.Weave
		in.mu.Unlock()
		if c == "" {
			continue
		}
		cl := byName[c]
		if cl == nil {
			cl = &Cluster{Name: c, Instances: []string{}, WeaveData: []string{}, ShareTribes: []string{}}
			byName[c] = cl
		}
		cl.Instances = append(cl.Instances, in.name)
		if w.WeaveData {
			cl.WeaveData = append(cl.WeaveData, in.name)
			if w.ShareTribes {
				cl.ShareTribes = append(cl.ShareTribes, in.name)
			}
		}
	}
	out := []Cluster{}
	for _, cl := range byName {
		out = append(out, *cl)
	}
	slices.SortFunc(out, func(a, b Cluster) int {
		if a.Name < b.Name {
			return -1
		}
		return 1
	})
	return out
}

// BuildUsers maps each build version to the instances that use it, as
// their current build, one of their kept previous builds, the build an
// unproven automatic update would go back to, or a build an update under
// way may still need (the one it began on and the one it goes to).
func (m *Manager) BuildUsers() map[string][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildUsersLocked()
}

func (m *Manager) buildUsersLocked() map[string][]string {
	out := map[string][]string{}
	keep := m.cfg.KeepPreviousBuilds
	for name, in := range m.insts {
		in.mu.Lock()
		refs := append([]string{in.cfg.Build}, in.cfg.PreviousBuilds[:min(keep, len(in.cfg.PreviousBuilds))]...)
		if in.unverified.from != "" {
			refs = append(refs, in.unverified.from)
		}
		refs = append(refs, in.updating...)
		in.mu.Unlock()
		for _, v := range refs {
			if !slices.Contains(out[v], name) {
				out[v] = append(out[v], name)
			}
		}
	}
	for v := range out {
		slices.Sort(out[v])
	}
	return out
}

// DeleteBuild removes a build no instance uses.
func (m *Manager) DeleteBuild(version string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if users := m.buildUsersLocked()[version]; len(users) > 0 {
		return fault.New(fault.Conflict, "build_in_use", "build %s is used by %v", version, users)
	}
	return m.builds.Remove(version)
}

// PruneBuilds removes every build that no instance uses (see BuildUsers).
func (m *Manager) PruneBuilds() ([]string, error) {
	return m.pruneBuilds(func(string) bool { return true })
}

// RemoveUnusedBuilds removes those of versions that no instance uses (see
// BuildUsers) and returns the ones it removed. Other builds are left alone.
func (m *Manager) RemoveUnusedBuilds(versions []string) ([]string, error) {
	return m.pruneBuilds(func(v string) bool { return slices.Contains(versions, v) })
}

// pruneBuilds removes every build that may go and that no instance uses.
func (m *Manager) pruneBuilds(mayGo func(version string) bool) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	users := m.buildUsersLocked()
	return m.builds.Prune(func(v string) bool { return len(users[v]) > 0 || !mayGo(v) })
}

// holdBuilds counts the instance's current build and build to as in use
// until release is called: an update under way switches to the one and may
// go back to the other, whatever keep_previous_builds keeps. It takes m.mu
// like a prune does, so a prune either ended before or keeps both. in.op
// must be held.
func (m *Manager) holdBuilds(in *rt, to string) (release func()) {
	m.mu.Lock()
	in.mu.Lock()
	in.updating = []string{in.cfg.Build, to}
	in.mu.Unlock()
	m.mu.Unlock()
	return func() {
		in.mu.Lock()
		in.updating = nil
		in.mu.Unlock()
	}
}

// setBuild switches the instance to build b with the given previous
// builds (trimmed to keep_previous_builds) and saves it.
func (m *Manager) setBuild(in *rt, b string, prev []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	in.mu.Lock()
	defer in.mu.Unlock()
	cfg := in.cfg.clone()
	cfg.Build = b
	cfg.PreviousBuilds = slices.DeleteFunc(slices.Clone(prev), func(v string) bool { return v == b })
	cfg.PreviousBuilds = slices.Compact(cfg.PreviousBuilds)
	if len(cfg.PreviousBuilds) > m.cfg.KeepPreviousBuilds {
		cfg.PreviousBuilds = cfg.PreviousBuilds[:m.cfg.KeepPreviousBuilds]
	}
	cfg.Updated = m.now()
	cfg.normalize()
	// in.mu is held throughout, so nothing shows the revision without the
	// build, or the build without the revision.
	if err := m.storeRevision(in.name, in.revision+1); err != nil {
		return err
	}
	if err := m.st.WriteJSON(instFile(in.name), cfg, 0o600); err != nil {
		return err
	}
	in.cfg = cfg
	in.revision++
	return nil
}
