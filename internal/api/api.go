// Package api is ESM's HTTP API under /api/v1. It also serves the web page
// at "/" when one is given (Options.Page); the page gets its data through
// this API.
//
// Requests are authenticated by a bearer token (Authorization: Bearer), by
// the session cookie of a logged-in user (with X-CSRF-Token on every
// change), or by arriving on the unix socket (admin). A token may have the
// site role, for the admin panel of a website: the operator's calls and a
// short list more (see route.site and site.go), and it may name the person
// it acts for (X-ESM-Acting-User, recorded in the audit log). One call,
// setting a login's password without the current one, is answered on the
// socket only. Tokens are never read from URLs. The API listener, a second
// TCP listener for clients on other machines (APIListenerHandler), takes API
// tokens only unless its page is on. Every call that changes something
// (or tries to) writes an audit entry, and so does every call refused for
// lack of a role (403); a read refused for a missing login (401) does not.
// Over TCP, failed authentications are limited per client address, and
// what is recorded of callers without a valid login is bounded (see
// AuthFailMax). Errors always have the shape
// {"error": {"code": "...", "message": "..."}}.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TriadStudios/echoes-server-manager/internal/audit"
	"github.com/TriadStudios/echoes-server-manager/internal/auth"
	"github.com/TriadStudios/echoes-server-manager/internal/builds"
	"github.com/TriadStudios/echoes-server-manager/internal/config"
	"github.com/TriadStudios/echoes-server-manager/internal/events"
	"github.com/TriadStudios/echoes-server-manager/internal/fault"
	"github.com/TriadStudios/echoes-server-manager/internal/instances"
	"github.com/TriadStudios/echoes-server-manager/internal/jobs"
	"github.com/TriadStudios/echoes-server-manager/internal/release"
	"github.com/TriadStudios/echoes-server-manager/internal/steam"
	"github.com/TriadStudios/echoes-server-manager/internal/steamweb"
	"github.com/TriadStudios/echoes-server-manager/internal/supervisor"
	"github.com/TriadStudios/echoes-server-manager/internal/web"
)

// Limits of a request and its reply.
const (
	// MaxBody is the largest request body accepted.
	MaxBody = 1 << 20
	// MaxHeaderBytes is the most request header bytes ESM's HTTP servers
	// read (http.Server.MaxHeaderBytes); more is refused with 431.
	MaxHeaderBytes = 64 << 10
	// DefaultBodyTimeout is how long a request body may take to arrive.
	DefaultBodyTimeout = 30 * time.Second
	// DefaultWriteTimeout is how long a client may take to read a reply,
	// counted from its first byte, and, in an event stream, to read each
	// event.
	DefaultWriteTimeout = time.Minute
	// maxLogDownloads is how many log downloads may run at once; each
	// holds up to instances.MaxLogDownloadBytes of the file in memory.
	maxLogDownloads = 2
	// DefaultFailDelay is how long a failed login or setup code waits
	// before it is answered.
	DefaultFailDelay = time.Second
)

