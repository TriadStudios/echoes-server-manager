// Package steamweb makes, replaces and deletes the Steam game server
// accounts of official instances through Steam's Web API
// (IGameServersService), and keeps the Steam Web API key those calls are
// made with.
//
// The key is a box-level secret: it is kept in <root>/secrets/steam-web-api.json
// (0600, in the 0700 secrets folder), like the branch passwords of
// secrets/steam.json. It is never written to esm.json, a log, the audit log,
// an event, an error or an API answer; ESM only says whether one is set and
// when it was last checked.
//
// The calls go to https://api.steampowered.com/IGameServersService/<Method>/v1/
// and never put the key in a URL, so no error that repeats a URL can carry
// it. CreateAccount, ResetLoginToken and DeleteAccount are HTTPS POSTs with
// a form-encoded body that holds the key and the call's fields.
// GetAccountList is an HTTPS GET with no body and nothing in the query: its
// key goes in the x-webapi-key request header. Steam answers a POST to
// GetAccountList with 405 (seen with a real key, 2026-12-13), while a GET
// with the key in that header lists the accounts. Steam answers
// {"response": {...}}; an answer that is not 200, says in its X-eresult
// header that the call did not work (any result but 1), has no "response"
// object, or lacks a field the call needs is an error. Answers are read up to
// MaxAnswer bytes, redirects are not followed, and every call has a time
// limit. No answer text is ever put in an error: the account list holds the
// login tokens of every account.
package steamweb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TriadStudios/echoes-server-manager/internal/fault"
)

// DefaultBaseURL is where Steam's Web API is.
const DefaultBaseURL = "https://api.steampowered.com"

// Limits of a call.
const (
	// DefaultTimeout bounds one call, connecting and reading included.
	DefaultTimeout = 20 * time.Second
	// MaxAnswer is the most bytes of an answer that are read.
	MaxAnswer = 4 << 20
)

// Error codes (fault codes) of the calls.
const (
	// CodeKeyRefused: Steam refused the key (HTTP 401 or 403).
	CodeKeyRefused = "steam_key_refused"
	// CodeFailed: the call did not work for another reason (Steam could not
	// be reached, answered with another status, or not as it should).
	CodeFailed = "steam_failed"
)

// Account is one game server account as GetAccountList lists it. LoginToken
// is a secret: it is never shown, logged or put in an error.
type Account struct {
	SteamID    string
	AppID      uint32
	LoginToken string
	Memo       string
	IsDeleted  bool
	IsExpired  bool
	// LastLogon is the last time a server logged on with the account (zero:
	// never).
	LastLogon time.Time
}

// API is Steam's IGameServersService, as ESM calls it. key is the Steam Web
// API key of the account that owns the game.
type API interface {
	// CreateAccount makes a game server account for appID and returns its
	// Steam id and login token.
	CreateAccount(ctx context.Context, key string, appID uint32, memo string) (steamID, loginToken string, err error)
	// ResetLoginToken gives the account a new login token; the old one
	// stops working.
	ResetLoginToken(ctx context.Context, key, steamID string) (loginToken string, err error)
	// DeleteAccount deletes the account; its token stops working.
	DeleteAccount(ctx context.Context, key, steamID string) error
	// GetAccountList lists the game server accounts of the key's account.
	GetAccountList(ctx context.Context, key string) ([]Account, error)
}

// Client calls Steam's Web API over HTTPS.
type Client struct {
	base string
	http *http.Client
}

// NewClient returns a client for the Web API at baseURL (DefaultBaseURL
// when empty), which must be an https address without a query or a
// fragment. hc, when given, is copied and made to refuse redirects and to
// time out after DefaultTimeout when it has no time limit of its own; the
// default is such a client with Go's default transport. A base address other
// than DefaultBaseURL is for tests: nothing in esm.json or on the command
// line sets one, and outside a test binary it is refused.
func NewClient(baseURL string, hc *http.Client) (*Client, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if baseURL != DefaultBaseURL && !testing.Testing() {
		return nil, fmt.Errorf("steamweb: the Web API is %s; another address is for tests only", DefaultBaseURL)
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("steamweb: the Web API address must be an https address without a query (got %q)", baseURL)
	}
	c := &http.Client{}
	if hc != nil {
		*c = *hc
	}
	if c.Timeout <= 0 {
		c.Timeout = DefaultTimeout
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(baseURL, "/"), http: c}, nil
}

// CreateAccount calls IGameServersService/CreateAccount.
func (c *Client) CreateAccount(ctx context.Context, key string, appID uint32, memo string) (string, string, error) {
	var out struct {
		SteamID    steamID `json:"steamid"`
		LoginToken string  `json:"login_token"`
	}
	form := url.Values{"appid": {strconv.FormatUint(uint64(appID), 10)}, "memo": {memo}}
	h, err := c.call(ctx, http.MethodPost, "CreateAccount", key, form, &out)
	if err != nil {
		return "", "", err
	}
	if out.SteamID == "" || !tokenShape(out.LoginToken) {
		return "", "", missing("CreateAccount", "a Steam id and a login token", h, key)
	}
	return string(out.SteamID), out.LoginToken, nil
}

