// Package faketwitch is a local stand-in for the parts of Twitch the relay's
// account login uses: the OAuth authorize/token/userinfo/revoke endpoints and
// the Get Stream Key API. It exists for tests and the local demo only. It
// issues synthetic tokens and synthetic stream keys and never contacts any
// external service.
//
// It follows the documented behaviour: authorization codes are single use,
// access tokens expire, refresh tokens rotate on every refresh, and the stream
// key is only returned to a user access token that carries the
// channel:read:stream_key scope for that same user.
package faketwitch

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// User is a synthetic Twitch account.
type User struct {
	ID    string
	Login string
	// DisplayName defaults to the login with a capital first letter.
	DisplayName string
	// StreamKey is returned by Get Stream Key. Left empty, a synthetic one is
	// generated.
	StreamKey string
}

// Options configure the fake.
type Options struct {
	ClientID     string
	ClientSecret string
	// RedirectURL is the only redirect URI the fake accepts (exact match).
	RedirectURL string
	Users       []User
	// LoginAs is the user ID the (simulated) person logs in as. Empty means the
	// first user.
	LoginAs string
}

type grant struct {
	id     string // one authorization: the tokens made from it share it
	userID string
	scopes []string
}

// Server is the fake. Its zero value is not usable; use New.
type Server struct {
	opt Options

	mu        sync.Mutex
	codes     map[string]grant // authorization code -> grant
	access    map[string]grant // access token -> grant
	refresh   map[string]grant // refresh token -> grant
	users     map[string]*User
	denyNext  bool
	loginAs   string
	keyCalls  int
	refreshes int
	revokes   int
}

// New returns a fake with the given options.
func New(opt Options) *Server {
	s := &Server{
		opt:     opt,
		codes:   map[string]grant{},
		access:  map[string]grant{},
		refresh: map[string]grant{},
		users:   map[string]*User{},
	}
	for i := range opt.Users {
		u := opt.Users[i]
		if u.StreamKey == "" {
			u.StreamKey = "live_" + u.ID + "_" + randHex(8)
		}
		s.users[u.ID] = &u
		if s.loginAs == "" {
			s.loginAs = u.ID
		}
	}
	if opt.LoginAs != "" {
		s.loginAs = opt.LoginAs
	}
	return s
}

// Handler serves the fake endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth2/authorize", s.authorize)
	mux.HandleFunc("POST /oauth2/token", s.token)
	mux.HandleFunc("GET /oauth2/userinfo", s.userinfo)
	mux.HandleFunc("POST /oauth2/revoke", s.revoke)
	mux.HandleFunc("GET /helix/streams/key", s.streamKey)
	mux.HandleFunc("GET /helix/users", s.helixUsers)
	mux.HandleFunc("GET /avatar/{file}", s.avatar)
	return mux
}

// StreamKeyOf returns the synthetic key of a user (for assertions only).
func (s *Server) StreamKeyOf(userID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[userID]; u != nil {
		return u.StreamKey
	}
	return ""
}

// SetLoginAs chooses which user the next login signs in as.
func (s *Server) SetLoginAs(userID string) {
	s.mu.Lock()
	s.loginAs = userID
	s.mu.Unlock()
}

// DenyNextLogin makes the next authorize request end with access_denied, as if
// the person pressed Cancel.
func (s *Server) DenyNextLogin() {
	s.mu.Lock()
	s.denyNext = true
	s.mu.Unlock()
}

// ExpireAccessTokens invalidates every access token (as the 4-hour expiry
// would). Refresh tokens still work.
func (s *Server) ExpireAccessTokens() {
	s.mu.Lock()
	s.access = map[string]grant{}
	s.mu.Unlock()
}

// RevokeUser invalidates all tokens of a user (as "disconnect app" on Twitch
// or a password change would).
func (s *Server) RevokeUser(userID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, g := range s.access {
		if g.userID == userID {
			delete(s.access, k)
		}
	}
	for k, g := range s.refresh {
		if g.userID == userID {
			delete(s.refresh, k)
		}
	}
}

