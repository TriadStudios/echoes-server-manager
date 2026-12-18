package page

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/doctor"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
)

// --- dashboard and server list ---

type dashData struct {
	Servers  []instances.View
	Running  int
	Players  int
	Unknown  int // running servers whose player count is not known
	Budget   []budgetRow
	Activity []audit.Entry
}

// budgetRow is one bar of the box budget.
type budgetRow struct {
	Label, Value, Note string
	Known              bool
	Step               int // the bar's length in steps of 5 percent
}

func (p *Page) dashboard(v *view) {
	v.Title, v.Nav, v.Screen = "Dashboard", "dashboard", "dashboard"
	var list api.InstanceList
	if err := v.c.get("/api/v1/instances", &list); err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	d := dashData{Servers: list.Instances, Budget: budget(v.Box, list.Instances)}
	for _, s := range list.Instances {
		if s.Status.State != instances.Running {
			continue
		}
		d.Running++
		if s.Live.Players != nil {
			d.Players += *s.Live.Players
		} else {
			d.Unknown++
		}
	}
	v.Events = "types=state"
	if v.Admin() {
		var al api.AuditList
		if err := v.c.get("/api/v1/audit?limit=8", &al); err == nil {
			d.Activity = al.Entries
			slices.Reverse(d.Activity) // newest first
		}
		v.Events = "types=state,audit"
	}
	v.Data = d
	p.render(v, "dashboard", http.StatusOK)
}

// budget makes the box budget bars from the box facts and the instances.
func budget(b api.Box, list []instances.View) []budgetRow {
	u := b.Usage
	var ceilings int64
	n := 0
	for _, s := range list {
		if m, err := instances.ParseMemory(s.Limits.MemoryMax); err == nil && m > 0 {
			ceilings += m
			n++
		}
	}
	mem := budgetRow{Label: "Memory"}
	switch {
	case u.MemoryTotalBytes != nil && *u.MemoryTotalBytes > 0:
		used := *u.MemoryTotalBytes - *u.MemoryAvailableBytes
		mem.Known, mem.Step = true, step(used, *u.MemoryTotalBytes)
		mem.Value = sizeOf(used) + " / " + sizeOf(*u.MemoryTotalBytes)
		mem.Note = "In use on the whole box. "
		if n == 0 {
			mem.Note += "No server has a memory ceiling."
		} else {
			mem.Note += "Memory ceilings of servers: " + sizeOf(ceilings) + " in all (" + plural(n, "server") + ")."
			if !b.LimitsEnforced {
				mem.Note += " Not enforced in " + b.Supervisor + " mode."
			}
		}
	default:
		mem.Value, mem.Note = "unknown", unknownWhy(u.Unknown, "memory_total_bytes")
	}
	cpu := budgetRow{Label: "CPU", Value: strconv.Itoa(u.CPUCount) + " CPUs"}
	if u.Load1 != nil {
		cpu.Known = true
		cpu.Value = "load " + strconv.FormatFloat(*u.Load1, 'f', 2, 64) + " on " + strconv.Itoa(u.CPUCount) + " CPUs"
		cpu.Step = step(int64(*u.Load1*1000), int64(u.CPUCount)*1000)
		cpu.Note = "Load average over the last minute."
	} else {
		cpu.Note = "Load unknown: " + unknownWhy(u.Unknown, "load_1m") + "."
	}
	disk := budgetRow{Label: "Disk"}
	if u.DiskTotalBytes != nil && *u.DiskTotalBytes > 0 {
		used := *u.DiskTotalBytes - *u.DiskFreeBytes
		disk.Known, disk.Step = true, step(used, *u.DiskTotalBytes)
		disk.Value = sizeOf(used) + " / " + sizeOf(*u.DiskTotalBytes)
		disk.Note = sizeOf(*u.DiskFreeBytes) + " free where the root folder is (builds, worlds, backups)."
	} else {
		disk.Value, disk.Note = "unknown", unknownWhy(u.Unknown, "disk_total_bytes")
	}
	return []budgetRow{mem, cpu, disk}
}

func (p *Page) servers(v *view) {
	v.Title, v.Nav, v.Screen, v.Events = "Servers", "servers", "servers", "types=state"
	var list api.InstanceList
	if err := v.c.get("/api/v1/instances", &list); err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	v.Data = list.Instances
	p.render(v, "servers", http.StatusOK)
}

