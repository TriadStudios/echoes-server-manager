package cli

import (
	"io"
	"net/url"

	"github.com/TriadStudios/echoes-server-manager/internal/api"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
)

// deleteCmd is esm delete <name> [--purge-backups].
func (e *env) deleteCmd(args []string) error {
	fs := e.flags("delete")
	purge := fs.Bool("purge-backups", false, "remove the instance's backups as well")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := want("delete", pos, 1, "one instance name"); err != nil {
		return err
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	var out api.Deleted
	if err := c.do(e.ctx, "DELETE", "/api/v1/instances/"+url.PathEscape(pos[0]), api.DeleteRequest{PurgeBackups: *purge}, &out); err != nil {
		return err
	}
	line := "deleted " + out.Deleted
	if *purge {
		line += " and its backups"
	}
	if d := out.SteamAccount; d != nil {
		switch {
		case d.Deleted:
			line += "; its Steam game server account " + d.SteamID + " is deleted too"
		case d.SteamID == "":
			line += "; WARNING: a Steam game server account may be left in Steam (" + d.Error + ")"
		default:
			line += "; WARNING: its Steam game server account " + d.SteamID + " was NOT deleted (" + d.Error +
				"): delete it in the Steamworks game server account page"
		}
	}
	return e.result(out, line)
}

// steamTokenCmd is esm steam-token <name> create|replace|delete.
func (e *env) steamTokenCmd(args []string) error {
	fs := e.flags("steam-token")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usageErr("steam-token needs an instance name and create, replace or delete")
	}
	name, what := pos[0], pos[1]
	if what != "create" && what != "replace" && what != "delete" {
		return usageErr("the second argument of steam-token must be create, replace or delete")
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	path := "/api/v1/instances/" + url.PathEscape(name) + "/steam-token"
	var out instances.SteamTokenResult
	switch what {
	case "create", "replace":
		if err := c.do(e.ctx, "POST", path, api.SteamTokenRequest{Mode: what}, &out); err != nil {
			return err
		}
	case "delete":
		if err := c.do(e.ctx, "DELETE", path, nil, &out); err != nil {
			return err
		}
	default:
		return usageErr("the second argument of steam-token must be create, replace or delete")
	}
	var line string
	switch out.Action {
	case "created":
		line = "made the Steam game server account " + out.SteamAccount.SteamID + " for " + name + " and stored its login token"
	case "replaced":
		line = "Steam replaced the login token of " + name + " (account " + out.SteamAccount.SteamID + "); the old one no longer works"
	case "deleted":
		line = "deleted the Steam game server account " + out.DeletedSteamID + " of " + name + " and cleared its login token"
	default:
		line = "cleared the Steam login token of " + name + " (it had no account ESM made)"
	}
	if out.RestartRequired {
		line += "; the running server gets it at its next start"
	}
	return e.result(out, line)
}

// steamAPIKeyCmd is esm steam-api-key set|clear|status.
func (e *env) steamAPIKeyCmd(args []string, stdin io.Reader) error {
	fs := e.flags("steam-api-key")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("steam-api-key needs set, clear or status")
	}
	if pos[0] != "set" && pos[0] != "clear" && pos[0] != "status" {
		return usageErr("the argument of steam-api-key must be set, clear or status")
	}
	var key string
	if pos[0] == "set" {
		if key, err = readSecretLine(stdin, "esm steam-api-key set"); err != nil {
			return err
		}
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	var out steamweb.KeyStatus
	switch pos[0] {
	case "set":
		if err := c.do(e.ctx, "PUT", "/api/v1/steam-api-key", api.SteamAPIKeyRequest{Key: key}, &out); err != nil {
			return err
		}
	case "clear":
		if err := c.do(e.ctx, "DELETE", "/api/v1/steam-api-key", nil, &out); err != nil {
			return err
		}
	case "status":
		if err := c.do(e.ctx, "GET", "/api/v1/steam-api-key", nil, &out); err != nil {
			return err
		}
	default:
		return usageErr("the argument of steam-api-key must be set, clear or status")
	}
	line := "no Steam Web API key is set"
	if out.Set {
		line = "a Steam Web API key is set, last checked " + out.CheckedAt.Format("2006-01-02 15:04 MST")
		if out.Accounts != nil {
			line = "Steam took the key and it is set"
		}
	}
	if out.AppID == "" {
		line += "; steam_app_id is not set, so official instances cannot be made"
	}
	return e.result(out, line)
}
