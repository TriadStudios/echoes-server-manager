package steamweb

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
	"github.com/TriadStudios/echoes-server-manager/internal/testkit"
)

// sentinelKey is a key no output may ever hold.
const sentinelKey = "SENTINELKEY0123456789ABCDEFabcdef"

func client(t *testing.T, s *testkit.SteamWeb) *Client {
	t.Helper()
	c, err := NewClient(s.URL, s.Client)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// noKey fails the test when text holds the key.
func noKey(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, sentinelKey) {
		t.Fatalf("%s holds the Steam Web API key: %q", what, text)
	}
}

// The client makes GetAccountList a GET with the key in the x-webapi-key
// header and no body, and the other calls form-encoded POSTs with the key in
// the body, never in the URL, and reads Steam's answers.
func TestClientCalls(t *testing.T) {
	s := testkit.NewSteamWeb(t, sentinelKey, 3694520)
	c := client(t, s)
	ctx := context.Background()

	id, tok, err := c.CreateAccount(ctx, sentinelKey, 3694520, "esm:alpha")
	if err != nil || !ValidSteamID(id) || !strings.HasPrefix(tok, s.TokenPrefix) {
		t.Fatalf("create: %q %q %v", id, tok, err)
	}
	list, err := c.GetAccountList(ctx, sentinelKey)
	if err != nil || len(list) != 1 || list[0].SteamID != id || list[0].LoginToken != tok || list[0].Memo != "esm:alpha" || list[0].AppID != 3694520 {
		t.Fatalf("list: %+v %v", list, err)
	}
	tok2, err := c.ResetLoginToken(ctx, sentinelKey, id)
	if err != nil || tok2 == tok || !strings.HasPrefix(tok2, s.TokenPrefix) {
		t.Fatalf("reset: %q %v", tok2, err)
	}
	if err := c.DeleteAccount(ctx, sentinelKey, id); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Account(id); !a.Deleted {
		t.Fatalf("not deleted: %+v", a)
	}
	// A missing account: Steam answers 200 with a result other than OK.
	if err := c.DeleteAccount(ctx, sentinelKey, id); fault.CodeOf(err) != CodeFailed || !strings.Contains(err.Error(), "result 9") {
		t.Fatalf("delete twice: %v", err)
	}
	if _, err := c.ResetLoginToken(ctx, sentinelKey, "76561"); fault.CodeOf(err) != CodeFailed {
		t.Fatalf("reset of a missing account: %v", err)
	}
	// Another app: Steam does not make it.
	if _, _, err := c.CreateAccount(ctx, sentinelKey, 480, "esm:beta"); fault.CodeOf(err) != CodeFailed || !strings.Contains(err.Error(), "does not own app 480") {
		t.Fatalf("create for another app: %v", err)
	}
	if _, err := c.ResetLoginToken(ctx, sentinelKey, "12a"); fault.KindOf(err) != fault.Invalid {
		t.Fatalf("a bad Steam id: %v", err)
	}

	reqs := s.Requests()
	if len(reqs) < 5 {
		t.Fatalf("%d requests", len(reqs))
	}
	var gets, posts int
	for _, r := range reqs {
		if r.Query != "" || !strings.HasPrefix(r.Path, "/IGameServersService/") || !strings.HasSuffix(r.Path, "/v1/") {
			t.Fatalf("request %+v", r)
		}
		noKey(t, "a request path", r.Path)
		noKey(t, "a request query", r.Query)
		if r.Path == "/IGameServersService/GetAccountList/v1/" {
			gets++
			if r.Method != http.MethodGet || r.Headers.Get(KeyHeader) != sentinelKey || len(r.Form) != 0 || r.Headers.Get("Content-Type") != "" {
				t.Fatalf("GetAccountList request %+v", r)
			}
			continue
		}
		posts++
		if r.Method != http.MethodPost || r.Form.Get("key") != sentinelKey || r.Headers.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			r.Headers.Get(KeyHeader) != "" {
			t.Fatalf("request %+v", r)
		}
	}
	if gets != 1 || posts < 5 {
		t.Fatalf("%d GETs, %d POSTs", gets, posts)
	}
}