// --- one server ---

// serverData is what every server screen has, plus the screen's own data.
type serverData struct {
	S      instances.View
	Tab    string
	Hidden bool // the caller may not see this server's output
	More   any
}

// server loads the instance named in the path for a server screen.
func (p *Page) server(v *view, tab string) (*serverData, bool) {
	name := v.r.PathValue("name")
	var s instances.View
	if err := v.c.get("/api/v1/instances/"+url.PathEscape(name), &s); err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return nil, false
	}
	title := s.DisplayName
	if title == "" {
		title = s.Name
	}
	v.Title, v.Nav, v.Screen = title, "servers", tab
	d := &serverData{S: s, Tab: tab, Hidden: !v.Operator() && slices.Contains(s.Warnings, instances.WarnSecretsOnCommandLine)}
	v.Data = d
	return d, true
}

// logLines gets the last n lines of a server's output, or why they are not
// shown.
func (v *view) logLines(d *serverData, source string, n int) (lines []logLine, why string) {
	if d.Hidden {
		return nil, instances.HiddenNotice
	}
	var l api.Logs
	err := v.c.get("/api/v1/instances/"+url.PathEscape(d.S.Name)+"/logs?lines="+strconv.Itoa(n)+"&source="+url.QueryEscape(source), &l)
	if err != nil {
		return nil, err.Error()
	}
	for _, t := range l.Lines {
		lines = append(lines, logLine{Text: t, Level: lineLevel(t)})
	}
	return lines, ""
}

type logLine struct {
	Text  string
	Level string // "error", "warning" or ""
}

type overviewData struct {
	Update    updateChoice // the builds the server can update to
	Log       []logLine
	LogWhy    string
	Events    []audit.Entry
	EventsWhy string
}

func (p *Page) overview(v *view) {
	d, ok := p.server(v, "overview")
	if !ok {
		return
	}
	o := overviewData{}
	o.Log, o.LogWhy = v.logLines(d, instances.SourceServer, 20)
	var bl api.BuildList
	if err := v.c.get("/api/v1/builds", &bl); err == nil {
		o.Update = updateChoices(d.S, bl.Builds)
	}
	if v.Admin() {
		var al api.AuditList
		if err := v.c.get("/api/v1/audit?limit=500", &al); err == nil {
			for i := len(al.Entries) - 1; i >= 0 && len(o.Events) < 8; i-- {
				if e := al.Entries[i]; targets(e.Target, d.S.Name) {
					o.Events = append(o.Events, e)
				}
			}
		} else {
			o.EventsWhy = err.Error()
		}
	} else {
		o.EventsWhy = "Earlier events are in the audit log, which needs the admin role. State changes appear here while this page is open."
	}
	d.More = o
	v.Events = "instance=" + url.QueryEscape(d.S.Name) + "&types=state,log"
	p.render(v, "overview", http.StatusOK)
}

// targets reports whether an audit target is about instance name.
func targets(target, name string) bool {
	return target == name || strings.HasPrefix(target, name+"/") || strings.HasPrefix(target, name+" ")
}

type settingsData struct {
	// Groups are the game settings of the catalog, by group.
	Groups []fieldGroup
	// Rules are the rules outside the catalog.
	Rules []rule
}

type rule struct{ Key, Value string }

// fieldGroup is one group of game settings on the settings screen.
type fieldGroup struct {
	gameserver.SettingGroup
	Fields []settingField
}

// settingField is one game setting of the catalog on the settings screen:
// how its field is made and what it holds. A field left empty is a rule
// not set, and the server uses its default.
type settingField struct {
	gameserver.GameSetting
	// Value is the rule's value, "" when it is not set.
	Value string
	// Input is the kind of field: "select", "number", "date", "url",
	// "text" or "secret".
	Input string
	// Options of a select: the default first ("" for not set).
	Options []option
	// Min, Max and Step of a number field ("" for none), and the latest
	// date of a date field.
	Min, Max, Step string
	// Limits says the range of a number in words ("" for none).
	Limits string
	// DefaultText is the default as it is shown ("" for none).
	DefaultText string
	// Bad says why the value set is not one the setting accepts now (a
	// value from before the catalog): it is shown in a text field so that
	// saving keeps it until it is changed.
	Bad string
	// Set says whether a secret is set.
	Set bool
}

