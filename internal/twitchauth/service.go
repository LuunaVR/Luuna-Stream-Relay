package twitchauth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Errors returned by the service (safe to show to the user).
var (
	ErrNotAllowedUser = errors.New("this Twitch account is not allowed to use this relay")
	ErrBadLogin       = errors.New("the login could not be completed")
	ErrLoginExpired   = errors.New("the login took too long or was already used; try again")
	ErrMissingScope   = errors.New("Twitch did not grant the permission to read the stream key")
	ErrWrongAccount   = errors.New("Twitch signed in as a different account than the one on this relay")
)

const (
	pendingTTL   = 10 * time.Minute
	maxPending   = 500
	loginCodeTTL = 60 * time.Second
	// accessMargin renews an access token this long before it expires.
	accessMargin = time.Minute
)

// Options configure a Service.
type Options struct {
	Client   *Client
	Store    *Store
	Sessions *Sessions
	// Allowed decides which Twitch accounts may log in. The relay is private:
	// only accounts it was told about get in.
	Allowed func(userID string) bool
	Log     *slog.Logger
	// Now is overridable in tests.
	Now func() time.Time
}

type cachedAccess struct {
	token   string
	expires time.Time
}

type loginCode struct {
	token   string
	login   string
	userID  string
	expires time.Time
}

// Service runs logins and keeps each user's Twitch tokens current.
type Service struct {
	o   Options
	now func() time.Time

	mu      sync.Mutex
	pending map[string]pendingLogin // anti-forgery states awaiting the callback
	secure  bool                    // the state cookie is marked Secure (https)
	codes   map[string]loginCode    // one-time codes the page trades for a session
	access  map[string]cachedAccess
	avatars map[string]cachedAvatar
	locks   map[string]*sync.Mutex // one refresh at a time per user
}

// NewService returns a service.
func NewService(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Service{
		o:       o,
		now:     o.Now,
		pending: map[string]pendingLogin{},
		codes:   map[string]loginCode{},
		access:  map[string]cachedAccess{},
		avatars: map[string]cachedAvatar{},
		locks:   map[string]*sync.Mutex{},
	}
}

// pendingLogin is an anti-forgery state waiting for its callback.
type pendingLogin struct {
	exp time.Time
	// connectFor is the user a "connect Twitch" flow is for (the signed-in user
	// who asked for it); empty for a plain sign-in.
	connectFor string
}

// Outcome is what a finished callback means for the page.
type Outcome struct {
	Connect bool   // the flow was "connect Twitch", not a sign-in
	Code    string // sign-in only: the one-time code the page trades for a session
}

// BeginLogin starts a sign-in: the browser is sent to Twitch to prove who it
// is. Only identity is asked for; signing in never gives the relay access to
// the stream key. The returned state must come back in the callback and in a
// cookie set on this browser (see StateCookie).
func (s *Service) BeginLogin() (state, redirectURL string, err error) {
	return s.begin("", ScopeOpenID)
}

// BeginConnect starts "connect Twitch" for a signed-in user: the same Twitch
// page, asking in addition for permission to read the stream key (which the
// relay uses when the stream starts, and never stores).
func (s *Service) BeginConnect(userID string) (state, redirectURL string, err error) {
	if userID == "" {
		return "", "", errors.New("twitch: no user to connect")
	}
	return s.begin(userID, ScopeOpenID, ScopeStreamKey)
}

func (s *Service) begin(connectFor string, scopes ...string) (state, redirectURL string, err error) {
	state, err = randomToken()
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	if len(s.pending) >= maxPending {
		return "", "", errors.New("too many logins in progress; try again in a minute")
	}
	s.pending[state] = pendingLogin{exp: s.now().Add(pendingTTL), connectFor: connectFor}
	return state, s.o.Client.AuthorizeURL(state, scopes...), nil
}

// StateCookie ties a flow to the browser that started it.
func (s *Service) StateCookie(state string) *http.Cookie {
	return &http.Cookie{
		Name: stateCookie, Value: state, Path: "/auth/twitch/", MaxAge: int(pendingTTL / time.Second),
		HttpOnly: true, Secure: s.secure, SameSite: http.SameSiteLaxMode,
	}
}

