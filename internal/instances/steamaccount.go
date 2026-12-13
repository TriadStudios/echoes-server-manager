package instances

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/fault"
)

// SteamAccounts makes, replaces and deletes Steam game server accounts
// (steamweb.Manager): the accounts of official instances, whose login
// tokens their servers log on to Steam with. Its errors never hold the Web
// API key or a login token.
type SteamAccounts interface {
	// Ready says whether accounts can be made: a Steam Web API key and
	// steam_app_id are set. It makes no call.
	Ready() error
	// CreateAccount makes an account with memo and returns its Steam id and
	// login token.
	CreateAccount(ctx context.Context, memo string) (steamID, loginToken string, err error)
	// ResetLoginToken gives the account a new login token.
	ResetLoginToken(ctx context.Context, steamID string) (string, error)
	// DeleteAccount deletes the account.
	DeleteAccount(ctx context.Context, steamID string) error
}

// steamAccountFile records the Steam game server account ESM made for an
// instance. It is its own file, not a field of instance.json, which earlier
// releases read with unknown fields refused.
func steamAccountFile(name string) string { return instDir(name) + "/steam-account.json" }

// SteamAccount is the Steam game server account ESM made for an instance.
// Its login token is the instance's steam_login_token secret, never shown.
type SteamAccount struct {
	SteamID   string    `json:"steam_id"`
	CreatedAt time.Time `json:"created_at"`
	// TokenResetAt is when its login token was last replaced (absent:
	// never).
	TokenResetAt time.Time `json:"token_reset_at,omitzero"`
}

// SteamAccountDeletion says what became of an instance's Steam game server
// account when the instance was deleted. SteamID is "" when the record of
// the account could not be read (Error says so): an account may then be
// left in Steam, and ESM does not know which.
type SteamAccountDeletion struct {
	SteamID string `json:"steam_id"`
	// Deleted says that Steam deleted it. When it did not, Error says why,
	// and the account is left in Steam: it is deleted in the owner's
	// Steamworks game server account page, by its Steam id.
	Deleted bool   `json:"deleted"`
	Error   string `json:"error,omitempty"`
}

// DeleteResult is what Delete did.
type DeleteResult struct {
	Deleted string `json:"deleted"`
	// SteamAccount is the instance's Steam game server account, for an
	// instance that had one.
	SteamAccount *SteamAccountDeletion `json:"steam_account,omitempty"`
}

// SteamTokenResult is what SteamToken and DeleteSteamToken did.
type SteamTokenResult struct {
	Instance string `json:"instance"`
	// Action is "created" (an account was made), "replaced" (the account's
	// login token was replaced), "deleted" (the account was deleted and the
	// token cleared) or "cleared" (a token set by hand, with no account ESM
	// made, was cleared).
	Action string `json:"action"`
	// SteamAccount is the account now (nil once deleted), and
	// DeletedSteamID the account deleted.
	SteamAccount    *SteamAccount `json:"steam_account"`
	DeletedSteamID  string        `json:"deleted_steam_id,omitempty"`
	Secrets         SecretFlags   `json:"secrets"`
	Revision        int64         `json:"revision"`
	RestartRequired bool          `json:"restart_required"`
}

// Modes of SteamToken.
const (
	// SteamTokenAny makes an account when the instance has none, and
	// replaces the login token of the one it has.
	SteamTokenAny = ""
	// SteamTokenCreate makes an account; it is refused when there is one.
	SteamTokenCreate = "create"
	// SteamTokenReplace replaces the token; it is refused when there is no
	// account.
	SteamTokenReplace = "replace"
)

// steamReady says whether Steam game server accounts can be made.
func (m *Manager) steamReady() error {
	if m.opts.SteamAccounts == nil {
		return fault.New(fault.Conflict, "steam_api_key_not_set", "Steam game server accounts cannot be made on this box")
	}
	return m.opts.SteamAccounts.Ready()
}

// readSteamAccount reads the account file of the instance name: nil when
// there is none.
func (m *Manager) readSteamAccount(name string) (*SteamAccount, error) {
	var a SteamAccount
	err := m.st.ReadJSON(steamAccountFile(name), &a)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fault.New(fault.Failed, "steam_account_unreadable", "the Steam game server account file of instance %s cannot be read", name)
	}
	return &a, nil
}