type option struct {
	Value, Label string
	Selected     bool
}

// settingFields makes the fields of the catalog for an instance's rules
// and secrets, as they are shown at now.
func settingFields(cat api.GameSettingList, rules map[string]string, secrets instances.SecretFlags, now time.Time) []fieldGroup {
	var out []fieldGroup
	for _, g := range cat.Groups {
		fg := fieldGroup{SettingGroup: g}
		for _, s := range cat.Settings {
			if s.Group == g.ID {
				fg.Fields = append(fg.Fields, newSettingField(s, rules, secrets, now))
			}
		}
		out = append(out, fg)
	}
	return out
}

func newSettingField(s gameserver.GameSetting, rules map[string]string, secrets instances.SecretFlags, now time.Time) settingField {
	f := settingField{GameSetting: s}
	f.Value = rules[s.Key]
	num := func(p *float64) string {
		if p == nil {
			return ""
		}
		return strconv.FormatFloat(*p, 'f', -1, 64)
	}
	if s.Secret {
		f.Input = "secret"
		f.Set = map[string]bool{"announcements_token": secrets.AnnouncementsTokenSet, "problem_report_token": secrets.ProblemReportTokenSet,
			"steam_login_token": secrets.SteamLoginTokenSet}[s.SecretField]
		return f
	}
	if f.Value != "" {
		if err := s.Check(f.Value, now); err != nil {
			f.Bad = err.Error()
		}
	}
	f.DefaultText = s.Default
	switch s.Type {
	case gameserver.TypeBool, gameserver.TypeEnum:
		f.Input = "select"
		choices := s.Choices
		if s.Type == gameserver.TypeBool {
			choices = []gameserver.Choice{{Value: "True", Label: "On"}, {Value: "False", Label: "Off"}}
		}
		def := "not set"
		for _, c := range choices {
			if c.Value == s.Default {
				def = c.Label
				if c.Label != c.Value {
					def += " (" + c.Value + ")"
				}
			}
		}
		f.DefaultText = def
		f.Options = []option{{Value: "", Label: "Game default: " + def, Selected: f.Value == ""}}
		found := f.Value == ""
		for _, c := range choices {
			label := c.Label
			if c.Label != c.Value {
				label += " (" + c.Value + ")"
			}
			f.Options = append(f.Options, option{Value: c.Value, Label: label, Selected: c.Value == f.Value})
			found = found || c.Value == f.Value
		}
		if !found {
			// A value written another way (true for True) or not one of
			// the choices: kept as it is set.
			f.Options = append(f.Options, option{Value: f.Value, Label: f.Value + " (as set)", Selected: true})
		}
	case gameserver.TypeInt, gameserver.TypeFloat:
		f.Input, f.Min, f.Max, f.Step = "number", num(s.Min), num(s.Max), "any"
		if s.Type == gameserver.TypeInt {
			f.Step = "1"
		}
		switch {
		case f.Min != "" && f.Max != "":
			f.Limits = "From " + f.Min + " to " + f.Max
		case f.Min != "":
			f.Limits = "At least " + f.Min
		}
		if s.Unit != "" {
			if f.Limits != "" {
				f.Limits += " " + s.Unit
			}
			f.DefaultText += " " + s.Unit
		}
	case gameserver.TypeDate:
		f.Input, f.Max = "date", now.UTC().Format(time.DateOnly)
	default:
		f.Input = "text"
		if s.Format == gameserver.FormatURL {
			f.Input = "url"
		}
	}
	if f.Bad != "" && f.Input != "select" {
		f.Input = "text"
	}
	return f
}

func (p *Page) settings(v *view) {
	d, ok := p.server(v, "settings")
	if !ok {
		return
	}
	var cat api.GameSettingList
	if err := v.c.get("/api/v1/game-settings", &cat); err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	s := settingsData{Groups: settingFields(cat, d.S.Rules, d.S.Secrets, time.Now())}
	known := map[string]bool{}
	for _, x := range cat.Settings {
		known[x.Key] = true
	}
	for _, k := range slices.Sorted(maps.Keys(d.S.Rules)) {
		if !known[k] {
			s.Rules = append(s.Rules, rule{Key: k, Value: d.S.Rules[k]})
		}
	}
	d.More = s
	v.Events = "instance=" + url.QueryEscape(d.S.Name) + "&types=state"
	p.render(v, "settings", http.StatusOK)
}