// Counts reports how many stream key reads, refreshes and revocations were
// served.
func (s *Server) Counts() (keyReads, refreshes, revokes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keyCalls, s.refreshes, s.revokes
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != s.opt.ClientID || q.Get("redirect_uri") != s.opt.RedirectURL || q.Get("response_type") != "code" {
		http.Error(w, "invalid authorize request", http.StatusBadRequest)
		return
	}
	redirect, err := url.Parse(s.opt.RedirectURL)
	if err != nil {
		http.Error(w, "bad redirect", http.StatusInternalServerError)
		return
	}
	rq := redirect.Query()
	if st := q.Get("state"); st != "" {
		rq.Set("state", st)
	}
	s.mu.Lock()
	deny := s.denyNext
	s.denyNext = false
	userID := s.loginAs
	var code string
	if !deny {
		code = randToken()
		s.codes[code] = grant{id: randToken(), userID: userID, scopes: strings.Fields(q.Get("scope"))}
	}
	s.mu.Unlock()
	if deny {
		rq.Set("error", "access_denied")
		rq.Set("error_description", "The user denied you access")
	} else {
		rq.Set("code", code)
	}
	redirect.RawQuery = rq.Encode()
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

type tokenResponse struct {
	AccessToken  string   `json:"access_token"`
	ExpiresIn    int      `json:"expires_in"`
	RefreshToken string   `json:"refresh_token"`
	Scope        []string `json:"scope"`
	TokenType    string   `json:"token_type"`
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeErr(w, http.StatusBadRequest, "bad form")
		return
	}
	if r.PostForm.Get("client_id") != s.opt.ClientID || r.PostForm.Get("client_secret") != s.opt.ClientSecret {
		writeErr(w, http.StatusBadRequest, "invalid client")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var g grant
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		var ok bool
		g, ok = s.codes[r.PostForm.Get("code")]
		if !ok || r.PostForm.Get("redirect_uri") != s.opt.RedirectURL {
			writeErr(w, http.StatusBadRequest, "Invalid authorization code")
			return
		}
		delete(s.codes, r.PostForm.Get("code"))
	case "refresh_token":
		old := r.PostForm.Get("refresh_token")
		var ok bool
		g, ok = s.refresh[old]
		if !ok {
			writeErr(w, http.StatusBadRequest, "Invalid refresh token")
			return
		}
		delete(s.refresh, old) // rotation: the old token stops working
		s.refreshes++
	default:
		writeErr(w, http.StatusBadRequest, "unsupported grant_type")
		return
	}
	resp := tokenResponse{AccessToken: randToken(), ExpiresIn: 14400, RefreshToken: randToken(), Scope: g.scopes, TokenType: "bearer"}
	s.access[resp.AccessToken] = g
	s.refresh[resp.RefreshToken] = g
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) bearer(r *http.Request) (grant, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return grant{}, false
	}
	g, ok := s.access[tok]
	return g, ok
}

func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.bearer(r)
	if !ok || !has(g.scopes, "openid") {
		writeErr(w, http.StatusUnauthorized, "Invalid OAuth token")
		return
	}
	u := s.users[g.userID]
	writeJSON(w, http.StatusOK, map[string]string{"sub": u.ID, "preferred_username": u.Login})
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != s.opt.ClientID {
		writeErr(w, http.StatusNotFound, "client does not exist")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.access[r.PostForm.Get("token")]
	if !ok {
		writeErr(w, http.StatusBadRequest, "Invalid token")
		return
	}
	// Revoking an access token also ends the grant it came from: that grant's refresh tokens die
	// (another authorization of the same user, such as a later Connect Twitch, is not touched).
	for k, rg := range s.refresh {
		if rg.id == g.id {
			delete(s.refresh, k)
		}
	}
	delete(s.access, r.PostForm.Get("token"))
	s.revokes++
	w.WriteHeader(http.StatusOK)
}

func (s *Server) streamKey(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.bearer(r)
	if !ok || r.Header.Get("Client-Id") != s.opt.ClientID || !has(g.scopes, "channel:read:stream_key") || r.URL.Query().Get("broadcaster_id") != g.userID {
		writeErr(w, http.StatusUnauthorized, "Invalid OAuth token")
		return
	}
	s.keyCalls++
	writeJSON(w, http.StatusOK, map[string]any{"data": []map[string]string{{"stream_key": s.users[g.userID].StreamKey}}})
}

func (s *Server) helixUsers(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.bearer(r)
	if !ok || r.Header.Get("Client-Id") != s.opt.ClientID || r.URL.Query().Get("id") != g.userID {
		writeErr(w, http.StatusUnauthorized, "Invalid OAuth token")
		return
	}
	u := s.users[g.userID]
	name := u.DisplayName
	if name == "" && u.Login != "" {
		name = strings.ToUpper(u.Login[:1]) + u.Login[1:]
	}
	scheme := "http://"
	writeJSON(w, http.StatusOK, map[string]any{"data": []map[string]string{{
		"id": u.ID, "login": u.Login, "display_name": name,
		"profile_image_url": scheme + r.Host + "/avatar/" + u.ID + ".png",
	}}})
}

// avatar serves a small generated PNG so the pages can show a picture without
// any outside request.
func (s *Server) avatar(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(r.PathValue("file"), ".png")
	s.mu.Lock()
	_, ok := s.users[id]
	s.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	// Colour derived from the id; a filled circle on transparent.
	var seed byte
	for _, c := range []byte(id) {
		seed += c * 37
	}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	col := color.RGBA{R: 80 + seed%140, G: 60 + (seed*3)%140, B: 160 + seed%90, A: 255}
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			if (x-32)*(x-32)+(y-32)*(y-32) <= 30*30 {
				img.Set(x, y, col)
			}
		}
	}
	w.Header().Set("Content-Type", "image/png")
	_ = png.Encode(w, img)
}

func has(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": http.StatusText(code), "status": code, "message": msg})
}

func randToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