// Options wire a Server to the rest of ESM.
type Options struct {
	Version    string
	Config     *config.Config
	Auth       *auth.Manager
	Audit      *audit.Log
	Bus        *events.Bus
	Instances  *instances.Manager
	Builds     *builds.Manager
	Supervisor supervisor.Supervisor
	Logger     *slog.Logger
	// TLS marks the TCP listener as TLS.
	TLS bool
	// HTTPS says that browsers reach ESM over https, its own TLS or a TLS
	// proxy's (behind_tls_proxy): the session cookie is Secure, and an
	// Origin header must say https.
	HTTPS bool
	// BodyTimeout and WriteTimeout are the read deadline of a request body
	// and the write deadline of a reply (defaults DefaultBodyTimeout and
	// DefaultWriteTimeout).
	BodyTimeout  time.Duration
	WriteTimeout time.Duration
	// Started is when the service started.
	Started time.Time
	// KeepAlive is the SSE keep-alive interval (default 15s).
	KeepAlive time.Duration
	// PortHost is where doctor test-binds free ports (default all
	// interfaces).
	PortHost string
	// Page, when set, makes the web page that is served at "/" (GET and
	// HEAD). It is handed a handler of the API alone (paths under /api/),
	// through which the page gets all its data: the same calls, rules and
	// roles as any other client. Without a page "/" answers 404.
	Page func(api http.Handler) http.Handler
	// FailDelay is how long a failed login or setup code waits before it
	// is answered (default DefaultFailDelay; negative for none).
	FailDelay time.Duration
	// Listen is the address the TCP listener is bound to, with its real
	// port, and PublicHosts the further host names of public_hosts. With
	// Listen set, a request on the TCP handler must name one of ESM's own
	// hosts or gets 421 (see hostSet); the unix socket is not checked.
	Listen      string
	PublicHosts []string
	// APIListener, when set, is the API listener, which APIListenerHandler
	// serves; GET /box shows it.
	APIListener *APIListenerInfo
	// Now is the clock of the limits on callers without a valid login
	// (default time.Now; see AuthFailMax).
	Now func() time.Time
	// Steam installs builds from Steam sources (optional).
	Steam *steam.Manager
	// SteamWeb keeps the Steam Web API key (optional).
	SteamWeb *steamweb.Manager
	// Release says whether a newer ESM release is out (optional), and
	// SelfUpdate puts it in place of the running binary (optional).
	// SelfUpdate refuses with a Conflict when nothing would start ESM again
	// after it ends, unless exitAnyway is set; restarting says whether
	// something does.
	Release    *release.Checker
	SelfUpdate func(ctx context.Context, force, exitAnyway bool) (res release.Result, restarting bool, err error)
	// SelfUpdateCheck, when set, says in advance whether SelfUpdate would
	// refuse for what does not need the release server (nothing to start
	// ESM again, an update running already). A self-update that is started
	// as a job (?async=true) is refused at once with its answer, as the
	// synchronous call is; what only the release server tells (ESM is the
	// newest already) ends the job as failed.
	SelfUpdateCheck func(exitAnyway bool) error
	// LastSelfUpdate, when set, is the self-update that was rolled back
	// before this ESM started; GET /box shows it.
	LastSelfUpdate *SelfUpdateRecord
}

// Server serves the API and the page.
type Server struct {
	o          Options
	log        *slog.Logger
	root       http.Handler // guard around mux
	mux        *http.ServeMux
	paths      *http.ServeMux      // every API path once, for 405 answers
	allow      map[string][]string // path pattern -> methods
	main       *listener           // the main TCP listener
	lim        *limits             // of callers without a valid login
	doctorBusy atomic.Bool         // a health check is running
	// logDownloads holds a token for each log download that runs.
	logDownloads chan struct{}
	// jobs runs the calls that are started with ?async=true.
	jobs *jobs.Runner
}

// access says who may call a route.
type access int

const (
	public   access = iota // no login; credentials are not even read
	optional               // credentials are checked when present
	required               // a login with at least the route's role
	// local is for the unix socket only: over TCP the call is refused,
	// whatever login or token comes with it.
	local
)

type handler func(s *Server, w http.ResponseWriter, r *http.Request, c *call) error

// route is one API endpoint.
type route struct {
	method, path string
	access       access
	role         auth.Role
	action       string // audit action
	h            handler
	// login marks the calls of logging in and out (setup, login, logout),
	// which a listener that takes API tokens only does not answer.
	login bool
	// site opens a route that needs more than the operator role to a token
	// of the site role as well, and to that role only (see allows). A route
	// that needs the operator role or less is open to the site role without
	// it. A call that is open to the site role in part says so in its
	// handler (see call.adminOnlyIf, call.limitPatch).
	site bool
}

// Route describes a registered API endpoint.
type Route struct {
	Method string
	Path   string
	Role   string // "" for endpoints that need no login
	// SocketOnly marks an endpoint that answers only on the unix socket
	// (which acts as admin); over TCP it is refused for every caller.
	SocketOnly bool
	// Site says that a token of the site role passes the endpoint's role
	// check (a few calls then refuse some of what they are asked for: see
	// call.adminOnlyIf and call.limitPatch).
	Site bool
}