type logData struct {
	Source string
	Lines  []logLine
	Why    string
	Shown  int
}

// logScreenLines is how many lines the log screen starts with.
const logScreenLines = 500

func (p *Page) logScreen(v *view) {
	d, ok := p.server(v, "log")
	if !ok {
		return
	}
	src := v.r.URL.Query().Get("source")
	if src != instances.SourceConsole {
		src = instances.SourceServer
	}
	l := logData{Source: src, Shown: logScreenLines}
	l.Lines, l.Why = v.logLines(d, src, logScreenLines)
	d.More = l
	v.Events = "instance=" + url.QueryEscape(d.S.Name) + "&types=state,log"
	p.render(v, "log", http.StatusOK)
}

func (p *Page) players(v *view) {
	if _, ok := p.server(v, "players"); !ok {
		return
	}
	p.render(v, "players", http.StatusOK)
}

func (p *Page) backups(v *view) {
	d, ok := p.server(v, "backups")
	if !ok {
		return
	}
	var bl api.BackupList
	why := ""
	if err := v.c.get("/api/v1/instances/"+url.PathEscape(d.S.Name)+"/backups", &bl); err != nil {
		why = err.Error()
	}
	b := makeBackups(bl.Backups, d.S.Backup.Keep, time.Now(), time.Local)
	b.Why = why
	d.More = b
	v.Events = "instance=" + url.QueryEscape(d.S.Name) + "&types=state"
	p.render(v, "backups", http.StatusOK)
}

func (p *Page) schedule(v *view) {
	d, ok := p.server(v, "schedule")
	if !ok {
		return
	}
	v.Events = "instance=" + url.QueryEscape(d.S.Name) + "&types=state"
	p.render(v, "schedule", http.StatusOK)
}

// --- builds, clusters, box, audit ---

func (p *Page) builds(v *view) {
	v.Title, v.Nav, v.Screen, v.Events = "Builds", "builds", "builds", "types=build"
	var bl api.BuildList
	var il api.InstanceList
	err := v.c.get("/api/v1/builds", &bl)
	if err == nil {
		err = v.c.get("/api/v1/instances", &il)
	}
	if err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	d := buildRows(bl.Builds, il.Instances)
	// The Steam sources, as "esm steam list" reads them. The builds are
	// shown without them when they cannot be read.
	var sl api.SteamList
	if err := v.c.get("/api/v1/steam", &sl); err != nil {
		d.SourcesWhy = err.Error()
	}
	d.Sources = sl.Sources
	v.Data = d
	p.render(v, "builds", http.StatusOK)
}

type clustersData struct {
	Clusters []instances.Cluster
	Names    map[string]string // instance name -> display name
	Alone    []instances.View  // instances in no cluster
	// Weave says, by instance name, what Weave Data it has on: "Weave
	// Data", or "Weave Data, shared tribes"; absent when off.
	Weave map[string]string
	// Newest is the newest snapshot of each cluster's Weave Data folder,
	// by cluster, and KeepDays how long snapshots are kept; SnapshotsWhy
	// says why they could not be read.
	Newest       map[string]instances.ClusterSnapshot
	KeepDays     int
	SnapshotsWhy string
}

func (p *Page) clusters(v *view) {
	v.Title, v.Nav, v.Screen = "Clusters", "clusters", "clusters"
	var cl api.ClusterList
	var il api.InstanceList
	err := v.c.get("/api/v1/clusters", &cl)
	if err == nil {
		err = v.c.get("/api/v1/instances", &il)
	}
	if err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	d := clustersData{Clusters: cl.Clusters, Names: map[string]string{}, Weave: map[string]string{}, Newest: map[string]instances.ClusterSnapshot{}}
	for _, s := range il.Instances {
		d.Names[s.Name] = s.DisplayName
		if s.Cluster == "" {
			d.Alone = append(d.Alone, s)
		}
		if s.WeaveData {
			d.Weave[s.Name] = "Weave Data"
			if s.ShareTribes {
				d.Weave[s.Name] += ", shared tribes"
			}
		}
	}
	// The snapshots, newest first: the first of a cluster is its newest.
	var sl api.ClusterSnapshotList
	if err := v.c.get("/api/v1/cluster-snapshots", &sl); err != nil {
		d.SnapshotsWhy = err.Error()
	}
	d.KeepDays = sl.KeepDays
	for _, sn := range sl.Snapshots {
		if _, ok := d.Newest[sn.Cluster]; !ok {
			d.Newest[sn.Cluster] = sn
		}
	}
	v.Data = d
	p.render(v, "clusters", http.StatusOK)
}