// The stand-in answers the wrong HTTP method as Steam does, with 405 and
// an HTML page (Steam, seen 2026-12-13: a POST to GetAccountList is 405), so
// that a test of the client cannot pass with the wrong method.
func TestStandInRefusesTheWrongMethod(t *testing.T) {
	s := testkit.NewSteamWeb(t, sentinelKey, 3694520)
	for _, c := range []struct{ verb, method string }{
		{http.MethodPost, "GetAccountList"},
		{http.MethodGet, "CreateAccount"},
		{http.MethodGet, "ResetLoginToken"},
		{http.MethodGet, "DeleteAccount"},
	} {
		req, _ := http.NewRequest(c.verb, s.URL+"/IGameServersService/"+c.method+"/v1/", strings.NewReader("key="+sentinelKey))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(KeyHeader, sentinelKey)
		resp, err := s.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s %s: %d %s", c.verb, c.method, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	// A key in the query string is refused, as a test's way to catch one.
	resp, err := s.Client.Get(s.URL + "/IGameServersService/GetAccountList/v1/?key=" + sentinelKey)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a key in the query: %d", resp.StatusCode)
	}
}

// A key Steam refuses, and every other failure, is an error that never
// holds the key or the answer.
func TestClientFailures(t *testing.T) {
	s := testkit.NewSteamWeb(t, "the-right-key-0123456789", 3694520)
	c := client(t, s)
	ctx := context.Background()
	_, err := c.GetAccountList(ctx, sentinelKey)
	if fault.CodeOf(err) != CodeKeyRefused || !strings.Contains(err.Error(), "HTTP 403") || strings.Contains(err.Error(), "Access is denied") {
		t.Fatalf("a refused key: %v", err)
	}
	noKey(t, "the error", err.Error())

	s.Key = sentinelKey
	s.Fail("CreateAccount", http.StatusServiceUnavailable)
	_, _, err = c.CreateAccount(ctx, sentinelKey, 3694520, "m")
	if fault.CodeOf(err) != CodeFailed || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "result 2") {
		t.Fatalf("503: %v", err)
	}
	for _, k := range []string{"", "a key", "kéy", strings.Repeat("k", MaxKeyLength+1)} {
		if _, err := c.GetAccountList(ctx, k); fault.KindOf(err) != fault.Invalid {
			t.Fatalf("key %q: %v", k, err)
		}
	}

	// Answers that are not what a call answers, each with the key and a
	// login token in them.
	secretAnswer := `{"response":{"servers":[{"steamid":"1","login_token":"` + sentinelKey + `"}]},"note":"` + sentinelKey + `"}`
	for name, h := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.invalid/?key="+sentinelKey, http.StatusFound)
		},
		"html": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>" + sentinelKey + "</html>")) },
		"no response": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"other":"` + sentinelKey + `"}`))
		},
		"response not an object": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"response":"` + sentinelKey + `"}`))
		},
		"too large": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"response":{"memo":"`))
			w.Write([]byte(strings.Repeat("x", MaxAnswer)))
			w.Write([]byte(`"}}`))
		},
		"result not OK": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-eresult", "15")
			w.Header().Set("X-error_message", "denied "+sentinelKey+"\x1b[31m")
			w.Write([]byte(secretAnswer))
		},
		"500": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			w.Write([]byte(secretAnswer))
		},
		"steam id not digits": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"response":{"steamid":"` + sentinelKey + `","login_token":"` + sentinelKey + `"}}`))
		},
		"no token": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"response":{"steamid":"85568392920001","login_token":""}}`))
		},
		"no token, the key in the message": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-error_message", "no token for "+sentinelKey)
			w.Write([]byte(`{"response":{"steamid":"85568392920001","login_token":""}}`))
		},
		// Go's client refuses an answer whose headers hold most control
		// characters, but a tab and bytes above ASCII get through.
		"result not OK, the key split by characters that do not print": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-eresult", "15")
			w.Header().Set("X-error_message", "denied "+sentinelKey[:10]+"\t\u00a0"+sentinelKey[10:])
			w.Write([]byte(`{"response":{}}`))
		},
	} {
		srv := httptest.NewTLSServer(h)
		c, err := NewClient(srv.URL, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = c.CreateAccount(ctx, sentinelKey, 1, "m")
		srv.Close()
		if fault.CodeOf(err) != CodeFailed {
			t.Errorf("%s: %v", name, err)
			continue
		}
		noKey(t, name, err.Error())
		if strings.ContainsAny(err.Error(), "\x1b<") {
			t.Errorf("%s: the error repeats the answer: %q", name, err)
		}
	}

	// A call that takes too long.
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(2 * time.Second) }))
	defer slow.Close()
	hc := slow.Client()
	hc.Timeout = 200 * time.Millisecond
	c2, _ := NewClient(slow.URL, hc)
	if _, err := c2.GetAccountList(ctx, sentinelKey); fault.CodeOf(err) != CodeFailed || !strings.Contains(err.Error(), "in time") {
		t.Fatalf("slow: %v", err)
	}
}