// takePending uses up a state: it works once, even when the flow then fails.
func (s *Service) takePending(state string) (pendingLogin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[state]
	delete(s.pending, state)
	return p, ok
}

// Complete finishes a flow: it checks the state against the cookie, exchanges the
// code, confirms who it is and applies the allowlist.
//
//   - A sign-in opens a relay session and returns a one-time code the page trades
//     for the session token. It keeps the person's name and picture, and keeps no
//     Twitch token at all.
//   - Connect Twitch (started by a signed-in user) must come back as that same
//     account; it stores the refresh token so the stream key can be fetched when
//     a stream starts. It opens no new session.
//
// A connection that already exists survives a later sign-in.
func (s *Service) Complete(ctx context.Context, code, state, cookieState string) (Outcome, error) {
	p, ok := s.takePending(state)
	out := Outcome{Connect: p.connectFor != ""}
	if !ok || !p.exp.After(s.now()) {
		return out, ErrLoginExpired
	}
	if state == "" || cookieState != state {
		return out, ErrBadLogin
	}
	tok, err := s.o.Client.Exchange(ctx, code)
	if err != nil {
		s.o.Log.Warn("twitch login: code exchange failed", "error", err.Error())
		return out, ErrBadLogin
	}
	if !hasScope(tok.Scopes, ScopeOpenID) || (out.Connect && !hasScope(tok.Scopes, ScopeStreamKey)) {
		go s.revokeQuietly(tok.Access)
		return out, ErrMissingScope
	}
	id, err := s.o.Client.UserInfo(ctx, tok.Access)
	if err != nil {
		s.o.Log.Warn("twitch login: could not read the account", "error", err.Error())
		return out, ErrBadLogin
	}
	if out.Connect && id.UserID != p.connectFor {
		go s.revokeQuietly(tok.Access)
		return out, ErrWrongAccount
	}
	// Display name and picture are nice to have; a failure here never blocks a login.
	prof, _ := s.o.Client.Profile(ctx, tok.Access, id.UserID)
	if !s.o.Allowed(id.UserID) {
		s.o.Log.Warn("twitch login refused: account not allowed", "twitch_user", id.UserID)
		// The login is not completed, so Twitch is told to forget the grant.
		go s.revokeQuietly(tok.Access)
		return out, ErrNotAllowedUser
	}
	acct, _ := s.o.Store.Load(id.UserID) // keep what is known: a connection must survive a later sign-in
	acct.UserID, acct.Login = id.UserID, id.Login
	if prof.DisplayName != "" || prof.PictureURL != "" {
		acct.DisplayName, acct.PictureURL = prof.DisplayName, prof.PictureURL
	}
	if out.Connect {
		acct.RefreshToken, acct.LinkedAt = tok.Refresh, s.now()
	}
	if err := s.o.Store.Save(acct); err != nil {
		s.o.Log.Error("twitch login: cannot save the account", "error", err.Error())
		return out, ErrBadLogin
	}
	if out.Connect {
		s.mu.Lock()
		s.access[id.UserID] = cachedAccess{token: tok.Access, expires: s.now().Add(tok.ExpiresIn)}
		s.mu.Unlock()
		s.o.Log.Info("twitch connected", "twitch_user", id.UserID, "login", id.Login)
		return out, nil
	}
	// A sign-in only needed to know who it is: its token is not kept.
	go s.revokeQuietly(tok.Access)
	session, err := s.o.Sessions.Create(id.UserID, id.Login)
	if err != nil {
		return out, ErrBadLogin
	}
	oneTime, err := randomToken()
	if err != nil {
		return out, ErrBadLogin
	}
	s.mu.Lock()
	s.codes[oneTime] = loginCode{token: session, login: id.Login, userID: id.UserID, expires: s.now().Add(loginCodeTTL)}
	s.mu.Unlock()
	s.o.Log.Info("signed in", "twitch_user", id.UserID, "login", id.Login)
	out.Code = oneTime
	return out, nil
}

// RedeemLoginCode trades the one-time code for the session token. A code works
// once.
func (s *Service) RedeemLoginCode(code string) (token string, id Identity, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, found := s.codes[code]
	delete(s.codes, code)
	if !found || !c.expires.After(s.now()) {
		return "", Identity{}, false
	}
	return c.token, Identity{UserID: c.userID, Login: c.login}, true
}

