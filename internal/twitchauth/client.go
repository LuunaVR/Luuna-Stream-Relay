// Package twitchauth implements "log in with Twitch" for the relay: the OAuth
// client, an encrypted store for each user's refresh token, and the relay's own
// login sessions.
//
// Design rules:
//   - The relay stores a refresh token, never the stream key. The key is fetched
//     from Twitch when a session starts, held in memory, and never logged.
//   - Refresh tokens are encrypted at rest (AES-256-GCM) with a key that lives
//     outside the data directory.
//   - Error values never contain tokens, codes, secrets or response bodies.
package twitchauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Scopes requested at login: identity, and permission to read the stream key.
const (
	ScopeOpenID    = "openid"
	ScopeStreamKey = "channel:read:stream_key"
)

// Errors returned by the client. They are safe to show to the user.
var (
	// ErrInvalidGrant means Twitch no longer accepts the saved login; the user
	// has to connect Twitch again.
	ErrInvalidGrant = errors.New("Twitch no longer accepts the saved login")
	// ErrUnauthorized means an access token was rejected (expired or revoked).
	ErrUnauthorized = errors.New("Twitch rejected the access token")
	// ErrNotAllowed means Twitch refused to give out the stream key.
	ErrNotAllowed = errors.New("Twitch refused to provide the stream key")
)

const (
	twitchIDBase  = "https://id.twitch.tv"
	twitchAPIBase = "https://api.twitch.tv"
	maxBody       = 64 << 10
)

// ClientConfig configures the OAuth client.
type ClientConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
	// TestBaseURL points every Twitch endpoint at a local fake. It must be a
	// loopback address; anything else is rejected so a real login can never be
	// redirected to a look-alike server by configuration.
	TestBaseURL string
}

// Client talks to Twitch's OAuth and Helix endpoints.
type Client struct {
	cfg  ClientConfig
	id   string
	api  string
	http *http.Client
}

// NewClient validates the configuration and returns a client.
func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return nil, errors.New("twitch: client_id and the client secret are required")
	}
	ru, err := url.Parse(cfg.RedirectURL)
	if err != nil || (ru.Scheme != "http" && ru.Scheme != "https") || ru.Host == "" || ru.Fragment != "" || ru.RawQuery != "" {
		return nil, errors.New("twitch: redirect_url must be an http(s) URL without query or fragment")
	}
	if ru.Scheme == "http" && !isLoopbackHost(ru.Hostname()) {
		return nil, errors.New("twitch: an http redirect_url is only allowed for localhost; use https")
	}
	c := &Client{cfg: cfg, id: twitchIDBase, api: twitchAPIBase}
	if cfg.TestBaseURL != "" {
		bu, err := url.Parse(cfg.TestBaseURL)
		if err != nil || (bu.Scheme != "http" && bu.Scheme != "https") || !isLoopbackHost(bu.Hostname()) || bu.Path != "" && bu.Path != "/" {
			return nil, errors.New("twitch: test_base_url must be a loopback http(s) address")
		}
		base := strings.TrimRight(cfg.TestBaseURL, "/")
		c.id, c.api = base, base
	}
	c.http = &http.Client{
		Timeout: 10 * time.Second,
		// Never follow redirects: tokens and secrets must only go where they
		// were sent on purpose.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return c, nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Tokens is the result of a code exchange or refresh.
type Tokens struct {
	Access    string
	Refresh   string
	ExpiresIn time.Duration
	Scopes    []string
}

// Identity is the Twitch account behind a token.
type Identity struct {
	UserID string
	Login  string
}

// Profile is the public part of a Twitch account.
type Profile struct {
	DisplayName string
	PictureURL  string
}

// Profile reads the account's display name and profile picture URL (Helix Get
// Users, with the user's own token).
func (c *Client) Profile(ctx context.Context, access, userID string) (Profile, error) {
	var out struct {
		Data []struct {
			ID           string `json:"id"`
			DisplayName  string `json:"display_name"`
			ProfileImage string `json:"profile_image_url"`
		} `json:"data"`
	}
	u := c.api + "/helix/users?id=" + url.QueryEscape(userID)
	status, err := c.doHeaders(ctx, http.MethodGet, u, nil, access, map[string]string{"Client-Id": c.cfg.ClientID}, &out)
	if err != nil {
		return Profile{}, err
	}
	switch {
	case status == http.StatusUnauthorized:
		return Profile{}, ErrUnauthorized
	case status != http.StatusOK || len(out.Data) != 1 || out.Data[0].ID != userID:
		return Profile{}, fmt.Errorf("twitch: could not read the profile (status %d)", status)
	}
	return Profile{DisplayName: sanitizeLogin(out.Data[0].DisplayName), PictureURL: out.Data[0].ProfileImage}, nil
}

// avatarAllowed accepts only Twitch's image CDN over https (or, with a local
// fake, the fake's own address), so a profile can never make the relay fetch an
// arbitrary address.
func (c *Client) avatarAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	if u.Scheme == "https" && u.Host == "static-cdn.jtvnw.net" {
		return true
	}
	if c.cfg.TestBaseURL != "" {
		b, err := url.Parse(c.cfg.TestBaseURL)
		return err == nil && u.Scheme == b.Scheme && u.Host == b.Host
	}
	return false
}

