package instances

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// officialKey is the Steam Web API key of these tests: nothing ESM writes
// may hold it.
const officialKey = "OFFICIALKEY0123456789abcdefABCDEF"

const officialApp = 3694520

// officialRig is a rig whose manager makes Steam game server accounts at
// the stand-in s, with steam_app_id set and, when withKey, the key set.
func officialRig(t *testing.T, withKey bool) (*rig, *testkit.SteamWeb, *steamweb.Manager) {
	t.Helper()
	s := testkit.NewSteamWeb(t, officialKey, officialApp)
	var web *steamweb.Manager
	r := newRigWith(t, func(c *config.Config) { c.SteamAppID = "3694520" }, func(st *store.Store, cfg *config.Config) SteamAccounts {
		c, err := steamweb.NewClient(s.URL, s.Client)
		if err != nil {
			t.Fatal(err)
		}
		web = steamweb.New(steamweb.Options{Store: st, Config: cfg, API: c})
		return web
	})
	if withKey {
		if _, err := web.SetKey(context.Background(), officialKey); err != nil {
			t.Fatal(err)
		}
	}
	r.install(testkit.BuildOptions{Version: "1.0"})
	return r, s, web
}

func officialRequest(name string) CreateRequest {
	return CreateRequest{Name: name, Official: true, Settings: Settings{BindIP: ptr("127.0.0.1"), Rules: fastRules(nil)}}
}

// noSteamSecrets fails the test when text holds the key or a login token
// the stand-in made.
func noSteamSecrets(t *testing.T, s *testkit.SteamWeb, what, text string) {
	t.Helper()
	if strings.Contains(text, officialKey) {
		t.Fatalf("%s holds the Steam Web API key", what)
	}
	for _, tok := range s.Tokens() {
		if strings.Contains(text, tok) {
			t.Fatalf("%s holds a Steam login token", what)
		}
	}
}

func (r *rig) storedToken(name string) string {
	r.t.Helper()
	sec, err := r.m.readSecrets(name)
	if err != nil {
		r.t.Fatal(err)
	}
	return sec.SteamLoginToken
}