// Info is what the pages may show about a connected user.
type Info struct {
	UserID      string
	Login       string
	DisplayName string
	LinkedAt    time.Time
	HasPicture  bool
	Sessions    int
	Connected   bool // the stream key can be fetched (Twitch is connected)
}

// Accounts lists every user who has signed in (no credentials).
func (s *Service) Accounts() []Info {
	var out []Info
	for _, a := range s.o.Store.List() {
		out = append(out, Info{UserID: a.UserID, Login: a.Login, DisplayName: a.DisplayName, LinkedAt: a.LinkedAt, HasPicture: a.PictureURL != "", Sessions: s.o.Sessions.Count(a.UserID), Connected: a.Connected})
	}
	return out
}

// DisplayName returns the user's Twitch display name (login name if unknown).
func (s *Service) DisplayName(userID string) string {
	a, err := s.o.Store.Load(userID)
	if err != nil {
		return ""
	}
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return a.Login
}

// SignOutEverywhere ends all of a user's browser sessions (the Twitch
// connection stays).
func (s *Service) SignOutEverywhere(userID string) { s.o.Sessions.DeleteUser(userID) }

const avatarTTL = 6 * time.Hour

type cachedAvatar struct {
	data    []byte
	ctype   string
	fetched time.Time
}

// Avatar returns the user's profile picture, fetched from Twitch on first use
// and cached in memory. An account saved before pictures were read gets its
// profile filled in here.
func (s *Service) Avatar(ctx context.Context, userID string) ([]byte, string, error) {
	s.mu.Lock()
	if c, ok := s.avatars[userID]; ok && s.now().Sub(c.fetched) < avatarTTL {
		s.mu.Unlock()
		return c.data, c.ctype, nil
	}
	s.mu.Unlock()
	acct, err := s.o.Store.Load(userID)
	if err != nil {
		return nil, "", err
	}
	if acct.PictureURL == "" {
		lock := s.userLock(userID)
		lock.Lock()
		access, err := s.accessLocked(ctx, userID)
		if err == nil {
			if prof, perr := s.o.Client.Profile(ctx, access, userID); perr == nil && prof.PictureURL != "" {
				if fresh, lerr := s.o.Store.Load(userID); lerr == nil {
					fresh.PictureURL, fresh.DisplayName = prof.PictureURL, prof.DisplayName
					_ = s.o.Store.Save(fresh)
					acct = fresh
				}
			}
		}
		lock.Unlock()
		if acct.PictureURL == "" {
			return nil, "", errors.New("twitch: no profile picture")
		}
	}
	data, ctype, err := s.o.Client.FetchAvatar(ctx, acct.PictureURL)
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	s.avatars[userID] = cachedAvatar{data: data, ctype: ctype, fetched: s.now()}
	s.mu.Unlock()
	return data, ctype, nil
}

// Session returns the session behind a relay token.
func (s *Service) Session(token string) (Session, bool) { return s.o.Sessions.Lookup(token) }

// Logout ends one browser session. The Twitch connection stays.
func (s *Service) Logout(token string) { s.o.Sessions.Delete(token) }

// Connected reports whether Twitch is connected for the user (a refresh token
// is stored), and the login name it was linked with.
func (s *Service) Connected(userID string) (login string, ok bool) {
	a, err := s.o.Store.Load(userID)
	if err != nil || a.RefreshToken == "" {
		return "", false
	}
	return a.Login, true
}

// Disconnect forgets the user's Twitch connection: it asks Twitch to revoke the
// grant (best effort) and deletes the stored token. The user stays signed in,
// their dock link and relay key stay, and a stream that is already running goes
// on (it has its key); they can connect again at any time.
func (s *Service) Disconnect(ctx context.Context, userID string) error {
	lock := s.userLock(userID)
	lock.Lock()
	defer lock.Unlock()
	if access, err := s.accessLocked(ctx, userID); err == nil {
		if err := s.o.Client.Revoke(ctx, access); err != nil {
			s.o.Log.Warn("twitch disconnect: revoke failed (the saved login is deleted anyway)", "twitch_user", userID, "error", err.Error())
		}
	}
	s.mu.Lock()
	delete(s.access, userID)
	delete(s.avatars, userID)
	s.mu.Unlock()
	if err := s.forgetConnection(userID); err != nil {
		return err
	}
	s.o.Log.Info("twitch disconnected", "twitch_user", userID)
	return nil
}