// ResetLoginToken calls IGameServersService/ResetLoginToken.
func (c *Client) ResetLoginToken(ctx context.Context, key, id string) (string, error) {
	if !ValidSteamID(id) {
		return "", fault.Invalidf("%q is not a Steam id", id)
	}
	var out struct {
		LoginToken string `json:"login_token"`
	}
	h, err := c.call(ctx, http.MethodPost, "ResetLoginToken", key, url.Values{"steamid": {id}}, &out)
	if err != nil {
		return "", err
	}
	if !tokenShape(out.LoginToken) {
		return "", missing("ResetLoginToken", "a login token", h, key)
	}
	return out.LoginToken, nil
}

// DeleteAccount calls IGameServersService/DeleteAccount. Steam answers an
// empty response object when it worked.
func (c *Client) DeleteAccount(ctx context.Context, key, id string) error {
	if !ValidSteamID(id) {
		return fault.Invalidf("%q is not a Steam id", id)
	}
	_, err := c.call(ctx, http.MethodPost, "DeleteAccount", key, url.Values{"steamid": {id}}, &struct{}{})
	return err
}

// GetAccountList calls IGameServersService/GetAccountList, a GET (Steam
// refuses a POST to it with 405). A response without a server list is an
// account with none.
func (c *Client) GetAccountList(ctx context.Context, key string) ([]Account, error) {
	var out struct {
		Servers []struct {
			SteamID    steamID `json:"steamid"`
			AppID      uint32  `json:"appid"`
			LoginToken string  `json:"login_token"`
			Memo       string  `json:"memo"`
			IsDeleted  bool    `json:"is_deleted"`
			IsExpired  bool    `json:"is_expired"`
			LastLogon  int64   `json:"rt_last_logon"`
		} `json:"servers"`
	}
	if _, err := c.call(ctx, http.MethodGet, "GetAccountList", key, nil, &out); err != nil {
		return nil, err
	}
	list := make([]Account, 0, len(out.Servers))
	for _, s := range out.Servers {
		a := Account{SteamID: string(s.SteamID), AppID: s.AppID, LoginToken: s.LoginToken, Memo: s.Memo, IsDeleted: s.IsDeleted, IsExpired: s.IsExpired}
		if s.LastLogon > 0 {
			a.LastLogon = time.Unix(s.LastLogon, 0).UTC()
		}
		list = append(list, a)
	}
	return list, nil
}

// KeyHeader is the request header that carries the key of a GET.
const KeyHeader = "x-webapi-key"

