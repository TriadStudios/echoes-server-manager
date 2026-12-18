package gameserver

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file is the catalog of the game settings that the server takes on
// its command line and that ESM does not set itself (ESM's own switches
// are the ones in reserved). An instance keeps them in its rules, each
// passed as -Key=Value. A rule that is not set is not passed, and the
// server uses its own default. Keys outside the catalog stay allowed as
// plain rules, for settings of server builds newer than this catalog.
//
// What the catalog says about a setting (its name, type, range and default)
// is what the server builds of the game accept as this is written. The
// server clamps a number outside its range and ignores a value it cannot
// read; ESM refuses both, so a setting does what it shows.

// Groups of game settings.
const (
	GroupAccess  = "access"
	GroupWorld   = "world"
	GroupChat    = "chat"
	GroupReports = "reports"
	GroupCluster = "cluster"
)

// Types of game settings.
const (
	TypeBool   = "bool"   // True or False (also true, yes, no, 1 and 0, in any case)
	TypeInt    = "int"    // a whole number
	TypeFloat  = "float"  // a decimal number like 0.25
	TypeString = "string" // text
	TypeEnum   = "enum"   // one of Choices
	TypeList   = "list"   // items separated by commas
	TypeDate   = "date"   // YYYY-MM-DD
)

// FormatURL marks a string setting that holds an http or https address.
const FormatURL = "url"

// SettingGroup is a group of game settings.
type SettingGroup struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	// Note is said once for the whole group.
	Note string `json:"note"`
}

// Choice is one allowed value of an enum setting.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// GameSetting is one setting of the catalog.
type GameSetting struct {
	// Key is the switch name exactly as the server reads it.
	Key   string `json:"key"`
	Group string `json:"group"`
	Label string `json:"label"`
	Type  string `json:"type"`
	// Default is what the server uses when the setting is not passed,
	// written as ESM would pass it; "" when that is empty or when the
	// server works it out itself (Help says what it does then).
	Default string `json:"default"`
	// Min and Max bound a number (inclusive); nil is no bound.
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
	// Unit names what a number counts, like "minutes".
	Unit string `json:"unit,omitempty"`
	// Choices are the values of an enum.
	Choices []Choice `json:"choices,omitempty"`
	// MaxLength bounds a string or a list, in bytes.
	MaxLength int    `json:"max_length,omitempty"`
	Format    string `json:"format,omitempty"`
	Help      string `json:"help"`
	// Caution marks a setting that weakens the server's protection; Help
	// says how.
	Caution bool `json:"caution"`
	// Secret marks a value that is never a rule: it is kept with the
	// instance's passwords, set with the secrets call under SecretField
	// and never shown.
	Secret      bool   `json:"secret"`
	SecretField string `json:"secret_field,omitempty"`
}

func num(f float64) *float64 { return &f }

// Rates share one range.
func rate(key, label, help string) GameSetting {
	return GameSetting{Key: key, Group: GroupWorld, Label: label, Type: TypeFloat, Default: "1", Min: num(0.1), Max: num(1000),
		Help: help + " 1 is normal."}
}

func boolSetting(group, key, label, def, help string) GameSetting {
	return GameSetting{Key: key, Group: group, Label: label, Type: TypeBool, Default: def, Help: help}
}

// clusterSwitch is the switch the game reads a key of its [DurinnCluster]
// settings by on its command line: "Cluster" and the key.
func clusterSwitch(key string) string { return "Cluster" + key }

// clusterSeconds is a Weave Data time in whole seconds, from 0 to max.
func clusterSeconds(key, label, def string, max float64, help string) GameSetting {
	return GameSetting{Key: clusterSwitch(key), Group: GroupCluster, Label: label, Type: TypeInt, Default: def, Min: num(0), Max: num(max),
		Unit: "seconds", Help: help}
}

// clusterCount is a Weave Data whole number from min to max.
func clusterCount(key, label, def string, min, max float64, unit, help string) GameSetting {
	return GameSetting{Key: clusterSwitch(key), Group: GroupCluster, Label: label, Type: TypeInt, Default: def, Min: num(min), Max: num(max),
		Unit: unit, Help: help}
}