// forgetConnection deletes the stored refresh token but keeps who the user is.
func (s *Service) forgetConnection(userID string) error {
	a, err := s.o.Store.Load(userID)
	if err != nil {
		return err
	}
	a.RefreshToken, a.LinkedAt = "", time.Time{}
	return s.o.Store.Save(a)
}

// StreamKey fetches the user's stream key from Twitch. It refreshes the
// access token when needed (once), and never stores or logs the key.
func (s *Service) StreamKey(ctx context.Context, userID string) (string, error) {
	lock := s.userLock(userID)
	lock.Lock()
	defer lock.Unlock()
	access, err := s.accessLocked(ctx, userID)
	if err != nil {
		return "", err
	}
	key, err := s.o.Client.StreamKey(ctx, access, userID)
	if errors.Is(err, ErrUnauthorized) {
		// Expired or revoked early: refresh once and retry.
		s.mu.Lock()
		delete(s.access, userID)
		s.mu.Unlock()
		if access, err = s.accessLocked(ctx, userID); err != nil {
			return "", err
		}
		key, err = s.o.Client.StreamKey(ctx, access, userID)
		if errors.Is(err, ErrUnauthorized) {
			return "", ErrInvalidGrant
		}
	}
	return key, err
}

// CheckKey confirms that the saved login works and that Twitch hands out the
// stream key. The key is discarded: nothing is started, stored or shown.
func (s *Service) CheckKey(ctx context.Context, userID string) error {
	_, err := s.StreamKey(ctx, userID)
	return err
}

// accessLocked returns a valid access token, refreshing if needed. The caller
// holds the user's lock, so only one refresh runs per user: Twitch rotates the
// refresh token, and two parallel refreshes would invalidate each other.
func (s *Service) accessLocked(ctx context.Context, userID string) (string, error) {
	s.mu.Lock()
	c, ok := s.access[userID]
	s.mu.Unlock()
	if ok && c.expires.After(s.now().Add(accessMargin)) {
		return c.token, nil
	}
	acct, err := s.o.Store.Load(userID)
	if err != nil {
		return "", err
	}
	if acct.RefreshToken == "" {
		return "", ErrNoAccount // signed in, but Twitch is not connected
	}
	tok, err := s.o.Client.Refresh(ctx, acct.RefreshToken)
	if errors.Is(err, ErrInvalidGrant) {
		// The saved login is dead (disconnected on Twitch, password change).
		// Forget the connection so the page asks for a reconnect instead of
		// retrying; the user stays signed in.
		_ = s.forgetConnection(userID)
		s.o.Log.Warn("twitch login no longer valid; reconnect needed", "twitch_user", userID)
		return "", ErrInvalidGrant
	}
	if err != nil {
		return "", err
	}
	// Save the rotated refresh token before using the new access token.
	acct.RefreshToken = tok.Refresh
	if err := s.o.Store.Save(acct); err != nil {
		s.o.Log.Error("twitch: cannot save the renewed login", "twitch_user", userID, "error", err.Error())
		return "", errors.New("twitch: cannot save the renewed login")
	}
	s.mu.Lock()
	s.access[userID] = cachedAccess{token: tok.Access, expires: s.now().Add(tok.ExpiresIn)}
	s.mu.Unlock()
	return tok.Access, nil
}

func (s *Service) userLock(userID string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.locks[userID]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[userID] = l
	}
	return l
}

func (s *Service) revokeQuietly(access string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.o.Client.Revoke(ctx, access)
}

func (s *Service) pruneLocked() {
	now := s.now()
	for k, p := range s.pending {
		if !p.exp.After(now) {
			delete(s.pending, k)
		}
	}
	for k, c := range s.codes {
		if !c.expires.After(now) {
			delete(s.codes, k)
		}
	}
}

func hasScope(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
