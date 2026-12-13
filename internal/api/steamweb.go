package api

import (
	"net/http"

	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
)

// --- The Steam Web API key and instances' Steam game server accounts ---

// SteamAPIKeyRequest is the body of PUT /steam-api-key.
type SteamAPIKeyRequest struct {
	Key string `json:"key"`
}

// SteamTokenRequest is the body of POST /instances/{name}/steam-token
// (optional). Mode "create" refuses an instance that has an account,
// "replace" one that has none; empty does whichever is due.
type SteamTokenRequest struct {
	Mode string `json:"mode,omitempty"`
}

// steamWeb is the key keeper, or the refusal of a box without one.
func (s *Server) steamWeb() (*steamweb.Manager, error) {
	if s.o.SteamWeb == nil {
		return nil, fault.New(fault.Conflict, steamweb.CodeKeyNotSet, "this ESM keeps no Steam Web API key")
	}
	return s.o.SteamWeb, nil
}

// steamAPIKeyStatus answers GET /steam-api-key: whether a key is set and
// when it was last checked, never the key.
func (s *Server) steamAPIKeyStatus(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.steamWeb()
	if err != nil {
		return err
	}
	st, err := m.Status()
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, st)
}

// setSteamAPIKey answers PUT /steam-api-key: the key is checked with one
// call to Steam and kept only when Steam takes it. Neither the answer nor
// an error repeats it.
func (s *Server) setSteamAPIKey(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.steamWeb()
	if err != nil {
		return err
	}
	c.target = "steam-api-key"
	var req SteamAPIKeyRequest
	if err := decode(r, &req); err != nil {
		return err
	}
	st, err := m.SetKey(r.Context(), req.Key)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, st)
}

// clearSteamAPIKey answers DELETE /steam-api-key. The accounts made with
// the key stay as they are.
func (s *Server) clearSteamAPIKey(w http.ResponseWriter, r *http.Request, c *call) error {
	m, err := s.steamWeb()
	if err != nil {
		return err
	}
	c.target = "steam-api-key"
	if err := decode(r, &struct{}{}); err != nil {
		return err
	}
	st, err := m.ClearKey()
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, st)
}

// steamToken answers POST /instances/{name}/steam-token.
func (s *Server) steamToken(w http.ResponseWriter, r *http.Request, c *call) error {
	var req SteamTokenRequest
	name, err := action(r, c, &req)
	if err != nil {
		return err
	}
	res, err := s.o.Instances.SteamToken(r.Context(), name, req.Mode)
	if err != nil {
		return err
	}
	setETag(w, res.Revision)
	return writeJSON(w, http.StatusOK, res)
}

// deleteSteamToken answers DELETE /instances/{name}/steam-token.
func (s *Server) deleteSteamToken(w http.ResponseWriter, r *http.Request, c *call) error {
	name, err := action(r, c, nil)
	if err != nil {
		return err
	}
	res, err := s.o.Instances.DeleteSteamToken(r.Context(), name)
	if err != nil {
		return err
	}
	setETag(w, res.Revision)
	return writeJSON(w, http.StatusOK, res)
}

// auditLeftUndone writes an audit entry of its own beside the call's: something
// that did not get done although the call did (ok false, why in error).
func (s *Server) auditLeftUndone(c *call, actionName, target, why string) {
	if s.o.Audit == nil {
		return
	}
	if err := s.o.Audit.Append(audit.Entry{Actor: c.actor, Action: actionName, Target: target, OK: false, Error: why}); err != nil {
		s.log.Error("cannot write the audit log", "err", err)
	}
}
