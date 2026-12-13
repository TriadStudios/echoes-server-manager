package e2e

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/events"
	"github.com/TriadStudios/echoes-server-manager/internal/gameserver"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
	"github.com/TriadStudios/echoes-server-manager/internal/service"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// sentinelSteamKey is the Steam Web API key of the official server tests.
// No answer, log, audit entry, event, CLI output or file of ESM's but the
// key's own may ever hold it, nor a login token Steam made.
const sentinelSteamKey = "E2ESENTINELKEY0123456789abcdefAB"

// refusedSteamKey is a key Steam refuses in the tests: it is not kept, and
// must not be repeated anywhere either.
const refusedSteamKey = "WRONGKEY0123456789"

// seen collects everything ESM showed during a test, to look for secrets in.
type seen struct {
	mu   sync.Mutex
	text []string
}

func (s *seen) add(what, text string) {
	s.mu.Lock()
	s.text = append(s.text, what+": "+text)
	s.mu.Unlock()
}

func (s *seen) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.text, "\n")
}

// officialESM is an ESM whose Steam Web API is the stand-in s.
func officialESM(t *testing.T, s *testkit.SteamWeb) *harness {
	t.Helper()
	return newESMTuned(t, "process", func(o *service.Options) {
		o.SteamWebAPI, o.SteamWebHTTP = s.URL, s.Client
	}, func(cfg map[string]any) { cfg["steam_app_id"] = "3694520" })
}

// noSteamSecretIn fails the test when text holds the key or a login token
// the stand-in made.
func noSteamSecretIn(t *testing.T, s *testkit.SteamWeb, what, text string) {
	t.Helper()
	if strings.Contains(text, sentinelSteamKey) {
		t.Errorf("%s holds the Steam Web API key", what)
	}
	if strings.Contains(text, refusedSteamKey) {
		t.Errorf("%s holds the Steam Web API key Steam refused", what)
	}
	for _, tok := range s.Tokens() {
		if strings.Contains(text, tok) {
			t.Errorf("%s holds a Steam login token", what)
		}
	}
}

// scanRoot fails the test when a file under the ESM root holds the key or a
// token, except the files that keep them (keep, slash paths relative to the
// root, matched by suffix).
func scanRoot(t *testing.T, h *harness, s *testkit.SteamWeb, keep ...string) {
	t.Helper()
	read := 0
	defer func() {
		if read < 5 {
			t.Errorf("the scan of the root read %d files", read)
		}
	}()
	filepath.WalkDir(h.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(h.root, p)
		rel = filepath.ToSlash(rel)
		for _, k := range keep {
			if strings.HasSuffix(rel, k) {
				return nil
			}
		}
		b, err := os.ReadFile(p)
		if err == nil {
			read++
			noSteamSecretIn(t, s, "the file "+rel, string(b))
		}
		return nil
	})
}