// clusterOnOff is a Weave Data setting that is on or off, off by default.
// It is an enum of True and False, not a bool: the game reads only True,
// False, 1 and 0 there (in any case), not the yes and no that a bool of
// this catalog takes, and would ignore those with a warning in its log.
func clusterOnOff(key, label, help string) GameSetting {
	return GameSetting{Key: clusterSwitch(key), Group: GroupCluster, Label: label, Type: TypeEnum, Default: "False",
		Choices: []Choice{{"True", "On"}, {"False", "Off"}}, Help: help}
}

// The year of the game's limits for Weave Data times (365 days).
const clusterYear = 365 * 86400

var settingGroups = []SettingGroup{
	{ID: GroupAccess, Title: "Identity and access",
		Note: "Read at every start of the server. The Steam login token is kept with the passwords: it is never shown, and reaches the server the way the passwords do."},
	{ID: GroupWorld, Title: "World rules",
		Note: "The game applies these at every start of the server. A rule left empty uses the game's default and replaces the value saved with the world."},
	{ID: GroupChat, Title: "Chat",
		Note: "Read at every start of the server."},
	{ID: GroupReports, Title: "Announcements and reports",
		Note: "Read at every start of the server. The two tokens are kept with the passwords: they are never shown, and reach the server the way the passwords do."},
	{ID: GroupCluster, Title: "Weave Data (cluster)",
		Note: "Read at every start of the server. They matter only while Weave Data is on for this server (weave_data, with a cluster). Each server of a cluster applies its own values; the game warns in its log when they differ between the servers of one cluster."},
}