const maxAvatarBytes = 1 << 20

// FetchAvatar downloads a profile picture (size-limited, image types only).
func (c *Client) FetchAvatar(ctx context.Context, raw string) (data []byte, contentType string, err error) {
	if !c.avatarAllowed(raw) {
		return nil, "", errors.New("twitch: the profile picture address is not allowed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, "", errors.New("twitch: bad avatar request")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", errors.New("twitch: could not fetch the profile picture")
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if resp.StatusCode != http.StatusOK || !(strings.HasPrefix(ct, "image/png") || strings.HasPrefix(ct, "image/jpeg") || strings.HasPrefix(ct, "image/gif") || strings.HasPrefix(ct, "image/webp")) {
		return nil, "", errors.New("twitch: the profile picture response was not an image")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAvatarBytes+1))
	if err != nil || len(b) > maxAvatarBytes {
		return nil, "", errors.New("twitch: the profile picture is too large")
	}
	return b, strings.SplitN(ct, ";", 2)[0], nil
}

// AuthorizeURL is the Twitch page the user is sent to. state is the caller's
// random anti-forgery value; scopes are the permissions asked for (signing in
// asks only for identity, connecting also asks to read the stream key).
func (c *Client) AuthorizeURL(state string, scopes ...string) string {
	q := url.Values{}
	q.Set("client_id", c.cfg.ClientID)
	q.Set("redirect_uri", c.cfg.RedirectURL)
	q.Set("response_type", "code")
	q.Set("scope", strings.Join(scopes, " "))
	q.Set("state", state)
	return c.id + "/oauth2/authorize?" + q.Encode()
}

type tokenJSON struct {
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresIn    int      `json:"expires_in"`
	Scope        []string `json:"scope"`
}

func (t tokenJSON) tokens() (Tokens, error) {
	if t.AccessToken == "" || t.RefreshToken == "" || t.ExpiresIn <= 0 {
		return Tokens{}, errors.New("twitch: unexpected token response")
	}
	return Tokens{Access: t.AccessToken, Refresh: t.RefreshToken, ExpiresIn: time.Duration(t.ExpiresIn) * time.Second, Scopes: t.Scope}, nil
}

// Exchange trades the one-time authorization code for tokens.
func (c *Client) Exchange(ctx context.Context, code string) (Tokens, error) {
	form := url.Values{
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"code":          {code},
		"grant_type":    {"authorization_code"},
		"redirect_uri":  {c.cfg.RedirectURL},
	}
	var out tokenJSON
	status, err := c.do(ctx, http.MethodPost, c.id+"/oauth2/token", form, "", &out)
	if err != nil {
		return Tokens{}, err
	}
	if status != http.StatusOK {
		return Tokens{}, fmt.Errorf("twitch: login was refused (status %d)", status)
	}
	return out.tokens()
}

// Refresh trades a refresh token for a new access token. Twitch may rotate the
// refresh token; the caller must store the returned one.
func (c *Client) Refresh(ctx context.Context, refresh string) (Tokens, error) {
	form := url.Values{
		"client_id":     {c.cfg.ClientID},
		"client_secret": {c.cfg.ClientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
	}
	var out tokenJSON
	status, err := c.do(ctx, http.MethodPost, c.id+"/oauth2/token", form, "", &out)
	if err != nil {
		return Tokens{}, err
	}
	switch {
	case status == http.StatusOK:
		return out.tokens()
	case status == http.StatusBadRequest || status == http.StatusUnauthorized:
		return Tokens{}, ErrInvalidGrant
	default:
		return Tokens{}, fmt.Errorf("twitch: token refresh failed (status %d)", status)
	}
}

// UserInfo returns the account an access token belongs to (OIDC userinfo).
func (c *Client) UserInfo(ctx context.Context, access string) (Identity, error) {
	var out struct {
		Sub   string `json:"sub"`
		Login string `json:"preferred_username"`
	}
	status, err := c.do(ctx, http.MethodGet, c.id+"/oauth2/userinfo", nil, access, &out)
	if err != nil {
		return Identity{}, err
	}
	if status == http.StatusUnauthorized {
		return Identity{}, ErrUnauthorized
	}
	if status != http.StatusOK || !validUserID(out.Sub) {
		return Identity{}, fmt.Errorf("twitch: could not read the account (status %d)", status)
	}
	return Identity{UserID: out.Sub, Login: sanitizeLogin(out.Login)}, nil
}

// StreamKey reads the channel's stream key. The key is returned to the caller
// only; it appears in no error text.
func (c *Client) StreamKey(ctx context.Context, access, broadcasterID string) (string, error) {
	var out struct {
		Data []struct {
			StreamKey string `json:"stream_key"`
		} `json:"data"`
	}
	u := c.api + "/helix/streams/key?broadcaster_id=" + url.QueryEscape(broadcasterID)
	status, err := c.doHeaders(ctx, http.MethodGet, u, nil, access, map[string]string{"Client-Id": c.cfg.ClientID}, &out)
	if err != nil {
		return "", err
	}
	switch {
	case status == http.StatusOK:
		if len(out.Data) != 1 || out.Data[0].StreamKey == "" {
			return "", errors.New("twitch: no stream key in the response")
		}
		return out.Data[0].StreamKey, nil
	case status == http.StatusUnauthorized:
		return "", ErrUnauthorized
	case status == http.StatusForbidden:
		return "", ErrNotAllowed
	default:
		return "", fmt.Errorf("twitch: stream key request failed (status %d)", status)
	}
}

// Revoke tells Twitch to end the grant behind an access token.
func (c *Client) Revoke(ctx context.Context, access string) error {
	form := url.Values{"client_id": {c.cfg.ClientID}, "token": {access}}
	status, err := c.do(ctx, http.MethodPost, c.id+"/oauth2/revoke", form, "", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("twitch: revoke failed (status %d)", status)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, u string, form url.Values, bearer string, out any) (int, error) {
	return c.doHeaders(ctx, method, u, form, bearer, nil, out)
}

func (c *Client) doHeaders(ctx context.Context, method, u string, form url.Values, bearer string, headers map[string]string, out any) (int, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, errors.New("twitch: bad request")
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL may carry the broadcaster id; the transport error text is not
		// passed on.
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return 0, errors.New("twitch: request timed out")
		}
		return 0, errors.New("twitch: request failed")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return resp.StatusCode, errors.New("twitch: could not read the response")
	}
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, errors.New("twitch: unexpected response")
		}
	}
	return resp.StatusCode, nil
}

// validUserID accepts only the numeric ids Twitch uses. This also keeps ids
// safe to use in file names.
func validUserID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// sanitizeLogin keeps only characters valid in a Twitch login name, so the
// value is safe to log and to show.
func sanitizeLogin(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		}
		if b.Len() >= 25 {
			break
		}
	}
	return b.String()
}