// Routes lists every API endpoint.
func Routes() []Route {
	out := make([]Route, 0, len(routes))
	for _, rt := range routes {
		role := string(rt.role)
		if rt.access != required && rt.access != local {
			role = ""
		}
		out = append(out, Route{Method: rt.method, Path: rt.path, Role: role, SocketOnly: rt.access == local,
			Site: rt.access == required && rt.allows(auth.RoleSite)})
	}
	return out
}

var routes []route

// loginActions are the routes of logging in and out (see route.login).
var loginActions = map[string]bool{"setup.status": true, "setup": true, "login": true, "logout": true}

func init() {
	const (
		read  = auth.RoleRead
		oper  = auth.RoleOperator
		admin = auth.RoleAdmin
	)
	r := func(method, path string, ac access, role auth.Role, action string, h handler) {
		routes = append(routes, route{method: method, path: path, access: ac, role: role, action: action, h: h,
			login: loginActions[action]})
	}
	// rs is r for a route that the site role may call although it needs the
	// admin role: the only way a route is opened to that role beyond the
	// operator's. A call open to it in part refuses the rest in its handler.
	rs := func(method, path string, ac access, role auth.Role, action string, h handler) {
		r(method, path, ac, role, action, h)
		routes[len(routes)-1].site = true
	}
	const p = "/api/v1"
	r("GET", p+"/setup", public, "", "setup.status", (*Server).setupStatus)
	r("POST", p+"/setup", public, "", "setup", (*Server).setup)
	r("POST", p+"/login", public, "", "login", (*Server).login)
	r("POST", p+"/logout", optional, "", "logout", (*Server).logout)
	r("GET", p+"/session", required, read, "session.get", (*Server).session)
	r("GET", p+"/box", required, read, "box.get", (*Server).box)
	// The check test-binds every free port of both ranges: admin only.
	r("GET", p+"/box/doctor", required, admin, "box.doctor", (*Server).doctor)
	r("GET", p+"/box/firewall", required, read, "box.firewall", (*Server).firewall)
	// Looking for a newer ESM release by hand changes nothing: whoever may
	// read the box (a cookie session still sends the CSRF token, as for
	// every POST).
	r("POST", p+"/box/release-check", required, read, "box.release_check", (*Server).releaseCheck)
	// Replacing ESM's own binary: admin only, and only when asked. The site
	// role may, but not with exit_anyway: ESM must not stay down because of
	// a site token (see selfUpdate).
	rs("POST", p+"/box/self-update", required, admin, "box.self_update", (*Server).selfUpdate)
	r("GET", p+"/steam", required, read, "steam.list", (*Server).listSteam)
	r("PUT", p+"/steam/{name}/password", required, admin, "steam.password", (*Server).steamPassword)
	// The Steam Web API key that official instances' Steam game server
	// accounts are made with: an admin's alone, and never shown (see
	// steamweb).
	r("GET", p+"/steam-api-key", required, admin, "steam_api_key.get", (*Server).steamAPIKeyStatus)
	r("PUT", p+"/steam-api-key", required, admin, "steam_api_key.set", (*Server).setSteamAPIKey)
	r("DELETE", p+"/steam-api-key", required, admin, "steam_api_key.clear", (*Server).clearSteamAPIKey)
	r("GET", p+"/builds", required, read, "build.list", (*Server).listBuilds)
	// Installing a build is installing a program that runs with ESM's own
	// rights: admin only. Switching an instance to an installed build is
	// an operator's update. The site role installs from a Steam source
	// only, one the admin put in esm.json (see installBuild).
	rs("POST", p+"/builds", required, admin, "build.install", (*Server).installBuild)
	r("DELETE", p+"/builds/{version}", required, admin, "build.delete", (*Server).deleteBuild)
	rs("POST", p+"/builds/prune", required, admin, "build.prune", (*Server).pruneBuilds)
	r("GET", p+"/instances", required, read, "instance.list", (*Server).listInstances)
	// The site role creates an instance with the fields of a panel only
	// (see limitCreate), an official one included.
	rs("POST", p+"/instances", required, admin, "instance.create", (*Server).createInstance)
	r("GET", p+"/instances/{name}", required, read, "instance.get", (*Server).getInstance)
	// The site role changes the fields of a panel only (see limitPatch).
	rs("PATCH", p+"/instances/{name}", required, admin, "instance.change", (*Server).patchInstance)
	// The site role deletes an instance, but never its backups (see
	// deleteInstance).
	rs("DELETE", p+"/instances/{name}", required, admin, "instance.delete", (*Server).deleteInstance)
	// The site role sets the join and admin passwords only (see
	// limitSecrets).
	rs("PUT", p+"/instances/{name}/secrets", required, admin, "instance.secrets", (*Server).putSecrets)
	// An instance's own Steam game server account and login token, made,
	// replaced and deleted with the box's Steam Web API key.
	rs("POST", p+"/instances/{name}/steam-token", required, admin, "instance.steam_token", (*Server).steamToken)
	rs("DELETE", p+"/instances/{name}/steam-token", required, admin, "instance.steam_token.delete", (*Server).deleteSteamToken)
	r("POST", p+"/instances/{name}/start", required, oper, "instance.start", (*Server).start)
	r("POST", p+"/instances/{name}/stop", required, oper, "instance.stop", (*Server).stop)
	r("POST", p+"/instances/{name}/restart", required, oper, "instance.restart", (*Server).restart)
	r("POST", p+"/instances/{name}/update", required, oper, "instance.update", (*Server).update)
	r("POST", p+"/instances/{name}/backup", required, oper, "instance.backup", (*Server).backup)
	r("POST", p+"/instances/{name}/restore", required, oper, "instance.restore", (*Server).restore)
	// The long calls above, started with ?async=true, are jobs: any reader
	// looks at them. Cancelling one takes the role that started it (see
	// cancelJob): an install is the admin's (the site role's from a Steam
	// source), and nothing but an install can be cancelled.
	r("GET", p+"/jobs", required, read, "job.list", (*Server).listJobs)
	r("GET", p+"/jobs/{id}", required, read, "job.get", (*Server).getJob)
	r("DELETE", p+"/jobs/{id}", required, oper, "job.cancel", (*Server).cancelJob)
	r("GET", p+"/instances/{name}/status", required, read, "instance.status", (*Server).status)
	r("GET", p+"/instances/{name}/logs", required, read, "instance.logs", (*Server).logs)
	r("GET", p+"/instances/{name}/logs/download", required, read, "instance.logs.download", (*Server).logsDownload)
	r("GET", p+"/instances/{name}/backups", required, read, "instance.backups", (*Server).listBackups)
	r("GET", p+"/instances/{name}/backups/{id}/download", required, oper, "instance.backup.download", (*Server).backupDownload)
	r("GET", p+"/events", required, read, "events", (*Server).events)
	r("GET", p+"/clusters", required, read, "cluster.list", (*Server).clusters)
	// The daily snapshots of the clusters' Weave Data folders are listed
	// only: never downloaded (they hold the cluster's signing key) and never
	// restored (see instances, clustersnapshot.go).
	r("GET", p+"/cluster-snapshots", required, read, "cluster.snapshots", (*Server).clusterSnapshots)
	r("GET", p+"/game-settings", required, read, "game_settings.list", (*Server).gameSettings)
	r("GET", p+"/tokens", required, admin, "token.list", (*Server).listTokens)
	r("POST", p+"/tokens", required, admin, "token.create", (*Server).createToken)
	r("DELETE", p+"/tokens/{id}", required, admin, "token.delete", (*Server).deleteToken)
	r("GET", p+"/audit", required, admin, "audit.list", (*Server).auditList)
	// The logins: names, roles, last logins (admin, like the tokens).
	r("GET", p+"/users", required, admin, "user.list", (*Server).listUsers)
	// A login changes its own password, and only with the current one: any
	// role, but a browser session only (see changePassword).
	r("POST", p+"/session/password", required, read, "user.password.change", (*Server).changePassword)
	// A password set without the current one, for the box owner: on the
	// unix socket only (esm user passwd).
	r("PUT", p+"/users/{name}/password", local, admin, "user.password.reset", (*Server).resetPassword)
}