var gameSettings = []GameSetting{
	{Key: "MOTD", Group: GroupAccess, Label: "Welcome message", Type: TypeString, MaxLength: 256,
		Help: "Sent in chat to each player who joins. Not set: the game's built-in welcome. A world that has a welcome message of its own keeps using that one."},
	boolSetting(GroupAccess, "LAN", "LAN session", "False",
		"Register the session as a LAN session, for a server on a local network."),
	{Key: "AllowNonSteamClients", Group: GroupAccess, Label: "Players without Steam", Type: TypeBool, Default: "False", Caution: true,
		Help: "Let players join without a Steam identity, for LAN and test setups. Such players cannot be told apart reliably: do not use it together with admin players."},
	{Key: "AdminPlayerIds", Group: GroupAccess, Label: "Admin players", Type: TypeList, MaxLength: 2000,
		Help: "Players who are admins without the admin password: their SteamID64 numbers (or net: ids), separated by commas."},
	{Key: "AdminLoginMaxAttempts", Group: GroupAccess, Label: "Admin login attempts", Type: TypeInt, Default: "5", Min: num(0),
		Help: "Wrong admin passwords a player may try before admin login is locked for them. 0: never locked."},
	{Key: "AdminLoginLockoutSeconds", Group: GroupAccess, Label: "Admin lockout", Type: TypeInt, Default: "60", Min: num(0), Max: num(3600), Unit: "seconds",
		Help: "Length of the first admin login lockout. Each further lockout doubles it, up to one hour. 0: no lockout."},
	{Key: "BossSummonCooldownSeconds", Group: GroupAccess, Label: "Boss summon cooldown", Type: TypeInt, Default: "0", Min: num(0), Unit: "seconds",
		Help: "Wait between two runs of a tribute dungeon, counted from the end of the last run. 0: no wait."},
	{Key: "LastWipe", Group: GroupAccess, Label: "Last wipe", Type: TypeDate,
		Help: "The date the server list shows as the last wipe (UTC, not in the future). Read at every start. Not set: the date the world keeps."},
	{Key: "SteamLoginToken", Group: GroupAccess, Label: "Steam login token", Type: TypeString, Secret: true, SecretField: "steam_login_token",
		Help: "Steam game server login token the server logs on to Steam with, so that it keeps the same Steam id from start to start. One token per server. Not set: the server logs on anonymously and gets a new id at each start."},

	rate("HarvestRate", "Harvest rate", "Multiplies what gathering yields."),
	rate("XPRate", "XP rate", "Multiplies the experience from gathering, taming and creature kills."),
	rate("TamingRate", "Taming rate", "Multiplies the taming progress of each feeding."),
	rate("TamingBiteRate", "Taming bite rate", "How often a creature eats while it is tamed."),
	rate("HatchRate", "Hatch rate", "Speed of egg incubation and gestation."),
	rate("MatureRate", "Mature rate", "Speed at which babies grow up."),
	rate("MatingRate", "Mating rate", "Shortens the wait between matings."),
	rate("CareRate", "Care rate", "How often a baby asks for care."),
	rate("ImprintRate", "Imprint rate", "Multiplies the imprint gained with each care."),
	{Key: "DayLengthMinutes", Group: GroupWorld, Label: "Day length", Type: TypeFloat, Default: "60", Min: num(5), Max: num(240), Unit: "minutes",
		Help: "Length of one day and night in real minutes."},
	boolSetting(GroupWorld, "StructureDecay", "Structure decay", "True",
		"Structures nobody visits decay and are removed in time."),
	{Key: "StructureDecayMultiplier", Group: GroupWorld, Label: "Decay time multiplier", Type: TypeFloat, Default: "1", Min: num(0.1), Max: num(10),
		Help: "Multiplies the time before an unvisited structure decays."},
	boolSetting(GroupWorld, "PvP", "PvP", "False",
		"Players can fight other players and damage their bases. Off: a PvE world."),
	boolSetting(GroupWorld, "PvPStructureDamage", "PvP structure damage", "True",
		"On a PvP world, whether bases can be damaged."),
	boolSetting(GroupWorld, "OfflineRaidProtection", "Offline raid protection", "False",
		"Protect the structures and tames of a tribe while all of its members are offline."),
	{Key: "ORPActivationMinutes", Group: GroupWorld, Label: "Protection delay", Type: TypeFloat, Default: "15", Min: num(0), Max: num(1440), Unit: "minutes",
		Help: "How long a tribe must be offline before its protection starts."},
	{Key: "ORPStructureDamageTaken", Group: GroupWorld, Label: "Protected structure damage", Type: TypeFloat, Default: "0.25", Min: num(0), Max: num(1),
		Help: "Share of damage that protected structures take. 0: none."},
	{Key: "ORPTameDamageTaken", Group: GroupWorld, Label: "Protected tame damage", Type: TypeFloat, Default: "0.25", Min: num(0), Max: num(1),
		Help: "Share of damage that protected tames take. 0: none."},
	{Key: "ORPTurretDamageMultiplier", Group: GroupWorld, Label: "Offline turret damage", Type: TypeFloat, Default: "2", Min: num(0), Max: num(10),
		Help: "Multiplies the damage that the turrets of a protected tribe deal."},
	{Key: "Difficulty", Group: GroupWorld, Label: "Difficulty", Type: TypeEnum, Default: "1",
		Choices: []Choice{{"0", "Easy"}, {"1", "Normal"}, {"2", "Hard"}},
		Help:    "Sets the highest level of wild creatures."},
	{Key: "DeathDropMode", Group: GroupWorld, Label: "Dropped on death", Type: TypeEnum, Default: "Everything",
		Choices: []Choice{{"Everything", "Everything"}, {"InventoryOnly", "Inventory only"}, {"Nothing", "Nothing"}},
		Help:    "What a player drops on death: the inventory and what they wear and hold, the inventory only, or nothing."},

	boolSetting(GroupChat, "ChatLog", "Chat log", "True",
		"Keep a daily log file of all chat on the server."),
	{Key: "ChatFilter", Group: GroupChat, Label: "Chat filter", Type: TypeEnum, Default: "Mask",
		Choices: []Choice{{"Off", "Off"}, {"Mask", "Mask"}, {"Drop", "Drop"}},
		Help:    "What happens to a message with a blocked word: Off delivers it, Mask stars the word out, Drop refuses the message."},
	{Key: "ChatBlockedWords", Group: GroupChat, Label: "Blocked words", Type: TypeList, MaxLength: 2000,
		Help: "Words the chat filter acts on, separated by commas. Whole words, in any case."},

	{Key: "AnnouncementsUrl", Group: GroupReports, Label: "Announcements address", Type: TypeString, Format: FormatURL, MaxLength: 256,
		Help: "Web address the server asks for announcements to show its players. Not set: no announcements are fetched."},
	{Key: "AnnouncementsPollSeconds", Group: GroupReports, Label: "Announcements interval", Type: TypeFloat, Default: "30", Min: num(10), Unit: "seconds",
		Help: "Time between two requests for announcements."},
	{Key: "AnnouncementsToken", Group: GroupReports, Label: "Announcements token", Type: TypeString, Secret: true, SecretField: "announcements_token",
		Help: "Token sent with each request for announcements. Not set: the problem report token is sent."},
	{Key: "ProblemReportUrl", Group: GroupReports, Label: "Problem report address", Type: TypeString, Format: FormatURL, MaxLength: 256,
		Help: "Web address problem reports are uploaded to. Not set: reports stay on the server."},
	{Key: "ProblemReportToken", Group: GroupReports, Label: "Problem report token", Type: TypeString, Secret: true, SecretField: "problem_report_token",
		Help: "Token sent with each problem report."},

	// Weave Data (EchoesOfDurinn#375, the game's CLUSTER-TRANSFER.md
	// section 3): each is read as -Cluster<Key>= with the game's limits
	// (DurinnClusterConfig.cpp). The switches that turn Weave Data on, name
	// its folder and share tribes are ESM's own (reserved), set from the
	// instance's weave_data and share_tribes, never as rules.
	clusterSeconds("ItemUploadExpirySeconds", "Item upload expiry", "86400", 10*clusterYear,
		"How long an uploaded item can be downloaded before it expires. An expired upload is moved aside, not deleted (see Expired uploads kept). 0: never."),
	clusterSeconds("TameUploadExpirySeconds", "Tame upload expiry", "86400", 10*clusterYear,
		"How long an uploaded tame can be downloaded before it expires. 0: never."),
	clusterSeconds("CharacterUploadExpirySeconds", "Character upload expiry", "0", 10*clusterYear,
		"How long an uploaded character can be downloaded before it expires. 0: never."),
	clusterSeconds("TameReuploadCooldownSeconds", "Tame upload cooldown", "0", clusterYear,
		"Wait before a tame that arrived on this server can be uploaded again. 0: no wait."),
	clusterCount("MaxUploadedItems", "Most uploaded items", "50", 0, 10000, "stacks",
		"Item stacks a player may hold in Weave Data at once."),
	clusterCount("MaxUploadedTames", "Most uploaded tames", "20", 0, 1000, "tames",
		"Tames a player may hold in Weave Data at once."),
	clusterOnOff("PreventUploadItems", "No item uploads", "Players cannot upload items from this server."),
	clusterOnOff("PreventUploadTames", "No tame uploads", "Players cannot upload tames from this server."),
	clusterOnOff("PreventUploadCharacters", "No character uploads", "Players cannot upload their characters from this server, so they cannot travel from it."),
	clusterOnOff("PreventDownloadItems", "No item downloads", "Players cannot download items to this server."),
	clusterOnOff("PreventDownloadTames", "No tame downloads", "Players cannot download tames to this server."),
	clusterOnOff("PreventDownloadCharacters", "No character downloads", "Characters cannot arrive on this server from the cluster."),
	clusterOnOff("NoDownloads", "No downloads", "Nothing can be downloaded to this server: no items, tames or characters."),
	clusterCount("ExpiredKeepDays", "Expired uploads kept", "30", 1, 3650, "days",
		"Days an expired upload is kept aside, where an admin can give it back with the game's admin command Durinn.Cluster restore, before it is deleted."),
	clusterCount("ArchiveKeepDays", "Finished downloads kept", "30", 1, 3650, "days",
		"Days a finished download is kept in the cluster's archive, for support and for looking into duplicates."),
	clusterCount("CharacterHistory", "Character history", "5", 0, 100, "versions",
		"Earlier versions of each character that are kept when it is overwritten or uploaded, which an admin can restore. 0: none."),
	clusterSeconds("UploadCombatLockoutSeconds", "Upload combat lockout", "0", 86400,
		"Time after a player was hurt during which they cannot upload, so they cannot flee a fight through a gate. 0: off."),
	{Key: clusterSwitch("UploadSaveMinGapSeconds"), Group: GroupCluster, Label: "Upload save gap", Type: TypeFloat, Default: "5", Min: num(0), Max: num(600),
		Unit: "seconds", Help: "Shortest time between two world saves that the server starts to make uploads safe; a longer gap only delays downloads on other servers."},
	clusterSeconds("UploadHoldSeconds", "Upload hold", "0", 7*86400,
		"How long an item or tame must have been held before it can be uploaded (see Upload hold applies to). 0: off."),
	{Key: clusterSwitch("UploadHoldScope"), Group: GroupCluster, Label: "Upload hold applies to", Type: TypeEnum, Default: "Foreign",
		Choices: []Choice{{"Foreign", "What came from someone else"}, {"All", "Everything"}},
		Help:    "What the upload hold delays: only what came from someone else (a trade, a pickup, a claimed tame), or everything that entered the inventory."},
	{Key: clusterSwitch("AcceptUploadsFrom"), Group: GroupCluster, Label: "Accept uploads from", Type: TypeList, Default: "*", MaxLength: 2000,
		Help: "The server keys (GUIDs, separated by commas) of the servers whose uploads this server lets players download, or * for every server of the cluster."},
}

