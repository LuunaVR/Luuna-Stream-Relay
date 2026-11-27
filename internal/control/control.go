// Package control serves the authenticated control API, the dashboard and the
// OBS dock page.
//
// API conventions (see docs/openapi.json, which a test keeps in step with the
// routes):
//   - JSON over HTTPS/HTTP, versioned under /api/v1, plural resource names,
//     camelCase fields, lists wrapped as {"items": [...]};
//   - errors are RFC 9457 application/problem+json with a stable "code";
//   - Authorization: Bearer <token>, where the token is the admin token, a
//     Twitch sign-in session, or a limited dock token;
//   - every response carries X-Request-Id; nothing is cached; no CORS.
package control

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/access"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
	"log/slog"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/logbuf"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relaykeys"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/usage"
)

// ChannelEntry binds a channel to its configured outgoing target.
type ChannelEntry struct {
	Channel *relay.Channel
	// Mode is the configured output mode, shown by the UI before anything is
	// started. It never involves a secret.
	Mode publish.Mode
	// Target resolves the outgoing destination at start time so secrets are
	// read only when needed.
	Target func() (publish.Target, error)
	// OwnerTwitchID is the Twitch account that owns the channel. A signed-in
	// Twitch user can only reach their own channels; empty means only the admin
	// token can.
	OwnerTwitchID string
	// IngestURL is the address OBS publishes to (shown on the Connections tab).
	IngestURL string
	// EnhancedBroadcasting says OBS gets its multitrack settings from the relay (a launch
	// option, or the settings the relay makes for Config Override).
	EnhancedBroadcasting bool
	// KeySource says where the Twitch stream key comes from: "file" or
	// "twitch" (fetched from the owner's connected account). Shown by the UI;
	// never involves the key itself.
	KeySource string
}

// scope is what a credential may do.
type scope uint8

const (
	scopeRead    scope = 1 << iota // status, channel info, system stats
	scopeControl                   // start/stop the output, switch fallback
	scopeManage                    // recording, dock links, Twitch connection
	scopeAdmin                     // the admin panel: every channel and user
	scopeSelf                      // who am I, my access and the terms; every credential has it
	scopeUser    = scopeRead | scopeControl | scopeManage | scopeSelf
	scopeAll     = scopeUser | scopeAdmin
)

func (s scope) names() []string {
	var out []string
	if s&scopeRead != 0 {
		out = append(out, "read")
	}
	if s&scopeControl != 0 {
		out = append(out, "control")
	}
	if s&scopeManage != 0 {
		out = append(out, "manage")
	}
	if s&scopeAdmin != 0 {
		out = append(out, "admin")
	}
	return out
}

// principal is who a request is from.
type principal struct {
	kind    string // "admin", "twitch" or "dock"
	userID  string // Twitch user id (twitch; the creator for dock links)
	login   string
	channel string // dock only: the single channel the token is for
	scopes  scope
	token   string
}

// Server is the control API.
type Server struct {
	reg         *Registry
	access      *access.Store // nil: everybody who can sign in may use the relay
	provisioner Provisioner
	tokenHash   [32]byte
	log         *slog.Logger
	mux         *http.ServeMux
	accounts    *twitchauth.Service // nil: Twitch sign-in is off
	docks       *DockTokens
	dockKey     string // the operator token: encrypts the stored dock links and relay keys
	relayKeys   *relaykeys.Store
	obsConfig   OBSConfigurer // makes the settings to give OBS (nil: not offered)
	usage       *usage.Store
	logs        *logbuf.Buffer
	previewer   Previewer       // nil: no preview
	admins      map[string]bool // Twitch user ids with the admin scope
	trusted     []netip.Prefix  // reverse proxies whose X-Forwarded-For is believed
	about       AboutInfo
	routes      []string

	loginLim       *limiter           // login redirects, callback, code exchange
	addresses      *addrapprove.Store // the addresses OBS may connect from (nil: not asked)
	videoDownloads downloadLimiter    // when each channel's uploaded video was last downloaded
	failLim        *limiter           // failed bearer authentications, per address
}