// New builds the server and its routes.
func New(o Options) *Server {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.KeepAlive <= 0 {
		o.KeepAlive = 15 * time.Second
	}
	if o.Started.IsZero() {
		o.Started = time.Now()
	}
	if o.BodyTimeout <= 0 {
		o.BodyTimeout = DefaultBodyTimeout
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = DefaultWriteTimeout
	}
	if o.FailDelay == 0 {
		o.FailDelay = DefaultFailDelay
	}
	s := &Server{o: o, log: o.Logger, mux: http.NewServeMux(), paths: http.NewServeMux(), allow: map[string][]string{},
		lim: newLimits(o.Now), logDownloads: make(chan struct{}, maxLogDownloads)}
	s.jobs = jobs.New(jobs.Options{Logger: o.Logger, Notify: s.publishJob, Restrict: s.jobHidden, Ended: s.jobEnded, Classify: classifyJob})
	s.main = &listener{hosts: newHostSet(o.Listen, o.PublicHosts), tls: o.TLS, https: o.HTTPS,
		behindProxy: o.Config != nil && o.Config.BehindTLSProxy,
		hostHint:    "use localhost, or add the name to public_hosts in esm.json"}
	for _, rt := range routes {
		s.mux.Handle(rt.method+" "+rt.path, s.wrap(rt))
		if _, ok := s.allow[rt.path]; !ok {
			s.paths.Handle(rt.path, http.NotFoundHandler())
		}
		s.allow[rt.path] = append(s.allow[rt.path], rt.method)
	}
	s.mux.Handle("/api/", s.wrap(route{access: public, action: "api.unknown", h: (*Server).unknownAPI}))
	var page http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "this server has no web page")
	})
	if o.Page != nil {
		page = o.Page(s.apiOnly())
	}
	s.mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.listenerOf(r).tokensOnly {
			web.SetSecurityHeaders(w.Header())
			writeError(w, http.StatusNotFound, "not_found",
				`the API listener serves no web page: it takes API tokens only, unless "page": true is set in api_listener in esm.json`)
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			page.ServeHTTP(w, r)
			return
		}
		web.SetSecurityHeaders(w.Header())
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only GET and HEAD are allowed here")
	}))
	s.root = s.guard(s.mux)
	return s
}

