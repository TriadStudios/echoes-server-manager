package steamweb

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/store"
)

// KeyFile holds the Steam Web API key, inside the ESM root (0600).
const KeyFile = "secrets/steam-web-api.json"

// Codes of the refusals of a call that needs Steam's Web API before any
// call is made.
const (
	// CodeKeyNotSet: no Steam Web API key is set (esm steam-api-key set).
	CodeKeyNotSet = "steam_api_key_not_set"
	// CodeAppIDNotSet: steam_app_id is not set in esm.json.
	CodeAppIDNotSet = "steam_app_id_not_set"
	// CodeKeyChanged: the key was set or cleared while a new one was being
	// checked with Steam; the new one was not stored.
	CodeKeyChanged = "steam_api_key_changed"
)

// keyFile is the content of KeyFile.
type keyFile struct {
	Key string `json:"key"`
	// SetAt is when the key was set, CheckedAt when Steam last took it.
	SetAt     time.Time `json:"set_at"`
	CheckedAt time.Time `json:"checked_at"`
}

// KeyStatus says whether a Steam Web API key is set, never the key.
type KeyStatus struct {
	Set bool `json:"set"`
	// SetAt is when it was set; CheckedAt when Steam last took it (it is
	// checked when it is set).
	SetAt     time.Time `json:"set_at,omitzero"`
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// AppID is steam_app_id of esm.json, the game a game server account is
	// made for ("" when it is not set). Official instances need both.
	AppID string `json:"steam_app_id"`
	// Accounts is how many game server accounts Steam listed for the key
	// when it was checked: in the answer of a set only.
	Accounts *int `json:"accounts,omitempty"`
}

// Options configure a Manager.
type Options struct {
	Store  *store.Store
	Config *config.Config
	// API is how Steam is called.
	API    API
	Logger *slog.Logger
	// Now is the clock (default time.Now).
	Now func() time.Time
}

// Manager keeps the Steam Web API key and makes the calls that need it.
type Manager struct {
	st  *store.Store
	cfg *config.Config
	api API
	log *slog.Logger
	now func() time.Time
	mu  sync.Mutex // guards KeyFile and gen
	// gen counts the changes of KeyFile (a set or a clear), so that a set
	// whose check with Steam overlapped another change stores nothing.
	gen uint64
}

// New returns a Manager.
func New(o Options) *Manager {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Manager{st: o.Store, cfg: o.Config, api: o.API, log: o.Logger, now: o.Now}
}

func (m *Manager) read() (keyFile, error) {
	var k keyFile
	err := m.st.ReadJSON(KeyFile, &k)
	if errors.Is(err, fs.ErrNotExist) {
		return keyFile{}, nil
	}
	if err != nil {
		// The cause may quote the file.
		return keyFile{}, fault.New(fault.Failed, "steam_api_key_unreadable", "the Steam Web API key file %s cannot be read", KeyFile)
	}
	return k, nil
}

func (m *Manager) status(k keyFile) KeyStatus {
	return KeyStatus{Set: k.Key != "", SetAt: k.SetAt, CheckedAt: k.CheckedAt, AppID: m.cfg.SteamAppID}
}

// Status says whether a key is set.
func (m *Manager) Status() (KeyStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, err := m.read()
	if err != nil {
		return KeyStatus{AppID: m.cfg.SteamAppID}, err
	}
	return m.status(k), nil
}

// SetKey checks key with one call to Steam (GetAccountList) and keeps it
// when Steam takes it. A key Steam refuses is not kept (CodeKeyRefused), and
// neither is one that cannot be checked (CodeFailed). The check is made
// without the lock; when the key was set or cleared meanwhile, nothing is
// stored (CodeKeyChanged), so that a clear made during the check is never
// undone by it. The key is never repeated.
func (m *Manager) SetKey(ctx context.Context, key string) (KeyStatus, error) {
	if err := CheckKey(key); err != nil {
		return KeyStatus{}, err
	}
	m.mu.Lock()
	gen := m.gen
	m.mu.Unlock()
	list, err := m.api.GetAccountList(ctx, key)
	if err != nil {
		m.log.Warn("the Steam Web API key was not set: Steam did not take it", "err", err)
		return KeyStatus{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.gen != gen {
		return KeyStatus{}, fault.New(fault.Conflict, CodeKeyChanged,
			"the Steam Web API key was set or cleared while this one was being checked with Steam, so this one was not stored: look at the key's status and set it again if it is still wanted")
	}
	m.gen++
	now := m.now().UTC()
	k := keyFile{Key: key, SetAt: now, CheckedAt: now}
	if err := m.st.WriteJSON(KeyFile, k, 0o600); err != nil {
		return KeyStatus{}, fault.New(fault.Failed, "steam_api_key_unwritable", "the Steam Web API key cannot be stored in %s", KeyFile)
	}
	n := len(list)
	m.log.Info("Steam Web API key set", "accounts", n)
	st := m.status(k)
	st.Accounts = &n
	return st, nil
}

// ClearKey removes the key. No call to Steam is made: the accounts made with
// it stay as they are.
func (m *Manager) ClearKey() (KeyStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen++
	if err := m.st.Remove(KeyFile); err != nil {
		return KeyStatus{}, fault.New(fault.Failed, "steam_api_key_unwritable", "the Steam Web API key file %s cannot be removed", KeyFile)
	}
	m.log.Info("Steam Web API key cleared")
	return m.status(keyFile{}), nil
}

// key returns the key, or the refusal of a call that needs one.
func (m *Manager) key() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, err := m.read()
	if err != nil {
		return "", err
	}
	if k.Key == "" {
		return "", fault.New(fault.Conflict, CodeKeyNotSet, "no Steam Web API key is set: an admin sets one with esm steam-api-key set (or PUT /api/v1/steam-api-key)")
	}
	return k.Key, nil
}

// appID returns steam_app_id as a number, or the refusal of a call that
// needs it.
func (m *Manager) appID() (uint32, error) {
	n, err := strconv.ParseUint(m.cfg.SteamAppID, 10, 32)
	if m.cfg.SteamAppID == "" || err != nil || n == 0 {
		return 0, fault.New(fault.Conflict, CodeAppIDNotSet, "steam_app_id is not set in %s: a game server account is made for the game's app id", config.FileName)
	}
	return uint32(n), nil
}

// Ready says whether game server accounts can be made: a key is set and
// steam_app_id is. It makes no call.
func (m *Manager) Ready() error {
	if _, err := m.key(); err != nil {
		return err
	}
	_, err := m.appID()
	return err
}

// CreateAccount makes a game server account for steam_app_id.
func (m *Manager) CreateAccount(ctx context.Context, memo string) (steamID, loginToken string, err error) {
	key, err := m.key()
	if err != nil {
		return "", "", err
	}
	app, err := m.appID()
	if err != nil {
		return "", "", err
	}
	return m.api.CreateAccount(ctx, key, app, memo)
}

// ResetLoginToken gives the account a new login token.
func (m *Manager) ResetLoginToken(ctx context.Context, steamID string) (string, error) {
	key, err := m.key()
	if err != nil {
		return "", err
	}
	return m.api.ResetLoginToken(ctx, key, steamID)
}

// DeleteAccount deletes the account.
func (m *Manager) DeleteAccount(ctx context.Context, steamID string) error {
	key, err := m.key()
	if err != nil {
		return err
	}
	return m.api.DeleteAccount(ctx, key, steamID)
}