// steamMemo is the memo of an instance's account, which the owner sees in
// Steam's list of game server accounts: "esm:<instance>@<host name>", cut
// to 64 bytes of printable ASCII.
func steamMemo(name string) string {
	host, _ := os.Hostname()
	host = strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return -1
		}
		return r
	}, host)
	memo := "esm:" + name
	if host != "" {
		memo += "@" + host
	}
	if len(memo) > 64 {
		memo = memo[:64]
	}
	return memo
}

// makeOfficial makes the account of the official instance in and stores
// it. in.op must be held.
func (m *Manager) makeOfficial(in *rt) error {
	_, err := m.newSteamAccount(context.Background(), in)
	return err
}

// newSteamAccount makes a Steam game server account for in and stores it:
// the account file first, then its login token as steam_login_token. When
// it cannot be stored, the account is deleted again; when that fails too,
// the account file stays (when it was written), so that a later delete of
// the token or the instance deletes it, and the error names it. in.op must
// be held.
func (m *Manager) newSteamAccount(ctx context.Context, in *rt) (SteamTokenResult, error) {
	name := in.name
	id, token, err := m.opts.SteamAccounts.CreateAccount(ctx, steamMemo(name))
	if err != nil {
		return SteamTokenResult{}, err
	}
	acct := SteamAccount{SteamID: id, CreatedAt: m.now()}
	fileErr := m.st.WriteJSON(steamAccountFile(name), acct, 0o600)
	var flags SecretFlags
	var rev int64
	var active bool
	storeErr := fileErr
	if fileErr == nil {
		flags, rev, active, storeErr = m.storeToken(in, token)
	}
	if storeErr != nil {
		why := storeErr.Error()
		if derr := m.opts.SteamAccounts.DeleteAccount(context.WithoutCancel(ctx), id); derr != nil {
			m.log.Error("a Steam game server account was made for an instance but could not be stored, and could not be deleted either",
				"instance", name, "steam_id", id, "err", storeErr, "delete_err", derr)
			return SteamTokenResult{}, fault.New(fault.Failed, "steam_account_not_stored",
				"the Steam game server account %s was made for instance %s but could not be stored (%s), and deleting it failed too (%s): delete it in the Steamworks game server account page",
				id, name, why, derr.Error())
		}
		if fileErr == nil {
			m.st.Remove(steamAccountFile(name))
		}
		return SteamTokenResult{}, fault.New(fault.Failed, "steam_account_not_stored",
			"the Steam game server account made for instance %s could not be stored (%s), so it was deleted again", name, why)
	}
	m.log.Info("Steam game server account made for an instance", "instance", name, "steam_id", id)
	return SteamTokenResult{Instance: name, Action: "created", SteamAccount: &acct, Secrets: flags, Revision: rev, RestartRequired: active}, nil
}

// SteamToken gives the instance name a Steam game server login token of
// its own: it makes a Steam game server account for it when it has none
// (mode SteamTokenAny or SteamTokenCreate), or has Steam replace the login
// token of the one it has (SteamTokenAny or SteamTokenReplace). The token
// becomes the instance's steam_login_token, from the next start; the old
// one stops working at once. The instance need not be stopped.
func (m *Manager) SteamToken(ctx context.Context, name, mode string) (SteamTokenResult, error) {
	switch mode {
	case SteamTokenAny, SteamTokenCreate, SteamTokenReplace:
	default:
		return SteamTokenResult{}, invalid("mode", "must be %q, %q or empty", SteamTokenCreate, SteamTokenReplace)
	}
	in, err := m.get(name)
	if err != nil {
		return SteamTokenResult{}, err
	}
	if err := m.steamReady(); err != nil {
		return SteamTokenResult{}, err
	}
	if err := m.lockLive(in); err != nil {
		return SteamTokenResult{}, err
	}
	defer in.op.Unlock()
	acct, err := m.readSteamAccount(name)
	if err != nil {
		return SteamTokenResult{}, err
	}
	ctx = context.WithoutCancel(ctx)
	if acct == nil {
		if mode == SteamTokenReplace {
			return SteamTokenResult{}, fault.New(fault.Conflict, "no_steam_account", "instance %s has no Steam game server account ESM made: create one", name)
		}
		return m.newSteamAccount(ctx, in)
	}
	if mode == SteamTokenCreate {
		return SteamTokenResult{}, fault.New(fault.Conflict, "steam_account_exists",
			"instance %s already has the Steam game server account %s: replace its token instead", name, acct.SteamID)
	}
	token, err := m.opts.SteamAccounts.ResetLoginToken(ctx, acct.SteamID)
	if err != nil {
		return SteamTokenResult{}, err
	}
	acct.TokenResetAt = m.now()
	flags, rev, active, err := m.storeToken(in, token)
	if err != nil {
		m.log.Error("Steam replaced the login token of an instance's account, but the new token could not be stored", "instance", name,
			"steam_id", acct.SteamID, "err", err)
		return SteamTokenResult{}, fault.New(fault.Failed, "steam_token_not_stored",
			"Steam replaced the login token of account %s, but the new token could not be stored (%s); the old one no longer works: replace it again",
			acct.SteamID, err.Error())
	}
	if err := m.st.WriteJSON(steamAccountFile(name), acct, 0o600); err != nil {
		m.log.Warn("cannot record when the login token of an instance's Steam account was replaced", "instance", name, "err", err)
	}
	m.log.Info("Steam login token of an instance replaced", "instance", name, "steam_id", acct.SteamID)
	return SteamTokenResult{Instance: name, Action: "replaced", SteamAccount: acct, Secrets: flags, Revision: rev, RestartRequired: active}, nil
}