// apiOnly serves the API alone: the page's calls never reach the page.
func (s *Server) apiOnly() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not_found", "no API endpoint "+r.URL.Path)
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

// guard is the first handler of every request, to the API and to the page.
// It sets the security headers, so every reply ESM writes has them, also
// the redirects and errors of the router itself. On the TCP listener it
// refuses a request for a host name that is not ESM's (see checkHost),
// before anything else looks at it. It gives a request body a
// read deadline (lifted again once the body is in, see readBody), and a
// reply a write deadline that starts with its first byte, so a client that
// sends or reads too slowly cannot hold a request open. The HTTP servers
// themselves have no read or write timeout: either would also end the
// calls that rightly take long (a start that waits for ready, a build
// download, an event stream).
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		web.SetSecurityHeaders(w.Header())
		if !s.checkHost(w, r) {
			return
		}
		if r.ContentLength != 0 {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.o.BodyTimeout))
		}
		next.ServeHTTP(&deadlineWriter{ResponseWriter: w, timeout: s.o.WriteTimeout}, r)
	})
}

// deadlineWriter sets the write deadline of a reply when its first byte is
// written: a reply that the client has not taken within timeout is cut
// off. A handler that streams (events) moves the deadline on as it goes.
type deadlineWriter struct {
	http.ResponseWriter
	timeout time.Duration
	started bool
}

func (w *deadlineWriter) start() {
	if !w.started {
		w.started = true
		_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(w.timeout))
	}
}

func (w *deadlineWriter) WriteHeader(code int) {
	w.start()
	w.ResponseWriter.WriteHeader(code)
}