type boxData struct {
	Checked   bool // the health check was asked for and run
	Doctor    doctor.Report
	DoctorWhy string
	Firewall  api.Firewall
	Servers   []instances.View
	GameUsed  []int
	QueryUsed []int
	Ceilings  int64
	Ceilinged int
	Quotas    int
	Tokens    []api.TokenView
}

func (p *Page) box(v *view) {
	v.Title, v.Nav, v.Screen = "Box", "box", "box"
	d := boxData{}
	var il api.InstanceList
	err := v.c.get("/api/v1/instances", &il)
	if err == nil {
		err = v.c.get("/api/v1/box/firewall", &d.Firewall)
	}
	if err != nil {
		p.fail(v.w, v.r, statusOf(err), err.Error())
		return
	}
	// The health check test-binds the free ports of the ranges: it runs
	// only when an admin asks for it, not on every look at the box.
	if v.r.URL.Query().Get("check") == "1" && v.Admin() {
		d.Checked = true
		if err := v.c.get("/api/v1/box/doctor", &d.Doctor); err != nil {
			d.DoctorWhy = err.Error()
		}
	}
	d.Servers = il.Instances
	for _, s := range il.Instances {
		d.GameUsed = append(d.GameUsed, s.Ports.Game)
		d.QueryUsed = append(d.QueryUsed, s.Ports.Query)
		if m, err := instances.ParseMemory(s.Limits.MemoryMax); err == nil && m > 0 {
			d.Ceilings += m
			d.Ceilinged++
		}
		if s.Limits.CPUQuotaPercent > 0 {
			d.Quotas++
		}
	}
	slices.Sort(d.GameUsed)
	slices.Sort(d.QueryUsed)
	if v.Admin() {
		var tl api.TokenList
		if err := v.c.get("/api/v1/tokens", &tl); err == nil {
			d.Tokens = tl.Tokens
		}
	}
	v.Data = d
	p.render(v, "box", http.StatusOK)
}

func (p *Page) audit(v *view) {
	v.Title, v.Nav, v.Screen = "Audit log", "box", "audit"
	var entries []audit.Entry
	if v.Admin() {
		var al api.AuditList
		if err := v.c.get("/api/v1/audit?limit=200", &al); err != nil {
			p.fail(v.w, v.r, statusOf(err), err.Error())
			return
		}
		// Newest first.
		for i := len(al.Entries) - 1; i >= 0; i-- {
			entries = append(entries, al.Entries[i])
		}
	}
	v.Data = entries
	p.render(v, "audit", http.StatusOK)
}

// --- setup and login ---

type setupData struct {
	SetupNeeded bool
	Next        string
}

// setup is the first-run form while no admin exists, and the login form
// after that. A caller who is logged in already goes on.
func (p *Page) setup(w http.ResponseWriter, r *http.Request) {
	v := &view{w: w, r: r, c: client{h: p.api, r: r}, Bare: true, Screen: "setup"}
	next := safeNext(r.URL.Query().Get("next"))
	err := v.c.get("/api/v1/session", &v.Session)
	if err == nil {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if !notLoggedIn(err) {
		p.fail(w, r, statusOf(err), err.Error())
		return
	}
	var st api.SetupStatus
	if err := v.c.get("/api/v1/setup", &st); err != nil {
		p.fail(w, r, statusOf(err), err.Error())
		return
	}
	v.Title = "Log in"
	if st.SetupNeeded {
		v.Title = "Set up this manager"
	}
	v.Data = setupData{SetupNeeded: st.SetupNeeded, Next: next}
	p.render(v, "setup", http.StatusOK)
}