// GameSettingGroups returns the groups of the catalog, in the order they
// are shown.
func GameSettingGroups() []SettingGroup { return slices.Clone(settingGroups) }

// GameSettings returns the catalog, by group in the order they are shown.
func GameSettings() []GameSetting { return slices.Clone(gameSettings) }

// LookupGameSetting returns the setting named exactly key.
func LookupGameSetting(key string) (GameSetting, bool) {
	for _, s := range gameSettings {
		if s.Key == key {
			return s, true
		}
	}
	return GameSetting{}, false
}

// FoldGameSetting returns the setting named key without regard to the case
// of ASCII letters: the server finds its switches that way, so "motd" is
// the setting MOTD. No other letter stands for an ASCII one.
func FoldGameSetting(key string) (GameSetting, bool) {
	for _, s := range gameSettings {
		if SameSwitch(s.Key, key) {
			return s, true
		}
	}
	return GameSetting{}, false
}

var (
	intRe   = regexp.MustCompile(`^-?[0-9]{1,10}$`)
	floatRe = regexp.MustCompile(`^-?(?:[0-9]{1,10}(?:\.[0-9]{1,9})?|\.[0-9]{1,9})$`)
	dateRe  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// boolWords are the bool values the server reads, in lower case. The
// server compares them, and the values of an enum, without regard to the
// case of ASCII letters only (SameSwitch): a letter that Unicode folds onto
// an ASCII one, like the long s, makes another word to it.
var boolWords = []string{"true", "false", "yes", "no", "1", "0"}

// Check reports whether value is a value of s that the server reads as
// given. now is the time it is checked at (a date may not be in the
// future). Besides its type and range, the value as ESM passes it follows
// the rules for every value on the command line (CheckValue). The error
// names the setting and what it allows; it repeats no value.
func (s GameSetting) Check(value string, now time.Time) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf(s.Key+" "+format, args...)
	}
	if s.Secret {
		return bad("is a secret: it is set with the instance's secrets (%s), never as a rule", s.SecretField)
	}
	if hasControlChar(value) {
		return bad("may not hold control characters")
	}
	// The server reads an empty value as the argument after it. Not set
	// is the way to the server's default.
	if value == "" || (s.Type == TypeList && ListValue(value) == "") {
		return bad("needs a value; to use the server's default, leave the setting out (not set)")
	}
	switch s.Type {
	case TypeBool:
		if !slices.ContainsFunc(boolWords, func(w string) bool { return SameSwitch(w, value) }) {
			return bad("must be True or False")
		}
	case TypeInt:
		n, err := strconv.ParseInt(value, 10, 32)
		if !intRe.MatchString(value) || err != nil || !s.inRange(float64(n)) {
			return bad("must be a whole number %s", s.rangeWords())
		}
	case TypeFloat:
		f, err := strconv.ParseFloat(value, 64)
		if !floatRe.MatchString(value) || err != nil || !s.inRange(f) {
			return bad("must be a number %s", s.rangeWords())
		}
	case TypeEnum:
		var values []string
		for _, c := range s.Choices {
			values = append(values, c.Value)
		}
		if !slices.ContainsFunc(values, func(c string) bool { return SameSwitch(c, value) }) {
			return bad("must be %s", orList(values))
		}
	case TypeDate:
		d, err := time.Parse(time.DateOnly, value)
		if !dateRe.MatchString(value) || err != nil || d.Year() < 2000 {
			return bad("must be a date like 2026-01-31 (YYYY-MM-DD), from 2000 on")
		}
		if y, m, dd := now.UTC().Date(); d.After(time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)) {
			return bad("may not be in the future (the server ignores such a date)")
		}
	case TypeList:
		if len(value) > s.MaxLength {
			return bad("must be at most %d characters", s.MaxLength)
		}
		// The list is passed with ", " between its items, quoted whole when
		// it has two or more; an item that could not stand alone as a value
		// is refused all the same. Only plain spaces may stand around an
		// item: any other white space counts as part of it.
		for _, item := range strings.Split(value, ",") {
			item = strings.Trim(item, " ")
			if strings.ContainsFunc(item, EngineSpace) || strings.ContainsAny(item, `"=)`) {
				return bad(`items are separated by commas and may not hold white space, "=", ")" or a double quote`)
			}
		}
	case TypeString:
		if len(value) > s.MaxLength {
			return bad("must be at most %d characters", s.MaxLength)
		}
		if s.Format == FormatURL {
			u, err := url.Parse(value)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsFunc(value, EngineSpace) {
				return bad("must be an http or https address like https://example.com/path")
			}
			// A base address: the server adds its own path and query to the
			// announcements address.
			if strings.ContainsAny(value, "?#") {
				return bad("must be a base address, without a query (?) or a fragment (#)")
			}
		}
	default:
		return bad("has an unknown type %q", s.Type)
	}
	if why, unsafe := CheckValue(switchValue(s.Key, value)); unsafe {
		return bad("%s", why)
	}
	return nil
}

