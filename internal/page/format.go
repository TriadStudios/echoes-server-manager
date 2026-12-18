package page

import (
	"fmt"
	"html/template"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
	"github.com/TriadStudios/echoes-server-manager/internal/sysinfo"
)

// funcs are the helpers the templates use. They only format what the API
// returned, and the rules of the game server adapter the page states.
var funcs = template.FuncMap{
	"size":     sizeOf,
	"sizep":    sizeOfPtr,
	"when":     when,
	"iso":      func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"since":    since,
	"ago":      ago,
	"until":    until,
	"state":    stateWord,
	"warning":  func(code string, stored []string) string { return sentence(instances.WarningWords(code, stored)) },
	"why":      backupWhy,
	"whytone":  backupTone,
	"updstate": updateStatus,
	"noevery":  func(d config.Duration) bool { return d.D() <= 0 },
	"players":  playersOf,
	"memory":   memoryOf,
	"memstep":  memoryStep,
	"unknown":  unknownWhy,
	"has":      func(list []string, s string) bool { return contains(list, s) },
	"join":     strings.Join,
	"ints":     joinInts,
	"every":    everyWords,
	"choices":  backupChoices,
	"yesno":    func(b bool) string { return map[bool]string{true: "yes", false: "no"}[b] },
	"delivery": deliveryWords,
	"active":   func(s instances.State) bool { return s == instances.Running || s == instances.Starting },
	"idle": func(s instances.State) bool {
		return s == instances.Stopped || s == instances.Crashed || s == instances.Failed
	},
	"check": checkWord,
	// searched are the names the server's engine searches its command line
	// for as plain text, which no value on it may hold.
	"searched": func() string { return strings.Join(gameserver.SearchedNames(), ", ") },
	"times":    func(list []string) string { return strings.Join(list, ", ") },
	"notempty": func(s []string) bool { return len(s) > 0 },
	"plural":   plural,
	"loopback": func(listen string) bool {
		host, _, err := config.SplitListen(listen)
		return err == nil && config.IsLoopback(host)
	},
	// hint and helpmore split a setting's help: its first sentence is
	// shown under the field, the rest when the reader asks for more.
	"hint": func(help string) string { first, _ := splitHelp(help); return first },
	// shareTribesWarning is what shared tribes can do to a server's tribes,
	// as the API says it.
	"shareTribesWarning": func() string { return gameserver.ShareTribesWarning },
	"helpmore":           func(help string) string { _, rest := splitHelp(help); return rest },
}

// splitHelp splits a help text after its first sentence: first is that
// sentence, rest what follows ("" when the help is one sentence).
func splitHelp(help string) (first, rest string) {
	if i := strings.Index(help, ". "); i >= 0 {
		return help[:i+1], strings.TrimSpace(help[i+2:])
	}
	return help, ""
}