// clean drops what does not print before it masks the key, so a key split
// by such characters is masked too.
func TestCleanMasksAfterStripping(t *testing.T) {
	for _, in := range []string{
		"denied " + sentinelKey[:10] + "\x01\x02" + sentinelKey[10:],
		"denied " + sentinelKey[:5] + "\t" + sentinelKey[5:20] + "\u00a0\x1b" + sentinelKey[20:],
		strings.Repeat("x", 150) + sentinelKey,
	} {
		out := clean(in, sentinelKey)
		noKey(t, "clean", out)
		if !strings.Contains(out, "****") || len(out) > 163 || strings.ContainsFunc(out, func(r rune) bool { return r < 0x20 || r > 0x7e }) {
			t.Errorf("clean(%q) = %q", in, out)
		}
	}
}

// Only an https address is a Web API address.
func TestClientAddress(t *testing.T) {
	for _, u := range []string{"http://api.steampowered.com", "ftp://x", "https://", "https://x/?key=1", "https://user@x", "api.steampowered.com"} {
		if _, err := NewClient(u, nil); err == nil {
			t.Errorf("%q taken", u)
		}
	}
	c, err := NewClient("", nil)
	if err != nil || c.base != DefaultBaseURL || c.http.Timeout != DefaultTimeout || c.http.CheckRedirect == nil {
		t.Fatalf("%+v %v", c, err)
	}
}

func newManager(t *testing.T, s *testkit.SteamWeb, appID string) (*Manager, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Defaults(st.Path())
	cfg.SteamAppID = appID
	return New(Options{Store: st, Config: cfg, API: client(t, s)}), st
}