func (w *deadlineWriter) Write(b []byte) (int, error) {
	w.start()
	return w.ResponseWriter.Write(b)
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// readBody reads the whole request body (at most MaxBody) before the
// handler runs, under the read deadline that guard set, and then lifts the
// deadline: from then on the connection is read only to notice that the
// client went away, and that must not end a call that takes long.
func (s *Server) readBody(w http.ResponseWriter, r *http.Request) error {
	if r.ContentLength == 0 {
		return nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		var ne net.Error
		switch {
		case errors.As(err, &mbe):
			return err
		case errors.As(err, &ne) && ne.Timeout():
			w.Header().Set("Connection", "close")
			return errStatus(http.StatusRequestTimeout, "request_timeout", "the request body did not arrive within %s", s.o.BodyTimeout)
		}
		return fault.BadRequestf("cannot read the request body")
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	r.Body = io.NopCloser(bytes.NewReader(b))
	return nil
}

type ctxKey int

const socketKey ctxKey = 1

// Handler serves requests arriving over TCP.
func (s *Server) Handler() http.Handler { return s.root }

// SocketHandler serves requests arriving on the unix socket: they act as
// admin (actor kind "socket").
func (s *Server) SocketHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.root.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), socketKey, true)))
	})
}

// call carries per-request facts between the wrapper and a handler.
type call struct {
	actor   audit.Actor
	role    auth.Role
	session *auth.Session
	target  string
	errMsg  string
	// authed says that the caller showed a valid login: the socket, a
	// valid token, a session that is open (even when the call then fails
	// its CSRF or Origin check), or a login or setup that just worked.
	authed bool
	// quiet keeps the call out of the audit log (see authFailed).
	quiet bool
}

// apiError is an error with an explicit HTTP status and code.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func errStatus(status int, code, format string, args ...any) error {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &apiError{status: status, code: code, msg: msg}
}

// statusWriter records the status code.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) wrap(rt route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		web.SetSecurityHeaders(sw.Header())
		sw.Header().Set("Cache-Control", "no-store")
		r.Body = http.MaxBytesReader(sw, r.Body, MaxBody)
		c := &call{actor: audit.Actor{Kind: audit.ActorAnonymous, ID: auth.ClientIP(r)}}
		if r.Context().Value(socketKey) == true {
			c.actor.ID = "socket"
		}
		err := s.authenticate(r, rt, c)
		if err == nil {
			err = s.readBody(sw, r)
		}
		if err == nil {
			err = rt.h(s, sw, r, c)
		}
		if err != nil {
			s.fail(sw, r, err, c)
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		if !auth.SafeMethod(r.Method) || status == http.StatusForbidden {
			s.auditCall(r, rt, c, status)
		}
		s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "status", status, "ms", time.Since(start).Milliseconds())
	})
}

// authenticate fills c with the caller and checks the route's role.
func (s *Server) authenticate(r *http.Request, rt route, c *call) error {
	if rt.login && s.listenerOf(r).tokensOnly {
		return errStatus(http.StatusForbidden, TokensOnly,
			`the API listener takes API tokens only (Authorization: Bearer <token>): login, setup and logout are answered there only with "page": true in api_listener in esm.json`)
	}
	if rt.access == public {
		return nil
	}
	if rt.access == optional {
		err := s.identify(r, c)
		if errors.Is(err, auth.ErrCSRF) || errors.Is(err, auth.ErrOrigin) {
			return err
		}
		return nil
	}
	// The call needs a login. Over TCP, an address with too many failed
	// authentications gets 429 for every call without a valid one (see
	// authFailed). The failure limit is looked at only once the credentials
	// are found not valid: a valid token or session goes on as always, and
	// never waits for the limit's lock.
	socket := r.Context().Value(socketKey) == true
	err := s.identify(r, c)
	// Who tried a socket-only call is recorded in the audit entry, but no
	// login or token opens it over TCP.
	socketOnly := errStatus(http.StatusForbidden, "socket_only",
		"this call is answered only on the box, over ESM's unix socket (esm user passwd); no login or token makes it over the network")
	if !socket && !c.authed {
		key := clientKey(r)
		limited := s.lim.fails.Check(key)
		answer := err
		switch {
		case rt.access == local:
			answer = socketOnly
		case answer == nil:
			answer = errStatus(http.StatusUnauthorized, "unauthorized", "log in, or send Authorization: Bearer <token>")
		}
		return s.authFailed(r, c, key, limited, answer, !auth.SafeMethod(r.Method) || rt.access == local)
	}
	if rt.access == local && !socket {
		return socketOnly
	}
	if err != nil {
		return err
	}
	if !rt.allows(c.role) {
		return errStatus(http.StatusForbidden, "forbidden", "this needs the %s role; you have %s", rt.role, c.role)
	}
	return nil
}