// sentence starts s with a capital letter and ends it with a period.
func sentence(s string) string {
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

// plural is "1 server" or "2 servers".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// sizeOf writes a byte count in binary units, like "6.1 GiB".
func sizeOf(n int64) string {
	if n < 0 {
		return "-" + sizeOf(-n)
	}
	const unit = 1024
	if n < unit {
		return strconv.FormatInt(n, 10) + " B"
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	v := float64(n) / float64(div)
	f := "%.1f %ciB"
	if v >= 100 {
		f = "%.0f %ciB"
	}
	return fmt.Sprintf(f, v, "KMGTP"[exp])
}

func sizeOfPtr(n *int64) string {
	if n == nil {
		return "unknown"
	}
	return sizeOf(*n)
}

// step is part of whole as a bar length in steps of 5 percent (0 to 100).
func step(part, whole int64) int {
	if whole <= 0 || part <= 0 {
		return 0
	}
	if part >= whole {
		return 100
	}
	return int((part*100/whole + 2) / 5 * 5)
}

// when writes a time in UTC; the script shows it in the reader's own time.
func when(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// since is how long ago t was, roughly, like "2 d 4 h".
func since(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return span(time.Since(t))
}

// ago is since with its unit sentence: "2 h 5 min ago".
func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return since(t) + " ago"
}

// until is how long it is to t, like "in 4 h 12 min", or "due now" when t
// has come.
func until(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Until(t)
	if d <= 0 {
		return "due now"
	}
	return "in " + span(d)
}

// span says how long d is, roughly: "less than a minute", "12 min",
// "4 h 12 min", "2 d 4 h".
func span(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "less than a minute"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + " min"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d d %d h", int(d.Hours())/24, int(d.Hours())%24)
}

func stateWord(s instances.State) string {
	if s == "" {
		return "Unknown"
	}
	return strings.ToUpper(string(s[:1])) + string(s[1:])
}

// backupWhy names the reason of a backup in a word or two.
func backupWhy(reason string) string {
	switch reason {
	case instances.ReasonManual:
		return "Manual"
	case instances.ReasonScheduled:
		return "Scheduled"
	case instances.ReasonPreUpdate:
		return "Before update"
	case instances.ReasonPreRestore:
		return "Before restore"
	}
	return reason
}

// backupTone is the colour of a backup's reason tag (the tones of a pill).
func backupTone(reason string) string {
	switch reason {
	case instances.ReasonManual:
		return "ok"
	case instances.ReasonPreUpdate:
		return "avail"
	case instances.ReasonPreRestore:
		return "info"
	}
	return "muted"
}

// playersOf is "players / max", with "?" when the count is not known.
func playersOf(v instances.View) string {
	n := "?"
	if v.Live.Players != nil {
		n = strconv.Itoa(*v.Live.Players)
	}
	return n + " / " + strconv.Itoa(v.MaxPlayers)
}

// memoryOf is the server's memory against its ceiling.
func memoryOf(v instances.View) string {
	ceiling, _ := instances.ParseMemory(v.Limits.MemoryMax)
	used := "unknown"
	if v.Live.MemoryBytes != nil {
		used = sizeOf(*v.Live.MemoryBytes)
	}
	if ceiling > 0 {
		return used + " / " + sizeOf(ceiling)
	}
	if v.Live.MemoryBytes == nil {
		return used
	}
	return used + ", no ceiling"
}

func memoryStep(v instances.View) int {
	ceiling, _ := instances.ParseMemory(v.Limits.MemoryMax)
	if v.Live.MemoryBytes == nil || ceiling <= 0 {
		return 0
	}
	return step(*v.Live.MemoryBytes, ceiling)
}

// unknownWhy is the reason the API gave for an unknown value.
func unknownWhy(list []sysinfo.Unknown, field string) string {
	for _, u := range list {
		if u.Field == field {
			return u.Reason
		}
	}
	return "not reported"
}

func joinInts(list []int) string {
	s := make([]string, len(list))
	for i, n := range list {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// everyWords says a backup interval in words.
func everyWords(d config.Duration) string {
	t := d.D()
	switch {
	case t <= 0:
		return "never"
	case t%time.Hour == 0:
		if t == time.Hour {
			return "every hour"
		}
		return "every " + strconv.Itoa(int(t/time.Hour)) + " hours"
	case t%time.Minute == 0:
		return "every " + strconv.Itoa(int(t/time.Minute)) + " minutes"
	}
	return "every " + t.String()
}

type choice struct {
	Value, Label string
	Selected     bool
}

// backupChoices are the backup intervals the policy form offers, with the
// current one selected (added when it is none of the usual ones).
func backupChoices(cur config.Duration) []choice {
	out := []choice{}
	found := false
	for _, c := range []struct {
		d     time.Duration
		label string
	}{{0, "Never"}, {time.Hour, "1 hour"}, {6 * time.Hour, "6 hours"}, {12 * time.Hour, "12 hours"}, {24 * time.Hour, "24 hours"}} {
		sel := cur.D() == c.d
		found = found || sel
		out = append(out, choice{Value: config.Duration(c.d).String(), Label: c.label, Selected: sel})
	}
	if !found {
		out = append(out, choice{Value: cur.String(), Label: strings.TrimPrefix(everyWords(cur), "every ") + " (now)", Selected: true})
	}
	return out
}

func deliveryWords(d string) string {
	if d == "command_line" {
		return "on the server command line (unsafe on a shared box)"
	}
	return "in a private file"
}

// checkWord names a health check result in words.
func checkWord(status string) string {
	switch status {
	case "ok":
		return "OK"
	case "warn":
		return "Check"
	case "fail":
		return "Problem"
	}
	return status
}

var (
	errorRe   = regexp.MustCompile(`(?i)\b(error|fatal|critical)\b`)
	warningRe = regexp.MustCompile(`(?i)\b(warn|warning)\b`)
)

// lineLevel tells a log line that reports an error or a warning by its
// words. The script uses the same rule for new lines.
func lineLevel(line string) string {
	switch {
	case errorRe.MatchString(line):
		return "error"
	case warningRe.MatchString(line):
		return "warning"
	}
	return ""
}