// New creates the API. token is the admin bearer token (secret). ebConfig,
// if non-nil, serves Enhanced Broadcasting configuration requests from OBS
// (authenticated by the relay key in the request body, not a bearer token).
func New(channels map[string]ChannelEntry, token string, log *slog.Logger, ebConfig http.Handler) (*Server, error) {
	if len(token) < 32 {
		return nil, errors.New("control: admin token must be at least 32 characters")
	}
	docks, _ := NewDockTokens("")
	docks.SetKey(token)
	rk, _ := relaykeys.New("")
	rk.SetSecret(token)
	s := &Server{
		reg: NewRegistry(channels), tokenHash: sha256.Sum256([]byte(token)), log: log, mux: http.NewServeMux(),
		docks: docks, dockKey: token, relayKeys: rk, loginLim: newLimiter(30, 20), failLim: newLimiter(20, 20),
	}
	s.registerUI()
	s.registerAPI()
	if ebConfig != nil {
		// Defined by OBS and Twitch, not by this API; authenticated by the relay key in the body.
		s.handle("POST", "/api/v3/GetClientConfiguration", ebConfig)
	}
	return s, nil
}

// SetTrustedProxies names the reverse proxies (addresses or CIDR ranges) whose
// X-Forwarded-For header is believed for rate limiting. Entries that do not
// parse are an error.
func (s *Server) SetTrustedProxies(entries []string) error {
	var out []netip.Prefix
	for _, e := range entries {
		if p, err := netip.ParsePrefix(e); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(e)
		if err != nil {
			return errors.New("control: trusted proxy " + e + " is not an address or CIDR range")
		}
		out = append(out, netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()))
	}
	s.trusted = out
	return nil
}

// SetAdmins names the Twitch accounts that may use the admin panel.
func (s *Server) SetAdmins(ids []string) {
	s.admins = map[string]bool{}
	for _, id := range ids {
		s.admins[id] = true
	}
}

// SetDockTokens replaces the in-memory dock token store (for persistence).
// SetRelayKeys replaces the in-memory relay key store (for persistence).
func (s *Server) SetRelayKeys(k *relaykeys.Store) {
	k.SetSecret(s.dockKey)
	s.relayKeys = k
}

func (s *Server) SetDockTokens(d *DockTokens) {
	d.SetKey(s.dockKey)
	s.docks = d
}

// Routes lists every registered route as "METHOD /pattern" (for the
// documentation conformance test).
func (s *Server) Routes() []string {
	out := append([]string(nil), s.routes...)
	sort.Strings(out)
	return out
}

func (s *Server) handle(method, pattern string, h http.Handler) {
	s.mux.Handle(method+" "+pattern, h)
	s.routes = append(s.routes, method+" "+pattern)
}