// allows reports whether a caller with role passes the route's role check:
// the role includes the one the route needs, or it is the site role and the
// route is open to it (route.site).
func (rt route) allows(role auth.Role) bool {
	return role.Allows(rt.role) || (rt.site && role == auth.RoleSite)
}

// identify works out who is calling. No credentials is not an error (the
// role stays empty).
func (s *Server) identify(r *http.Request, c *call) error {
	if r.Context().Value(socketKey) == true {
		c.actor = audit.Actor{Kind: audit.ActorSocket, ID: "socket", Role: string(auth.RoleAdmin)}
		c.role = auth.RoleAdmin
		c.authed = true
		return nil
	}
	if r.Header.Get("Authorization") != "" {
		tok, ok := auth.BearerToken(r)
		if !ok {
			return errStatus(http.StatusUnauthorized, "unauthorized", "only bearer tokens are accepted in Authorization")
		}
		t, err := s.o.Auth.AuthenticateToken(tok)
		if err != nil {
			return err
		}
		c.actor = audit.Actor{Kind: audit.ActorToken, ID: t.ID, Role: string(t.Role)}
		c.role = t.Role
		c.authed = true
		// Only the site role may say who it acts for; from any other the
		// header is not read. It is checked once the token is known to be
		// valid, so a bad one is no failed authentication.
		if t.Role == auth.RoleSite {
			who, err := actingUser(r)
			if err != nil {
				return err
			}
			c.actor.ActingUser = who
		}
		return nil
	}
	ck, err := r.Cookie(auth.SessionCookieName)
	if err != nil || ck.Value == "" {
		return nil
	}
	l := s.listenerOf(r)
	if l.tokensOnly {
		return errStatus(http.StatusUnauthorized, TokensOnly,
			`the API listener takes API tokens only: send Authorization: Bearer <token>; a login's session is taken there only with "page": true in api_listener in esm.json`)
	}
	sess, err := s.o.Auth.Session(ck.Value)
	if err != nil {
		return err
	}
	c.actor = audit.Actor{Kind: audit.ActorUser, ID: sess.Username, Role: string(sess.Role)}
	c.authed = true
	if err := auth.CheckCookieRequest(r, sess, auth.Scheme(l.https)); err != nil {
		return err
	}
	c.role = sess.Role
	c.session = sess
	return nil
}

// auditCall writes the audit entry of a call. Calls without a valid login
// are recorded within the limits of authFailed and anonAudit only, so that
// they cannot fill the disk.
func (s *Server) auditCall(r *http.Request, rt route, c *call, status int) {
	if s.o.Audit == nil || c.quiet {
		return
	}
	if !c.authed && r.Context().Value(socketKey) != true && !s.anonAudit(r, clientKey(r)) {
		return
	}
	e := audit.Entry{Actor: c.actor, Action: rt.action, Target: c.target, OK: status < 400, Error: c.errMsg}
	if err := s.o.Audit.Append(e); err != nil {
		s.log.Error("cannot write the audit log", "err", err)
	}
}

// fail writes err as the standard error response. On the API listener a
// 401 or 429 also ends the connection (Connection: close), so that one
// connection cannot go on trying.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error, c *call) {
	status, code, msg := classify(err)
	var rl *auth.RateLimitError
	if errors.As(err, &rl) {
		w.Header().Set("Retry-After", strconv.Itoa(int(rl.RetryAfter.Seconds())+1))
	}
	if (status == http.StatusUnauthorized || status == http.StatusTooManyRequests) && s.listenerOf(r) != s.main {
		w.Header().Set("Connection", "close")
	}
	msg = audit.Scrub(msg)
	if status == http.StatusInternalServerError {
		s.log.Error("request failed", "err", msg)
	}
	c.errMsg = msg
	writeError(w, status, code, msg)
}