func (s GameSetting) inRange(f float64) bool {
	return (s.Min == nil || f >= *s.Min) && (s.Max == nil || f <= *s.Max)
}

// rangeWords says the range of a number.
func (s GameSetting) rangeWords() string {
	f := func(p *float64) string { return strconv.FormatFloat(*p, 'f', -1, 64) }
	switch {
	case s.Min != nil && s.Max != nil:
		return "from " + f(s.Min) + " to " + f(s.Max)
	case s.Min != nil:
		return "of at least " + f(s.Min)
	case s.Max != nil:
		return "of at most " + f(s.Max)
	}
	return ""
}

// orList writes values as "a, b or c".
func orList(values []string) string {
	if len(values) < 2 {
		return strings.Join(values, "")
	}
	return strings.Join(values[:len(values)-1], ", ") + " or " + values[len(values)-1]
}

func hasControlChar(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ListValue writes a list as ESM passes it: the items without the white
// space around them, empty items left out, joined by ", ". The server ends
// a value without white space at its first comma, and reads a value with
// white space whole, so a list of two or more items reaches it whole this
// way.
func ListValue(value string) string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return strings.Join(items, ", ")
}

// switchValue is the value of the rule key as it goes onto the command
// line: a list setting of the catalog as ListValue writes it, anything
// else as it is.
func switchValue(key, value string) string {
	if s, ok := LookupGameSetting(key); ok && s.Type == TypeList {
		return ListValue(value)
	}
	return value
}