// A key is kept only when Steam takes it, in its own 0600 file, and nothing
// the manager answers holds it.
func TestKeyStore(t *testing.T) {
	s := testkit.NewSteamWeb(t, sentinelKey, 3694520)
	m, st := newManager(t, s, "3694520")
	ctx := context.Background()

	if err := m.Ready(); fault.CodeOf(err) != CodeKeyNotSet {
		t.Fatalf("ready without a key: %v", err)
	}
	if _, _, err := m.CreateAccount(ctx, "m"); fault.CodeOf(err) != CodeKeyNotSet || fault.KindOf(err) != fault.Conflict {
		t.Fatalf("create without a key: %v", err)
	}
	if st0, err := m.Status(); err != nil || st0.Set || st0.AppID != "3694520" {
		t.Fatalf("status: %+v %v", st0, err)
	}
	// A key Steam refuses is not kept.
	_, err := m.SetKey(ctx, "WRONGKEY0123456789")
	if fault.CodeOf(err) != CodeKeyRefused || st.Exists(KeyFile) {
		t.Fatalf("a refused key: %v (kept: %v)", err, st.Exists(KeyFile))
	}
	s.Fail("GetAccountList", 502)
	if _, err := m.SetKey(ctx, sentinelKey); fault.CodeOf(err) != CodeFailed || st.Exists(KeyFile) {
		t.Fatalf("a key that could not be checked: %v", err)
	}
	s.Fail("GetAccountList", 0)
	got, err := m.SetKey(ctx, sentinelKey)
	if err != nil || !got.Set || got.CheckedAt.IsZero() || got.Accounts == nil || *got.Accounts != 0 {
		t.Fatalf("set: %+v %v", got, err)
	}
	b, _ := json.Marshal(got)
	noKey(t, "the status", string(b))
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(st.Path(), KeyFile))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("key file: %v %v", fi.Mode(), err)
		}
	}
	if err := m.Ready(); err != nil {
		t.Fatal(err)
	}
	id, tok, err := m.CreateAccount(ctx, "esm:a")
	if err != nil || id == "" || tok == "" {
		t.Fatal(err)
	}
	if _, err := m.ResetLoginToken(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteAccount(ctx, id); err != nil {
		t.Fatal(err)
	}
	status, _ := m.Status()
	b, _ = json.Marshal(status)
	noKey(t, "the status", string(b))
	if strings.Contains(string(b), "accounts") {
		t.Fatalf("status lists accounts: %s", b)
	}

	if got, err := m.ClearKey(); err != nil || got.Set || st.Exists(KeyFile) {
		t.Fatalf("clear: %+v %v", got, err)
	}
	if _, err := m.ClearKey(); err != nil {
		t.Fatalf("clear twice: %v", err)
	}

	// No app id: nothing can be made, whatever the key.
	m2, _ := newManager(t, s, "")
	if _, err := m2.SetKey(ctx, sentinelKey); err != nil {
		t.Fatal(err)
	}
	if err := m2.Ready(); fault.CodeOf(err) != CodeAppIDNotSet {
		t.Fatalf("ready without an app id: %v", err)
	}
}

// blockingList holds GetAccountList until release is closed.
type blockingList struct {
	API
	started, release chan struct{}
}

func (b *blockingList) GetAccountList(ctx context.Context, key string) ([]Account, error) {
	close(b.started)
	<-b.release
	return b.API.GetAccountList(ctx, key)
}

// A clear made while a new key is being checked with Steam is not undone
// when the check ends: the new key is not stored.
func TestSetKeyDoesNotUndoAClear(t *testing.T) {
	s := testkit.NewSteamWeb(t, sentinelKey, 3694520)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := config.Defaults(st.Path())
	cfg.SteamAppID = "3694520"
	b := &blockingList{API: client(t, s), started: make(chan struct{}), release: make(chan struct{})}
	m := New(Options{Store: st, Config: cfg, API: b})
	done := make(chan error, 1)
	go func() {
		_, err := m.SetKey(context.Background(), sentinelKey)
		done <- err
	}()
	<-b.started
	if _, err := m.ClearKey(); err != nil {
		t.Fatal(err)
	}
	close(b.release)
	if err := <-done; fault.CodeOf(err) != CodeKeyChanged || fault.KindOf(err) != fault.Conflict {
		t.Fatalf("set during a clear: %v", err)
	} else {
		noKey(t, "the error", err.Error())
	}
	if st.Exists(KeyFile) {
		t.Fatal("the clear was undone")
	}
	// With nothing in between, the same key is stored.
	b.started, b.release = make(chan struct{}), make(chan struct{})
	close(b.release)
	if got, err := m.SetKey(context.Background(), sentinelKey); err != nil || !got.Set || !st.Exists(KeyFile) {
		t.Fatalf("set: %+v %v", got, err)
	}
}

// Offline answers every call with its reason.
func TestOffline(t *testing.T) {
	o := Offline("a test binary calls no real Steam")
	if _, err := o.GetAccountList(context.Background(), "k"); fault.CodeOf(err) != CodeFailed || !strings.Contains(err.Error(), "test binary") {
		t.Fatal(err)
	}
}