func (s *Server) registerAPI() {
	s.handle("GET", "/healthz", http.HandlerFunc(s.healthz))
	s.handle("GET", "/readyz", http.HandlerFunc(s.readyz))
	s.handle("GET", "/api/v1/auth/providers", http.HandlerFunc(s.providers))
	s.handle("GET", "/api/v1/about", http.HandlerFunc(s.aboutInfo))
	s.handle("GET", "/api/v1/me", s.secured(scopeSelf, s.me))
	s.handle("DELETE", "/api/v1/sessions/current", s.secured(scopeSelf, s.deleteSession))
	s.handle("GET", "/api/v1/access", s.secured(scopeSelf, s.myAccess))
	s.handle("POST", "/api/v1/access/request", s.secured(scopeSelf, s.requestAccess))
	s.handle("POST", "/api/v1/access/terms", s.secured(scopeSelf, s.acceptTerms))
	s.handle("GET", "/api/v1/system", s.secured(scopeAdmin, func(w http.ResponseWriter, r *http.Request, _ principal) {
		writeJSON(w, http.StatusOK, ReadSystemStats())
	}))
	s.handle("GET", "/api/v1/channels", s.secured(scopeRead, s.listChannels))
	s.handle("GET", "/api/v1/channels/{id}", s.onChannel(scopeRead, s.getChannel))
	s.handle("GET", "/api/v1/channels/{id}/status", s.onChannel(scopeRead, s.status))
	s.handle("GET", "/api/v1/channels/{id}/rates", s.onChannel(scopeRead, s.rates))
	s.handle("GET", "/api/v1/channels/{id}/history", s.onChannel(scopeRead, s.history))
	s.handle("GET", "/api/v1/channels/{id}/preview", s.onChannel(scopeRead, s.preview))
	s.handle("POST", "/api/v1/channels/{id}/output", s.onChannel(scopeControl, s.startOutput))
	s.handle("DELETE", "/api/v1/channels/{id}/output", s.onChannel(scopeControl, s.stopOutput))
	s.handle("POST", "/api/v1/channels/{id}/output/add-time", s.onChannel(scopeControl, s.addOutageTime))
	s.handle("GET", "/api/v1/channels/{id}/settings", s.onChannel(scopeRead, s.getSettings))
	s.handle("PUT", "/api/v1/channels/{id}/settings", s.onChannel(scopeManage, s.putSettings))
	s.handle("GET", "/api/v1/channels/{id}/obs-settings", s.onChannel(scopeManage, s.obsSettings))
	s.handle("PUT", "/api/v1/channels/{id}/fallback/manual", s.onChannel(scopeControl, s.putFallback))
	s.handle("DELETE", "/api/v1/channels/{id}/fallback", s.onChannel(scopeManage, s.deleteFallback))
	s.handle("POST", "/api/v1/channels/{id}/fallback/black", s.onChannel(scopeManage, s.prepareBlack))
	s.handle("POST", "/api/v1/channels/{id}/fallback/image", s.onChannel(scopeManage, s.prepareImage))
	s.handle("POST", "/api/v1/channels/{id}/fallback/video", s.onChannel(scopeManage, s.prepareVideo))
	s.handle("GET", "/api/v1/channels/{id}/fallback/video", s.onChannel(scopeManage, s.downloadVideo))
	// A dock can answer a request for its own channel, so a connection waiting for approval is
	// answered from inside OBS (it can start and stop the stream already).
	s.handle("GET", "/api/v1/channels/{id}/addresses", s.onChannel(scopeControl, s.listAddresses))
	s.handle("POST", "/api/v1/channels/{id}/addresses/{addr}/approve", s.onChannel(scopeControl, s.approveAddress))
	s.handle("DELETE", "/api/v1/channels/{id}/addresses/{addr}", s.onChannel(scopeControl, s.removeAddress))
	s.handle("POST", "/api/v1/channels/{id}/fallback/recording", s.onChannel(scopeManage, s.startRecording))
	s.handle("DELETE", "/api/v1/channels/{id}/fallback/recording", s.onChannel(scopeManage, s.cancelRecording))
	s.handle("GET", "/api/v1/channels/{id}/relay-key", s.onChannel(scopeManage, s.getRelayKey))
	s.handle("POST", "/api/v1/channels/{id}/relay-key", s.onChannel(scopeManage, s.resetRelayKey))
	s.handle("GET", "/api/v1/channels/{id}/dock", s.onChannel(scopeManage, s.getDock))
	s.handle("POST", "/api/v1/channels/{id}/dock", s.onChannel(scopeManage, s.resetDock))
	s.handle("GET", "/api/v1/admin/channels", s.secured(scopeAdmin, s.adminChannels))
	s.handle("GET", "/api/v1/admin/metrics", s.secured(scopeAdmin, s.adminMetrics))
	s.handle("GET", "/api/v1/admin/sessions", s.secured(scopeAdmin, s.adminSessions))
	s.handle("GET", "/api/v1/admin/logs", s.secured(scopeAdmin, s.adminLogs))
	s.handle("GET", "/api/v1/admin/users", s.secured(scopeAdmin, s.adminUsers))
	s.handle("DELETE", "/api/v1/admin/users/{userId}/sessions", s.secured(scopeAdmin, s.adminSignOutUser))
	s.handle("GET", "/api/v1/admin/access", s.secured(scopeAdmin, s.adminAccess))
	s.handle("POST", "/api/v1/admin/access/{userId}/approve", s.secured(scopeAdmin, s.decideAccess("approve")))
	s.handle("POST", "/api/v1/admin/access/{userId}/deny", s.secured(scopeAdmin, s.decideAccess("deny")))
	s.handle("POST", "/api/v1/admin/access/{userId}/revoke", s.secured(scopeAdmin, s.decideAccess("revoke")))
}