// An official instance gets a Steam game server account of its own when it
// is made: its login token is the instance's steam_login_token, which its
// server gets in its secrets file, and its Steam id is shown (in the view
// and its status), never the token. Steam replaces the token on request,
// and the account is deleted with the token or with the instance.
func TestOfficialInstance(t *testing.T) {
	r, s, _ := officialRig(t, true)
	ctx := context.Background()

	v, err := r.m.Create(officialRequest("alpha"))
	if err != nil {
		t.Fatal(err)
	}
	accts := s.Accounts()
	if len(accts) != 1 || v.SteamAccount == nil || v.SteamAccount.SteamID != accts[0].SteamID || v.SteamAccount.CreatedAt.IsZero() {
		t.Fatalf("view %+v, accounts %+v", v.SteamAccount, accts)
	}
	a := accts[0]
	host, _ := os.Hostname()
	if a.AppID != officialApp || !strings.HasPrefix(a.Memo, "esm:alpha") || (host != "" && !strings.Contains(a.Memo, "@")) {
		t.Fatalf("account %+v", a)
	}
	if !v.Secrets.SteamLoginTokenSet || v.Status.SteamID != a.SteamID || !v.Status.SteamLoginTokenSet || v.Revision != 2 {
		t.Fatalf("secrets %+v, status %+v, revision %d", v.Secrets, v.Status, v.Revision)
	}
	if got := r.storedToken("alpha"); got != a.LoginToken {
		t.Fatalf("the stored token is not the account's")
	}
	b, _ := json.Marshal(v)
	noSteamSecrets(t, s, "the view", string(b))
	// The status a call answers (start, stop, ...) says it too, read when
	// it is asked for; the stored state (state.json, events) never does.
	if st, _ := r.m.Status("alpha"); st.SteamID != a.SteamID || !st.SteamLoginTokenSet {
		t.Fatalf("status: %+v", st)
	}
	if b, err := r.st.ReadFile(stateFile("alpha")); err != nil || strings.Contains(string(b), "steam") {
		t.Fatalf("state.json: %s %v", b, err)
	}

	// Its server logs on with the token.
	if st, err := r.m.Start(ctx, "alpha", true); err != nil || st.SteamID != a.SteamID || !st.SteamLoginTokenSet {
		t.Fatalf("start: %+v %v", st, err)
	}
	if b, err := r.st.ReadFile(stateFile("alpha")); err != nil || strings.Contains(string(b), "steam") {
		t.Fatalf("state.json of the running server: %s %v", b, err)
	}
	if sec, ok := r.runSecrets("alpha"); !ok || sec.SteamLoginToken != a.LoginToken {
		t.Fatalf("the server's secrets file holds no or another Steam login token")
	}

	// Steam replaces the token: the old one is gone, the new one stored,
	// and the running server gets it at its next start.
	if _, err := r.m.SteamToken(ctx, "alpha", SteamTokenCreate); fault.CodeOf(err) != "steam_account_exists" {
		t.Fatalf("create where there is an account: %v", err)
	}
	res, err := r.m.SteamToken(ctx, "alpha", SteamTokenAny)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := s.Account(a.SteamID)
	if res.Action != "replaced" || res.SteamAccount.SteamID != a.SteamID || res.SteamAccount.TokenResetAt.IsZero() || !res.RestartRequired ||
		res.Revision != 3 || now.LoginToken == a.LoginToken || r.storedToken("alpha") != now.LoginToken {
		t.Fatalf("replace: %+v", res)
	}
	if _, err := r.m.SteamToken(ctx, "alpha", SteamTokenReplace); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SteamToken(ctx, "alpha", "renew"); fault.KindOf(err) != fault.Invalid {
		t.Fatalf("a bad mode: %v", err)
	}
	if _, err := r.m.Stop(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}

	// An instance that is not official gets an account on request, and
	// loses it with its token.
	r.create("beta", nil)
	if _, err := r.m.SteamToken(ctx, "beta", SteamTokenReplace); fault.CodeOf(err) != "no_steam_account" {
		t.Fatalf("replace without an account: %v", err)
	}
	res, err = r.m.SteamToken(ctx, "beta", SteamTokenCreate)
	if err != nil || res.Action != "created" || res.SteamAccount == nil || !res.Secrets.SteamLoginTokenSet {
		t.Fatalf("create: %+v %v", res, err)
	}
	betaID := res.SteamAccount.SteamID
	// Steam does not delete it: nothing changes, and it can be tried again.
	s.Fail("DeleteAccount", http.StatusBadGateway)
	if _, err := r.m.DeleteSteamToken(ctx, "beta"); fault.CodeOf(err) != steamweb.CodeFailed {
		t.Fatalf("delete with Steam down: %v", err)
	}
	if v, _ := r.m.Get("beta"); v.SteamAccount == nil || !v.Secrets.SteamLoginTokenSet {
		t.Fatalf("a failed delete changed the instance: %+v", v.SteamAccount)
	}
	s.Fail("DeleteAccount", 0)
	res, err = r.m.DeleteSteamToken(ctx, "beta")
	if err != nil || res.Action != "deleted" || res.DeletedSteamID != betaID || res.SteamAccount != nil || res.Secrets.SteamLoginTokenSet {
		t.Fatalf("delete: %+v %v", res, err)
	}
	if acct, _ := s.Account(betaID); !acct.Deleted {
		t.Fatal("Steam did not delete the account")
	}
	if v, _ := r.m.Get("beta"); v.SteamAccount != nil || v.Secrets.SteamLoginTokenSet || v.Status.SteamID != "" || r.st.Exists(steamAccountFile("beta")) {
		t.Fatalf("after delete: %+v %+v", v.SteamAccount, v.Secrets)
	}
	if _, err := r.m.DeleteSteamToken(ctx, "beta"); fault.CodeOf(err) != "no_steam_token" {
		t.Fatalf("delete twice: %v", err)
	}
	// A token set by hand, with no account ESM made, is only cleared.
	calls := len(s.Requests())
	if _, _, err := r.m.SetSecrets("beta", SecretsRequest{SteamLoginToken: ptr("HANDSETTOKEN0123")}); err != nil {
		t.Fatal(err)
	}
	if res, err := r.m.DeleteSteamToken(ctx, "beta"); err != nil || res.Action != "cleared" || res.Secrets.SteamLoginTokenSet || len(s.Requests()) != calls {
		t.Fatalf("clear a token set by hand: %+v %v (%d calls)", res, err, len(s.Requests())-calls)
	}

	// The instance is deleted although Steam does not delete its account,
	// and the result says so, with the account.
	s.Fail("DeleteAccount", http.StatusServiceUnavailable)
	del, err := r.m.Delete(ctx, "alpha", false)
	if err != nil || del.SteamAccount == nil || del.SteamAccount.Deleted || del.SteamAccount.SteamID != a.SteamID ||
		!strings.Contains(del.SteamAccount.Error, "HTTP 503") {
		t.Fatalf("delete with Steam down: %+v %v", del.SteamAccount, err)
	}
	if _, err := r.m.Get("alpha"); !fault.Is(err, fault.NotFound) || r.st.Exists(instDir("alpha")) {
		t.Fatalf("alpha is still there: %v", err)
	}
	if acct, _ := s.Account(a.SteamID); acct.Deleted {
		t.Fatal("the stand-in deleted the account")
	}
	s.Fail("DeleteAccount", 0)
	g, err := r.m.Create(officialRequest("gamma"))
	if err != nil {
		t.Fatal(err)
	}
	del, err = r.m.Delete(ctx, "gamma", true)
	if err != nil || del.SteamAccount == nil || !del.SteamAccount.Deleted || del.SteamAccount.Error != "" {
		t.Fatalf("delete: %+v %v", del.SteamAccount, err)
	}
	if acct, _ := s.Account(g.SteamAccount.SteamID); !acct.Deleted {
		t.Fatal("Steam did not delete gamma's account")
	}
	// An instance without one says nothing of Steam.
	if del, err := r.m.Delete(ctx, "beta", true); err != nil || del.SteamAccount != nil {
		t.Fatalf("delete beta: %+v %v", del, err)
	}

	// A record of the account that cannot be read does not stop the
	// delete: the instance goes, and the result says that an account may be
	// left in Steam, not knowing which.
	if _, err := r.m.Create(officialRequest("delta")); err != nil {
		t.Fatal(err)
	}
	if err := r.st.WriteFile(steamAccountFile("delta"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	del, err = r.m.Delete(ctx, "delta", false)
	if err != nil || del.SteamAccount == nil || del.SteamAccount.Deleted || del.SteamAccount.SteamID != "" ||
		!strings.Contains(del.SteamAccount.Error, "esm:delta") {
		t.Fatalf("delete with an unreadable account record: %+v %v", del.SteamAccount, err)
	}
	if _, err := r.m.Get("delta"); !fault.Is(err, fault.NotFound) || r.st.Exists(instDir("delta")) {
		t.Fatalf("delta is still there: %v", err)
	}

	noSteamSecrets(t, s, "the manager's log", r.log.String())
	for _, req := range s.Requests() {
		if req.Query != "" || strings.Contains(req.Path, officialKey) {
			t.Fatalf("the key went in a URL: %+v", req)
		}
	}
}

// An official instance is made only when an account can be: without a key
// or an app id nothing is made and Steam is not called; when Steam does not
// make the account the instance is removed again; and when the account
// cannot be stored it is deleted again (and when that fails, the error
// names it, so it is not left behind unsaid).
func TestOfficialCreateRollsBack(t *testing.T) {
	r, s, web := officialRig(t, false)
	if _, err := r.m.Create(officialRequest("alpha")); fault.CodeOf(err) != steamweb.CodeKeyNotSet || fault.KindOf(err) != fault.Conflict {
		t.Fatalf("no key: %v", err)
	}
	if _, err := web.SetKey(context.Background(), officialKey); err != nil {
		t.Fatal(err)
	}
	r.cfg.SteamAppID = ""
	if _, err := r.m.Create(officialRequest("alpha")); fault.CodeOf(err) != steamweb.CodeAppIDNotSet {
		t.Fatalf("no app id: %v", err)
	}
	r.cfg.SteamAppID = "3694520"
	if len(s.Requests()) != 1 { // the key's check
		t.Fatalf("Steam was called %d times", len(s.Requests()))
	}
	gone := func(name string) {
		t.Helper()
		if _, err := r.m.Get(name); !fault.Is(err, fault.NotFound) || r.st.Exists(instDir(name)) {
			t.Fatalf("%s is still there: %v", name, err)
		}
	}
	gone("alpha")

	s.Fail("CreateAccount", http.StatusInternalServerError)
	if _, err := r.m.Create(officialRequest("alpha")); fault.CodeOf(err) != steamweb.CodeFailed {
		t.Fatalf("Steam down: %v", err)
	}
	gone("alpha")
	s.Fail("CreateAccount", 0)

	// The token cannot be stored: a folder stands where the secrets file
	// goes.
	s.OnCreate(func() {
		os.Mkdir(filepath.Join(r.st.Path(), "instances", "alpha", "secrets.json"), 0o700)
	})
	_, err := r.m.Create(officialRequest("alpha"))
	if fault.CodeOf(err) != "steam_account_not_stored" || !strings.Contains(err.Error(), "deleted again") {
		t.Fatalf("store failure: %v", err)
	}
	gone("alpha")
	accts := s.Accounts()
	if len(accts) != 1 || !accts[0].Deleted {
		t.Fatalf("the account was not deleted again: %+v", accts)
	}

	// And Steam does not delete it either: the error names it.
	s.Fail("DeleteAccount", http.StatusBadGateway)
	_, err = r.m.Create(officialRequest("alpha"))
	accts = s.Accounts()
	if len(accts) != 2 || accts[1].Deleted || fault.CodeOf(err) != "steam_account_not_stored" ||
		!strings.Contains(err.Error(), accts[1].SteamID) || !strings.Contains(err.Error(), "deleting it failed too") {
		t.Fatalf("store and delete failure: %v (%+v)", err, accts)
	}
	gone("alpha")
	s.OnCreate(nil)
	s.Fail("DeleteAccount", 0)

	// Then it works, and the name is free again.
	v, err := r.m.Create(officialRequest("alpha"))
	if err != nil || v.SteamAccount == nil {
		t.Fatalf("%+v %v", v.SteamAccount, err)
	}
	noSteamSecrets(t, s, "the manager's log", r.log.String())
	if err != nil {
		t.Fatal(err)
	}
}
