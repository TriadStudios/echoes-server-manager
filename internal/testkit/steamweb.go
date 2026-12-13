package testkit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// SteamWeb is a stand-in for Steam's Web API (IGameServersService), served
// over TLS by an httptest server: the calls ESM makes reach it through the
// real HTTP client. It takes the key Key and refuses any other with 403,
// as Steam does. It records every request, so a test can check where the
// key was sent.
type SteamWeb struct {
	// URL is its address (https), and Client a client that trusts it.
	URL    string
	Client *http.Client
	// Key is the one Steam Web API key it takes.
	Key string
	// AppID is the app it makes accounts for; another is answered as Steam
	// answers an account that does not own the app.
	AppID uint32
	// TokenPrefix starts every login token it makes, so a test can look for
	// them in what ESM shows.
	TokenPrefix string

	mu       sync.Mutex
	accounts map[string]*SteamWebAccount
	made     []string
	next     uint64
	requests []SteamWebRequest
	fail     map[string]int
	onCreate func()
}

// SteamWebAccount is a game server account the stand-in holds.
type SteamWebAccount struct {
	SteamID    string
	AppID      uint32
	Memo       string
	LoginToken string
	Deleted    bool
}

// SteamWebRequest is one request it got.
type SteamWebRequest struct {
	Method  string // the HTTP method
	Path    string
	Query   string // the raw query string
	Form    url.Values
	Headers http.Header
}

// NewSteamWeb starts the stand-in; it is closed when the test ends.
func NewSteamWeb(t testing.TB, key string, appID uint32) *SteamWeb {
	t.Helper()
	s := &SteamWeb{Key: key, AppID: appID, TokenPrefix: "FAKEGSLT", accounts: map[string]*SteamWebAccount{}, next: 85568392920000000, fail: map[string]int{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	s.URL, s.Client = srv.URL, srv.Client()
	return s
}

// Fail makes the method answer with status from now on (0: work again).
func (s *SteamWeb) Fail(method string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[method] = status
}

// OnCreate is called while CreateAccount is answered, after the account is
// made and before the answer is sent.
func (s *SteamWeb) OnCreate(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onCreate = f
}

// Accounts returns the accounts it holds, deleted ones too.
func (s *SteamWeb) Accounts() []SteamWebAccount {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []SteamWebAccount
	for _, a := range s.accounts {
		out = append(out, *a)
	}
	slices.SortFunc(out, func(a, b SteamWebAccount) int { return strings.Compare(a.SteamID, b.SteamID) })
	return out
}

// Account returns the account with the Steam id.
func (s *SteamWeb) Account(id string) (SteamWebAccount, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.accounts[id]
	if !ok {
		return SteamWebAccount{}, false
	}
	return *a, true
}

// Requests returns the requests it got.
func (s *SteamWeb) Requests() []SteamWebRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Tokens returns every login token it ever made.
func (s *SteamWeb) Tokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.made)
}

func (s *SteamWeb) token() string {
	b := make([]byte, 12)
	rand.Read(b)
	t := s.TokenPrefix + strings.ToUpper(hex.EncodeToString(b))
	s.made = append(s.made, t)
	return t
}

func (s *SteamWeb) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	form, _ := url.ParseQuery(string(body))
	s.mu.Lock()
	s.requests = append(s.requests, SteamWebRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Form: form, Headers: r.Header.Clone()})
	method := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/IGameServersService/"), "/v1/")
	status := s.fail[method]
	s.mu.Unlock()
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		http.Error(w, "the fake takes form-encoded POSTs only", http.StatusMethodNotAllowed)
		return
	}
	if form.Get("key") != s.Key || r.URL.Query().Has("key") {
		// Steam answers a bad key with an HTML page.
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<html><body>Access is denied. Retrying will not help. Please verify your <pre>key=</pre> parameter.</body></html>")
		return
	}
	if status != 0 {
		w.Header().Set("X-eresult", "2")
		w.WriteHeader(status)
		return
	}
	// Steam says how a call went in X-eresult: 1 is OK.
	answer := func(v any) {
		if w.Header().Get("X-eresult") == "" {
			w.Header().Set("X-eresult", "1")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"response": v})
	}
	s.mu.Lock()
	switch method {
	case "GetAccountList":
		var list []map[string]any
		for _, a := range s.accounts {
			if a.Deleted {
				continue
			}
			list = append(list, map[string]any{"steamid": a.SteamID, "appid": a.AppID, "login_token": a.LoginToken, "memo": a.Memo,
				"is_deleted": false, "is_expired": false, "rt_last_logon": 0})
		}
		s.mu.Unlock()
		answer(map[string]any{"servers": list, "is_banned": false, "expires": 0, "actor": "76561190000000000"})
	case "CreateAccount":
		app, _ := strconv.ParseUint(form.Get("appid"), 10, 32)
		if uint32(app) != s.AppID || form.Get("memo") == "" {
			s.mu.Unlock()
			w.Header().Set("X-eresult", "24")
			w.Header().Set("X-error_message", fmt.Sprintf("Owner account does not own app %d", app))
			answer(map[string]any{})
			return
		}
		s.next++
		a := &SteamWebAccount{SteamID: strconv.FormatUint(s.next, 10), AppID: uint32(app), Memo: form.Get("memo"), LoginToken: s.token()}
		s.accounts[a.SteamID] = a
		hook := s.onCreate
		out := map[string]any{"steamid": a.SteamID, "login_token": a.LoginToken}
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
		answer(out)
	case "ResetLoginToken", "DeleteAccount":
		a, ok := s.accounts[form.Get("steamid")]
		if !ok || a.Deleted {
			s.mu.Unlock()
			w.Header().Set("X-eresult", "9") // file not found
			answer(map[string]any{})
			return
		}
		if method == "DeleteAccount" {
			a.Deleted = true
			s.mu.Unlock()
			answer(map[string]any{})
			return
		}
		a.LoginToken = s.token()
		tok := a.LoginToken
		s.mu.Unlock()
		answer(map[string]any{"login_token": tok})
	default:
		s.mu.Unlock()
		http.NotFound(w, r)
	}
}