// Official servers, end to end, as a website's panel runs them with a site
// token: the admin sets the Steam Web API key (checked with Steam, never
// shown), an official instance gets a Steam game server account of its own
// whose login token its server logs on with, the panel replaces the token,
// and deletes the instance; when Steam does not delete the account then,
// the answer and the audit log say so, with its Steam id. The CLI does the
// same with create --official, steam-token and delete. The key and every
// token stay out of every answer, the service log, the audit log, the
// events, the CLI's output, every file but their own, and every URL.
func TestOfficialServersWithSteam(t *testing.T) {
	t.Parallel()
	s := testkit.NewSteamWeb(t, sentinelSteamKey, 3694520)
	h := officialESM(t, s)
	site := h.token("site")
	h.install(testkit.BuildOptions{Version: "1.0"})
	var shown seen
	stream := h.openEvents("", h.admin, "")
	var got []events.Event
	var gotMu sync.Mutex
	go func() {
		for e := range stream.events {
			<-stream.names
			gotMu.Lock()
			got = append(got, e)
			gotMu.Unlock()
		}
	}()
	// call makes a call as token (for who, with a site token) and keeps the
	// answer.
	call := func(token, who, method, path string, body any, out any) int {
		t.Helper()
		req := newRequest(t, method, h.base+path, body)
		req.Header.Set("Authorization", "Bearer "+token)
		if who != "" {
			req.Header.Set(api.ActingUserHeader, who)
		}
		var raw json.RawMessage
		st := h.send(h.http, req, &raw)
		shown.add(method+" "+path, string(raw))
		if out != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
		}
		return st
	}
	var eb api.ErrorBody
	cli := func(stdin string, args ...string) (int, string) {
		t.Helper()
		code, out, errOut := h.runCLIIn(stdin, args...)
		shown.add("esm "+strings.Join(args, " "), out+errOut)
		return code, out + errOut
	}

	// No key yet: nothing official is made, and Steam is not called.
	if code, out := cli("", "steam-api-key", "status"); code != 0 || !strings.Contains(out, "no Steam Web API key is set") {
		t.Fatalf("status: %d %s", code, out)
	}
	if st := call(site, "jane", "POST", "/api/v1/instances", map[string]any{"name": "alpha", "official": true}, &eb); st != http.StatusConflict ||
		eb.Error.Code != steamweb.CodeKeyNotSet {
		t.Fatalf("official without a key: %d %+v", st, eb)
	}
	if st := call(site, "jane", "PUT", "/api/v1/steam-api-key", api.SteamAPIKeyRequest{Key: sentinelSteamKey}, &eb); st != http.StatusForbidden {
		t.Fatalf("the site role set the key: %d", st)
	}
	if len(s.Requests()) != 0 {
		t.Fatalf("Steam was called %d times", len(s.Requests()))
	}

	// A key Steam refuses is not kept; the right one is, and is never shown.
	if code, out := cli(refusedSteamKey+"\n", "steam-api-key", "set"); code == 0 || !strings.Contains(out, "Steam refused the Steam Web API key") {
		t.Fatalf("a wrong key: %d %s", code, out)
	}
	if code, out := cli(sentinelSteamKey+"\n", "steam-api-key", "set"); code != 0 || !strings.Contains(out, "Steam took the key") {
		t.Fatalf("set: %d %s", code, out)
	}
	var ks steamweb.KeyStatus
	if st := call(h.admin, "", "GET", "/api/v1/steam-api-key", nil, &ks); st != http.StatusOK || !ks.Set || ks.CheckedAt.IsZero() || ks.AppID != "3694520" {
		t.Fatalf("key status: %d %+v", st, ks)
	}
	if fi, err := os.Stat(filepath.Join(h.root, "secrets", "steam-web-api.json")); err != nil || (fi.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows") {
		t.Fatalf("the key file: %v", err)
	}

	// An official instance. A server the site role makes binds all
	// interfaces, which a test binary may not, so the admin makes it here;
	// the site role's own create of an official one is seen to get as far
	// as the build, past the role check, its limits and the key.
	if st := call(site, "jane", "POST", "/api/v1/instances", map[string]any{"name": "alpha", "official": true, "build": "9.9"}, &eb); st != http.StatusUnprocessableEntity ||
		eb.Error.Code != "no_build" {
		t.Fatalf("the site's official create: %d %+v", st, eb)
	}
	var iv api.InstanceChange
	if st := call(h.admin, "", "POST", "/api/v1/instances", map[string]any{"name": "alpha", "official": true, "bind_ip": "127.0.0.1",
		"rules": fastRules(nil), "cluster": "pve-main"}, &iv); st != http.StatusCreated {
		t.Fatalf("create official: %d", st)
	}
	accts := s.Accounts()
	if len(accts) != 1 || iv.SteamAccount == nil || iv.SteamAccount.SteamID != accts[0].SteamID || !iv.Secrets.SteamLoginTokenSet || iv.Revision != 2 ||
		accts[0].AppID != 3694520 || !strings.HasPrefix(accts[0].Memo, "esm:alpha") {
		t.Fatalf("official: %+v, accounts %+v", iv.View, accts)
	}
	alphaID := accts[0].SteamID
	var st instances.Status
	if call(site, "joe", "GET", "/api/v1/instances/alpha/status", nil, &st); st.SteamID != alphaID || !st.SteamLoginTokenSet {
		t.Fatalf("status: %+v", st)
	}
	// Its server gets the token in its secrets file, and the cluster.
	if code := call(site, "jane", "POST", "/api/v1/instances/alpha/start?wait=true", struct{}{}, &st); code != http.StatusOK || st.State != instances.Running ||
		st.SteamID != alphaID || !st.SteamLoginTokenSet {
		t.Fatalf("start: %d %+v", code, st)
	}
	secretsFile := filepath.Join(h.instDir("alpha"), "run", gameserver.SecretsFileName)
	if b, err := os.ReadFile(secretsFile); err != nil || !strings.Contains(string(b), accts[0].LoginToken) {
		t.Fatalf("the server's secrets file does not hold the token: %v", err)
	}
	testkit.Eventually(t, 10*time.Second, func() bool {
		b, _ := os.ReadFile(h.serverLog("alpha"))
		return strings.Contains(string(b), "-ClusterId=pve-main")
	}, "the server was not given its cluster")
	// While it runs, its token is in its secrets and in the file its server
	// reads, and nowhere else: not its logs, state or console.
	scanRoot(t, h, s, "secrets/steam-web-api.json", "instances/alpha/secrets.json", "instances/alpha/run/server-secrets.json")

	// The panel replaces the token; it may not set one itself.
	var tr instances.SteamTokenResult
	if code := call(site, "jane", "POST", "/api/v1/instances/alpha/steam-token", api.SteamTokenRequest{}, &tr); code != http.StatusOK ||
		tr.Action != "replaced" || !tr.RestartRequired || tr.SteamAccount == nil || tr.SteamAccount.SteamID != alphaID {
		t.Fatalf("replace: %d %+v", code, tr)
	}
	if a, _ := s.Account(alphaID); a.LoginToken == accts[0].LoginToken {
		t.Fatal("Steam did not replace the token")
	}
	if code := call(site, "jane", "PUT", "/api/v1/instances/alpha/secrets", map[string]any{"steam_login_token": "PANELTOKEN0123456"}, &eb); code != http.StatusForbidden ||
		eb.Error.Code != api.CodeSecretAdminOnly {
		t.Fatalf("the site set the token: %d %+v", code, eb)
	}
	if code := call(site, "jane", "POST", "/api/v1/instances/alpha/stop", struct{}{}, nil); code != http.StatusOK {
		t.Fatalf("stop: %d", code)
	}

	// Deleted while Steam is down: the instance goes, the account stays,
	// and the answer and the audit log say which.
	if code := call(site, "jane", "DELETE", "/api/v1/instances/alpha", map[string]any{"purge_backups": true}, &eb); code != http.StatusForbidden ||
		eb.Error.Code != api.CodePurgeBackupsAdminOnly {
		t.Fatalf("purge as the site: %d %+v", code, eb)
	}
	s.Fail("DeleteAccount", http.StatusServiceUnavailable)
	var del api.Deleted
	if code := call(site, "jane", "DELETE", "/api/v1/instances/alpha", struct{}{}, &del); code != http.StatusOK || del.Deleted != "alpha" ||
		del.SteamAccount == nil || del.SteamAccount.Deleted || del.SteamAccount.SteamID != alphaID || !strings.Contains(del.SteamAccount.Error, "503") {
		t.Fatalf("delete with Steam down: %d %+v", code, del.SteamAccount)
	}
	if a, _ := s.Account(alphaID); a.Deleted {
		t.Fatal("the stand-in deleted it")
	}
	var al api.AuditList
	h.must(http.StatusOK, "GET", "/api/v1/audit?limit=1000", nil, &al)
	var noted, deleted bool
	for _, e := range al.Entries {
		if e.Action == "instance.steam_account.delete" && !e.OK && e.Target == "alpha" && strings.Contains(e.Error, alphaID) && e.Actor.ActingUser == "jane" {
			noted = true
		}
		if e.Action == "instance.delete" && e.OK && e.Target == "alpha" && e.Actor.ActingUser == "jane" {
			deleted = true
		}
	}
	if !noted || !deleted {
		t.Fatalf("audit: the delete %v, the account left %v", deleted, noted)
	}
	s.Fail("DeleteAccount", 0)

	// The CLI: create --official, the token's life, and delete.
	code, out := cli("", "create", "beta", "--official", "--bind", "127.0.0.1", "--set", "FakeReadyDelay=100ms")
	if code != 0 || !strings.Contains(out, "Steam game server account ") {
		t.Fatalf("create --official: %d %s", code, out)
	}
	if code, out := cli("", "steam-token", "beta", "create"); code == 0 || !strings.Contains(out, "already has the Steam game server account") {
		t.Fatalf("steam-token create twice: %d %s", code, out)
	}
	if code, out := cli("", "steam-token", "beta", "rotate"); code == 0 || !strings.Contains(out, "create, replace or delete") {
		t.Fatalf("steam-token rotate: %d %s", code, out)
	}
	if code, out := cli("", "steam-api-key", "show"); code == 0 || !strings.Contains(out, "set, clear or status") {
		t.Fatalf("steam-api-key show: %d %s", code, out)
	}
	if code, out := cli("", "steam-token", "beta", "replace"); code != 0 || !strings.Contains(out, "Steam replaced the login token of beta") {
		t.Fatalf("steam-token replace: %d %s", code, out)
	}
	if code, out := cli("", "steam-token", "beta", "delete"); code != 0 || !strings.Contains(out, "deleted the Steam game server account") {
		t.Fatalf("steam-token delete: %d %s", code, out)
	}
	if code, out := cli("", "steam-token", "beta", "create"); code != 0 || !strings.Contains(out, "made the Steam game server account") {
		t.Fatalf("steam-token create: %d %s", code, out)
	}
	if code, out := cli("", "delete", "beta", "--purge-backups"); code != 0 || !strings.Contains(out, "is deleted too") {
		t.Fatalf("delete: %d %s", code, out)
	}
	for _, a := range s.Accounts() {
		if a.SteamID != alphaID && !a.Deleted {
			t.Errorf("an account of beta is left: %+v", a)
		}
	}

	// Nothing ESM showed or wrote holds the key or a token: the key file is
	// the key's only place, and the instances that had tokens are gone. (The
	// key file does hold it, so the scan would find it there.)
	if b, _ := os.ReadFile(filepath.Join(h.root, "secrets", "steam-web-api.json")); !strings.Contains(string(b), sentinelSteamKey) {
		t.Fatal("the key file does not hold the key")
	}
	scanRoot(t, h, s, "secrets/steam-web-api.json")
	if code, out := cli("", "steam-api-key", "clear"); code != 0 || !strings.Contains(out, "no Steam Web API key is set") {
		t.Fatalf("clear: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(h.root, "secrets", "steam-web-api.json")); !os.IsNotExist(err) {
		t.Fatalf("the key file is still there: %v", err)
	}
	time.Sleep(200 * time.Millisecond) // the last events
	stream.cancel()
	gotMu.Lock()
	nEvents := len(got)
	nState := 0
	for _, e := range got {
		b, _ := json.Marshal(e)
		shown.add("event", string(b))
		// The Steam id and token flag are read for an answer, never put in
		// a state event.
		if e.Type == events.TypeState {
			nState++
			if strings.Contains(string(e.Data), "steam") {
				t.Errorf("a state event carries Steam fields: %s", e.Data)
			}
		}
	}
	gotMu.Unlock()
	if nState == 0 {
		t.Error("no state event was seen")
	}
	if len(s.Tokens()) < 5 || nEvents == 0 || !strings.Contains(shown.all(), alphaID) {
		t.Fatalf("the test saw too little: %d tokens, %d events", len(s.Tokens()), nEvents)
	}
	noSteamSecretIn(t, s, "an answer, the CLI's output or an event", shown.all())
	noSteamSecretIn(t, s, "the service log", h.stderr.String())
	scanRoot(t, h, s)
	// GetAccountList is a GET with the key in its header, the rest POSTs
	// with the key in the body, and no URL holds a key.
	var gets, posts int
	for _, r := range s.Requests() {
		if r.Query != "" || strings.Contains(r.Path, sentinelSteamKey) || strings.Contains(r.Path, refusedSteamKey) {
			t.Errorf("a call to Steam: %s %s?%s", r.Method, r.Path, r.Query)
		}
		switch {
		case r.Path == "/IGameServersService/GetAccountList/v1/":
			gets++
			if r.Method != http.MethodGet || r.Headers.Get(steamweb.KeyHeader) == "" || len(r.Form) != 0 {
				t.Errorf("GetAccountList: %s, key header set %v, form %d", r.Method, r.Headers.Get(steamweb.KeyHeader) != "", len(r.Form))
			}
		default:
			posts++
			if r.Method != http.MethodPost || r.Form.Get("key") == "" || r.Headers.Get(steamweb.KeyHeader) != "" {
				t.Errorf("%s: %s, key in the body %v", r.Path, r.Method, r.Form.Get("key") != "")
			}
		}
	}
	if gets != 2 || posts < 6 {
		t.Errorf("%d GETs and %d POSTs to Steam", gets, posts)
	}
	if !strings.Contains(h.stderr.String(), alphaID) {
		t.Error("the service log does not name the account that was left")
	}
}