// call calls the method with verb and decodes the inside of the answer's
// "response" object into out. It returns the answer's headers. A POST sends
// form and the key as its form-encoded body; a GET sends no body, nothing in
// the query, and the key in KeyHeader (it takes no form). The URL never holds
// the key. Its errors never hold the key, the form or any of the answer.
func (c *Client) call(ctx context.Context, verb, method, key string, form url.Values, out any) (http.Header, error) {
	if err := CheckKey(key); err != nil {
		return nil, err
	}
	address := c.base + "/IGameServersService/" + method + "/v1/"
	var req *http.Request
	var err error
	switch verb {
	case http.MethodPost:
		body := url.Values{"key": {key}}
		for k, v := range form {
			body[k] = v
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(body.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	case http.MethodGet:
		if len(form) > 0 {
			return nil, failed(method, "a GET takes no fields here", nil)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err == nil {
			req.Header.Set(KeyHeader, key)
		}
	default:
		return nil, failed(method, "the call cannot be made", nil)
	}
	if err != nil {
		return nil, failed(method, "the call cannot be made", nil)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "esm")
	resp, err := c.http.Do(req)
	if err != nil {
		why := "Steam cannot be reached"
		var ue *url.Error
		switch {
		case errors.As(err, &ue) && ue.Timeout():
			why = "Steam did not answer in time"
		case ctx.Err() != nil:
			why = "the call was cancelled"
		}
		return nil, failed(method, why, nil)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, fault.New(fault.Invalid, CodeKeyRefused, "Steam refused the Steam Web API key (%s answered HTTP %d%s): check the key, and that its account owns the game",
			method, resp.StatusCode, detail(resp.Header, key))
	case resp.StatusCode != http.StatusOK:
		return nil, failed(method, fmt.Sprintf("Steam answered HTTP %d", resp.StatusCode), resp.Header, key)
	case err != nil:
		return nil, failed(method, "the answer could not be read", resp.Header, key)
	case len(b) > MaxAnswer:
		return nil, failed(method, fmt.Sprintf("the answer is larger than %d bytes", MaxAnswer), resp.Header, key)
	}
	// Steam says how a call went in X-eresult, 1 being OK; an answer of 200
	// with another result (an empty response object, say) did not work.
	if r := resp.Header.Get("X-Eresult"); r != "" && strings.TrimSpace(r) != "1" {
		return nil, failed(method, "Steam did not do it", resp.Header, key)
	}
	var env struct {
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal(b, &env) != nil || len(env.Response) == 0 || env.Response[0] != '{' {
		return nil, failed(method, "the answer has no response object", resp.Header, key)
	}
	if err := json.Unmarshal(env.Response, out); err != nil {
		return nil, failed(method, "the response object is not what the call answers", resp.Header, key)
	}
	return resp.Header, nil
}

// failed is the error of a call that did not work, with what Steam's
// headers say about it.
func failed(method, why string, h http.Header, key ...string) error {
	k := ""
	if len(key) > 0 {
		k = key[0]
	}
	return fault.New(fault.Failed, CodeFailed, "Steam's %s did not work: %s%s", method, why, detail(h, k))
}

// missing is the error of an answer of 200 that lacks what the call
// needs. Steam answers so when it does not make the account (the result is
// then in its headers, with key masked).
func missing(method, what string, h http.Header, key string) error {
	return fault.New(fault.Failed, CodeFailed, "Steam's %s answered without %s%s", method, what, detail(h, key))
}

// detail is what Steam's headers say about a call: its result code
// (X-eresult) and message (X-error_message), cut short, printable ASCII
// only, and with key masked should it ever be there.
func detail(h http.Header, key string) string {
	if h == nil {
		return ""
	}
	var parts []string
	if r := h.Get("X-Eresult"); r != "" {
		if n, err := strconv.Atoi(r); err == nil {
			parts = append(parts, "result "+strconv.Itoa(n))
		}
	}
	if m := clean(h.Get("X-Error_message"), key); m != "" {
		parts = append(parts, m)
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ": ") + ")"
}

// clean keeps the printable ASCII of s, with key masked, and cuts it to
// 160 characters. The characters that do not print go first, so a key with
// control characters between its letters is masked too.
func clean(s, key string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r <= 0x7e {
			b.WriteRune(r)
		}
	}
	s = b.String()
	if key != "" {
		s = strings.ReplaceAll(s, key, "********")
	}
	if len(s) > 160 {
		s = s[:160] + "..."
	}
	return strings.TrimSpace(s)
}

// steamID is a Steam id in an answer: Steam writes a 64-bit id as a string;
// a number is taken too, digit for digit.
type steamID string

func (s *steamID) UnmarshalJSON(b []byte) error {
	v := strings.Trim(string(b), `"`)
	if v == "null" || v == "" {
		*s = ""
		return nil
	}
	if !ValidSteamID(v) {
		return errors.New("not a Steam id")
	}
	*s = steamID(v)
	return nil
}

// ValidSteamID reports whether id is a Steam id: 1 to 20 digits.
func ValidSteamID(id string) bool {
	if id == "" || len(id) > 20 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// tokenShape reports whether t can be a login token as ESM keeps one: 8 to
// 256 characters of printable ASCII without white space, '"', ',' or ')'
// (the rule of every token an instance holds).
func tokenShape(t string) bool {
	if len(t) < 8 || len(t) > 256 {
		return false
	}
	for i := 0; i < len(t); i++ {
		if c := t[i]; c <= ' ' || c > '~' || c == '"' || c == ',' || c == ')' {
			return false
		}
	}
	return true
}

// MaxKeyLength bounds a Steam Web API key (Steam's are 32 characters).
const MaxKeyLength = 128

// CheckKey checks the form of a Steam Web API key: 1 to MaxKeyLength
// characters of printable ASCII without white space. Its errors never
// repeat the key.
func CheckKey(key string) error {
	if key == "" {
		return fault.New(fault.Invalid, "invalid", "key: the Steam Web API key is empty")
	}
	if len(key) > MaxKeyLength || !utf8.ValidString(key) || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return fault.New(fault.Invalid, "invalid", "key: a Steam Web API key is at most %d characters of printable ASCII without white space", MaxKeyLength)
	}
	return nil
}

// Offline is an API that makes no call and answers every one with reason:
// what a test binary gets unless it names a Web API address.
type Offline string

func (o Offline) err() error {
	return fault.New(fault.Failed, CodeFailed, "Steam's Web API is not called: %s", string(o))
}

// CreateAccount refuses.
func (o Offline) CreateAccount(context.Context, string, uint32, string) (string, string, error) {
	return "", "", o.err()
}

// ResetLoginToken refuses.
func (o Offline) ResetLoginToken(context.Context, string, string) (string, error) { return "", o.err() }

// DeleteAccount refuses.
func (o Offline) DeleteAccount(context.Context, string, string) error { return o.err() }

// GetAccountList refuses.
func (o Offline) GetAccountList(context.Context, string) ([]Account, error) { return nil, o.err() }