// EnableAccounts turns on "sign in with Twitch": the login routes, the code
// exchange and the account endpoints. secureCookies should be true when the
// relay is served over https.
func (s *Server) EnableAccounts(svc *twitchauth.Service, secureCookies bool) {
	s.accounts = svc
	svc.Register(func(pattern string, h http.HandlerFunc) {
		s.handle("GET", pattern, s.rateLimited(h))
	}, secureCookies)
	s.handle("POST", "/api/v1/sessions", s.rateLimited(http.HandlerFunc(s.createSession)))
	s.handle("POST", "/api/v1/me/twitch/connect", s.secured(scopeManage, s.connectTwitch))
	s.handle("DELETE", "/api/v1/me/twitch", s.secured(scopeManage, s.disconnectTwitch))
	s.handle("POST", "/api/v1/me/twitch/check", s.secured(scopeManage, s.checkTwitch))
	s.handle("GET", "/api/v1/users/{userId}/avatar", s.secured(scopeSelf, s.userAvatar))
	s.handle("DELETE", "/api/v1/admin/users/{userId}/twitch", s.secured(scopeAdmin, s.adminDisconnectUser))
}

// Handler returns the HTTP handler: request id, security headers, body limit,
// and JSON problem responses for unknown routes and methods.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id))
		h := w.Header()
		h.Set("X-Request-Id", id)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		csp := "default-src 'none'; frame-ancestors 'none'"
		if isUIPath(r.URL.Path) {
			csp = uiContentSecurityPolicy
		}
		h.Set("Content-Security-Policy", csp)
		_, pattern := s.mux.Handler(r)
		if pattern == "" {
			s.notMatched(w, r)
			return
		}
		limit := int64(64 << 10)
		switch pattern {
		case "POST /api/v1/channels/{id}/fallback/image":
			limit = maxImageUpload + 1<<10 // a picture or a video upload is a large request
		case "POST /api/v1/channels/{id}/fallback/video":
			limit = maxVideoUpload + 1<<10
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		s.mux.ServeHTTP(w, r)
	})
}

// probeWriter captures the status and Allow header the mux would send for an
// unmatched request, so the response can be rewritten as a problem document.
type probeWriter struct {
	h      http.Header
	status int
}

func (p *probeWriter) Header() http.Header         { return p.h }
func (p *probeWriter) WriteHeader(code int)        { p.status = code }
func (p *probeWriter) Write(b []byte) (int, error) { return len(b), nil }

func (s *Server) notMatched(w http.ResponseWriter, r *http.Request) {
	h, _ := s.mux.Handler(r)
	probe := &probeWriter{h: http.Header{}, status: http.StatusNotFound}
	h.ServeHTTP(probe, r)
	if probe.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", probe.h.Get("Allow"))
		fail(w, r, http.StatusMethodNotAllowed, codeMethodNotAllowed, "this method is not supported here")
		return
	}
	fail(w, r, http.StatusNotFound, codeNotFound, "there is nothing at this address")
}

// NewHTTPServer wraps the handler with conservative timeouts.
func (s *Server) NewHTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// --------------------------------------------------------------- auth --

func bearer(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return tok, ok && tok != ""
}