// DeleteSteamToken deletes the Steam game server account ESM made for the
// instance name and clears its steam_login_token. When Steam does not
// delete the account, nothing is changed and the error says why: it can be
// tried again. An instance with a token set by hand and no account ESM made
// has the token cleared and no call is made. One with neither is not found.
func (m *Manager) DeleteSteamToken(ctx context.Context, name string) (SteamTokenResult, error) {
	in, err := m.get(name)
	if err != nil {
		return SteamTokenResult{}, err
	}
	if err := m.lockLive(in); err != nil {
		return SteamTokenResult{}, err
	}
	defer in.op.Unlock()
	acct, err := m.readSteamAccount(name)
	if err != nil {
		return SteamTokenResult{}, err
	}
	sec, err := m.readSecrets(name)
	if err != nil {
		return SteamTokenResult{}, err
	}
	res := SteamTokenResult{Instance: name, Action: "cleared"}
	switch {
	case acct != nil:
		if err := m.steamReady(); err != nil {
			return SteamTokenResult{}, err
		}
		if err := m.opts.SteamAccounts.DeleteAccount(context.WithoutCancel(ctx), acct.SteamID); err != nil {
			return SteamTokenResult{}, err
		}
		m.log.Info("Steam game server account of an instance deleted", "instance", name, "steam_id", acct.SteamID)
		res.Action, res.DeletedSteamID = "deleted", acct.SteamID
		// Steam's account is gone: so goes the record of it, before the
		// token, so that a failure below leaves only a token to clear.
		if err := m.st.Remove(steamAccountFile(name)); err != nil {
			return SteamTokenResult{}, fault.New(fault.Failed, "steam_account_unwritable",
				"Steam deleted the account %s of instance %s, but its record could not be removed: delete the token again", acct.SteamID, name)
		}
	case sec.SteamLoginToken == "":
		return SteamTokenResult{}, fault.New(fault.NotFound, "no_steam_token", "instance %s has no Steam login token", name)
	}
	empty := ""
	flags, rev, active, err := m.setSecretsLocked(in, SecretsRequest{SteamLoginToken: &empty})
	if err != nil {
		return SteamTokenResult{}, err
	}
	res.Secrets, res.Revision, res.RestartRequired = flags, rev, active
	return res, nil
}

// storeToken stores a login token Steam made as the steam_login_token of
// in, checked like any token. in.op must be held.
func (m *Manager) storeToken(in *rt, token string) (SecretFlags, int64, bool, error) {
	req := SecretsRequest{SteamLoginToken: &token}
	if err := req.check(); err != nil {
		return SecretFlags{}, 0, false, err
	}
	return m.setSecretsLocked(in, req)
}

// deleteSteamAccount deletes an instance's account as Delete does: it
// reports, and does not fail.
func (m *Manager) deleteSteamAccount(ctx context.Context, name, id string) *SteamAccountDeletion {
	d := &SteamAccountDeletion{SteamID: id}
	err := m.steamReady()
	if err == nil {
		err = m.opts.SteamAccounts.DeleteAccount(ctx, id)
	}
	if err != nil {
		d.Error = err.Error()
		m.log.Warn("the Steam game server account of a deleted instance was not deleted; delete it in the Steamworks game server account page",
			"instance", name, "steam_id", id, "err", err)
		return d
	}
	d.Deleted = true
	m.log.Info("Steam game server account of a deleted instance deleted", "instance", name, "steam_id", id)
	return d
}