// classify maps an error to status, code and message.
func classify(err error) (int, string, string) {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.status, ae.code, ae.msg
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return http.StatusRequestEntityTooLarge, "too_large", "request body is larger than 1 MiB"
	}
	var rl *auth.RateLimitError
	switch {
	case errors.As(err, &rl):
		return http.StatusTooManyRequests, "rate_limited", err.Error()
	case errors.Is(err, auth.ErrBadCredentials):
		return http.StatusUnauthorized, "bad_credentials", err.Error()
	case errors.Is(err, auth.ErrBadSetupCode):
		return http.StatusUnauthorized, "bad_setup_code", err.Error()
	case errors.Is(err, auth.ErrWrongPassword):
		// Not 401: the caller is logged in, and the page would take a 401
		// for a login that ended.
		return http.StatusForbidden, "wrong_password", err.Error()
	case errors.Is(err, auth.ErrBadToken), errors.Is(err, auth.ErrNoSession):
		return http.StatusUnauthorized, "unauthorized", err.Error()
	case errors.Is(err, auth.ErrCSRF):
		return http.StatusForbidden, "csrf", err.Error()
	case errors.Is(err, auth.ErrOrigin):
		return http.StatusForbidden, "origin", err.Error()
	case errors.Is(err, auth.ErrNotJSON):
		return http.StatusUnsupportedMediaType, "unsupported_media_type", err.Error()
	case errors.Is(err, auth.ErrForbidden):
		return http.StatusForbidden, "forbidden", err.Error()
	case errors.Is(err, auth.ErrSetupDone):
		return http.StatusConflict, "setup_done", err.Error()
	case errors.Is(err, auth.ErrUserExists):
		return http.StatusConflict, "conflict", err.Error()
	case errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrLongPassword), errors.Is(err, auth.ErrBadUsername), errors.Is(err, auth.ErrBadRole):
		return http.StatusUnprocessableEntity, "invalid", err.Error()
	case errors.Is(err, auth.ErrNotFound):
		return http.StatusNotFound, "not_found", err.Error()
	}
	code := fault.CodeOf(err)
	switch fault.KindOf(err) {
	case fault.BadRequest:
		return http.StatusBadRequest, code, err.Error()
	case fault.Invalid, fault.Failed:
		return http.StatusUnprocessableEntity, code, err.Error()
	case fault.NotFound:
		return http.StatusNotFound, code, err.Error()
	case fault.Conflict:
		return http.StatusConflict, code, err.Error()
	case fault.Forbidden:
		return http.StatusForbidden, code, err.Error()
	case fault.Precondition:
		return http.StatusPreconditionFailed, code, err.Error()
	}
	return http.StatusInternalServerError, "internal", err.Error()
}

// ErrorBody is the shape of every error response.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail is the inside of an error response.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, ErrorBody{Error: ErrorDetail{Code: code, Message: msg}})
}

func writeJSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(append(b, '\n'))
	return err
}

// decode reads a JSON body into v. An empty body leaves v as it is.
func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	return decodeJSON(b, v)
}

// decodeJSON reads b, which is exactly one JSON value (and white space),
// into v, and refuses what a field of v does not name. Anything after the
// value is refused, whatever it is: a second value, but also a closing
// bracket or brace that nothing opened, which Decoder.More does not see.
// Blank b leaves v as it is.
func decodeJSON(b []byte, v any) error {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fault.BadRequestf("invalid JSON body: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return fault.BadRequestf("invalid JSON body: there is more after the first value")
	}
	return nil
}

func (s *Server) unknownAPI(w http.ResponseWriter, r *http.Request, c *call) error {
	if _, pattern := s.paths.Handler(r); pattern != "" {
		methods := slices.Clone(s.allow[pattern])
		if slices.Contains(methods, http.MethodGet) {
			methods = append(methods, http.MethodHead)
		}
		w.Header().Set("Allow", strings.Join(methods, ", "))
		return errStatus(http.StatusMethodNotAllowed, "method_not_allowed", "%s is not allowed on %s", r.Method, r.URL.Path)
	}
	return errStatus(http.StatusNotFound, "not_found", "no API endpoint %s", r.URL.Path)
}

// queryInt reads an integer query parameter with a default and bounds.
func queryInt(r *http.Request, key string, def, lo, hi int) (int, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fault.Invalidf("%s must be a number from %d to %d", key, lo, hi)
	}
	return n, nil
}

func queryBool(r *http.Request, key string) (bool, error) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fault.Invalidf("%s must be true or false", key)
	}
	return b, nil
}