// authenticate resolves the request's bearer token to a principal.
func (s *Server) authenticate(r *http.Request) (principal, bool) {
	tok, ok := bearer(r)
	if !ok {
		return principal{}, false
	}
	sum := sha256.Sum256([]byte(tok))
	if subtle.ConstantTimeCompare(sum[:], s.tokenHash[:]) == 1 {
		return principal{kind: "admin", scopes: scopeAll, token: tok}, true
	}
	if strings.HasPrefix(tok, "lsd_") {
		if d, ok := s.docks.Lookup(tok); ok {
			return principal{kind: "dock", userID: d.OwnerID, channel: d.Channel, scopes: scopeRead | scopeControl | scopeSelf, token: tok}, true
		}
		return principal{}, false
	}
	if s.accounts != nil {
		if sess, ok := s.accounts.Session(tok); ok {
			sc := scopeUser
			if s.admins[sess.UserID] {
				sc = scopeAll
			} else if !s.accessFor(sess.UserID, time.Now()).hasAccess() {
				sc = scopeSelf // signed in, but not (yet) allowed to use the relay: only their own access page
			}
			return principal{kind: "twitch", userID: sess.UserID, login: sess.Login, scopes: sc, token: tok}, true
		}
	}
	return principal{}, false
}

func (p principal) canAccess(e ChannelEntry) bool {
	if p.scopes&scopeAdmin != 0 {
		return true // the admin token and configured admin accounts reach every channel
	}
	switch p.kind {
	case "twitch":
		return e.OwnerTwitchID != "" && e.OwnerTwitchID == p.userID
	case "dock":
		if e.Channel.ID() != p.channel {
			return false
		}
		// A link made by a Twitch user stops working if they no longer own the channel.
		return p.userID == "" || e.OwnerTwitchID == p.userID
	}
	return false
}

// secured requires a valid credential with the given scope. Failed attempts
// are rate limited per address.
func (s *Server) secured(sc scope, next func(http.ResponseWriter, *http.Request, principal)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		if !s.failLim.available(ip) {
			w.Header().Set("Retry-After", "30")
			fail(w, r, http.StatusTooManyRequests, codeRateLimited, "too many failed sign-ins; wait a moment")
			return
		}
		p, ok := s.authenticate(r)
		if !ok {
			s.failLim.spend(ip)
			challenge := `Bearer realm="luuna-stream-relay"`
			if _, had := bearer(r); had {
				challenge += `, error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			fail(w, r, http.StatusUnauthorized, codeUnauthorized, "send a valid bearer token")
			return
		}
		if p.scopes&sc != sc {
			fail(w, r, http.StatusForbidden, codeForbidden, "this sign-in is not allowed to do that")
			return
		}
		next(w, r, p)
	})
}

type channelHandler func(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal)

// onChannel is secured plus the channel in the path. A channel the credential
// cannot reach looks the same as one that does not exist.
func (s *Server) onChannel(sc scope, next channelHandler) http.Handler {
	return s.secured(sc, func(w http.ResponseWriter, r *http.Request, p principal) {
		e, ok := s.reg.Get(r.PathValue("id"))
		if ok && p.scopes&scopeAdmin == 0 && !s.reg.Enabled(r.PathValue("id")) {
			ok = false // a channel that was switched off is not there for its owner
		}
		if !ok || !p.canAccess(e) {
			fail(w, r, http.StatusNotFound, codeNotFound, "unknown channel")
			return
		}
		next(w, r, e, p)
	})
}

// rateLimited limits a public route per address.
func (s *Server) rateLimited(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.loginLim.allow(s.clientIP(r)) {
			w.Header().Set("Retry-After", "30")
			fail(w, r, http.StatusTooManyRequests, codeRateLimited, "too many attempts; wait a moment")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ------------------------------------------------------------- health --

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

// readyz reports whether every channel's loop is answering.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	for id, e := range s.reg.All() {
		if _, err := e.Channel.Status(); err != nil {
			s.log.Warn("not ready", "channel", id, "error", err.Error())
			fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "a channel is not responding")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// providers tells the sign-in page what to offer. The admin token is for
// scripts and break-glass use, so it is only offered as a form when there is no
// Twitch sign-in at all.
func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"twitch": s.accounts != nil, "tokenLogin": s.accounts == nil})
}
