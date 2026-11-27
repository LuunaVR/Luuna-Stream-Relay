package control

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
)

type meResponse struct {
	Kind        string   `json:"kind"` // "admin", "twitch" or "dock"
	Login       string   `json:"login,omitempty"`
	DisplayName string   `json:"displayName,omitempty"`
	AvatarURL   string   `json:"avatarUrl,omitempty"`
	UserID      string   `json:"userId,omitempty"`
	ChannelID   string   `json:"channelId,omitempty"` // dock only
	Scopes      []string `json:"scopes"`
	Connected   *bool    `json:"twitchConnected,omitempty"`
	// Access is where this person stands with the approval list (only when it is used).
	Access *accessInfo `json:"access,omitempty"`
	// PendingAccess is how many people wait for an admin to decide (admins only).
	PendingAccess int `json:"pendingAccess,omitempty"`
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, p principal) {
	m := meResponse{Kind: p.kind, Login: p.login, UserID: p.userID, ChannelID: p.channel, Scopes: p.scopes.names()}
	if p.kind == "twitch" {
		_, ok := s.accounts.Connected(p.userID)
		m.Connected = &ok
		m.DisplayName = s.accounts.DisplayName(p.userID)
		m.AvatarURL = "/api/v1/users/" + p.userID + "/avatar"
		if s.access != nil {
			info := s.accessFor(p.userID, time.Now())
			m.Access = &info
		}
	}
	if p.scopes&scopeAdmin != 0 && s.access != nil {
		m.PendingAccess = s.access.Pending()
	}
	writeJSON(w, http.StatusOK, m)
}

// createSession trades the one-time login code (from the Twitch callback) for
// a relay session token.
func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	token, id, ok := s.accounts.RedeemLoginCode(req.Code)
	if !ok {
		fail(w, r, http.StatusUnauthorized, codeUnauthorized, "the login code is not valid; sign in again")
		return
	}
	resp := map[string]any{"token": token, "login": id.Login, "userId": id.UserID}
	if sess, ok := s.accounts.Session(token); ok {
		resp["expiresAt"] = sess.Expires.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusCreated, resp)
}

// deleteSession signs the caller out. For a Twitch sign-in it ends that
// browser session (the Twitch connection stays). Admin and dock credentials are
// not sessions, so there is nothing to end.
func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind == "twitch" {
		s.accounts.Logout(p.token)
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkTwitch confirms the user's saved Twitch login works and the stream key
// can be read, without starting anything. The key is not returned.
func (s *Server) checkTwitch(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" {
		fail(w, r, http.StatusForbidden, codeForbidden, "only a Twitch sign-in has a Twitch connection")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	err := s.accounts.CheckKey(ctx, p.userID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, twitchauth.ErrInvalidGrant) || errors.Is(err, twitchauth.ErrNoAccount) || errors.Is(err, twitchauth.ErrNotAllowed):
		fail(w, r, http.StatusConflict, codeTwitchReconnect, "connect Twitch again")
	default:
		s.log.Warn("twitch check failed", "twitch_user", p.userID, "error", err.Error())
		fail(w, r, http.StatusBadGateway, codeUpstream, "could not read the stream key from Twitch")
	}
}

// connectTwitch starts "connect Twitch" for the signed-in user: it returns the
// Twitch address to send the browser to (it asks, besides who they are, for
// permission to read the stream key) and sets the cookie that ties the flow to
// this browser. Signing in never asks for that permission.
func (s *Server) connectTwitch(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" {
		fail(w, r, http.StatusForbidden, codeForbidden, "only a Twitch sign-in can connect Twitch")
		return
	}
	state, to, err := s.accounts.BeginConnect(p.userID)
	if err != nil {
		s.log.Warn("connecting twitch could not start", "twitch_user", p.userID, "error", err.Error())
		fail(w, r, http.StatusServiceUnavailable, codeUnavailable, "try again in a minute")
		return
	}
	http.SetCookie(w, s.accounts.StateCookie(state))
	writeJSON(w, http.StatusOK, map[string]string{"url": to})
}

// disconnectTwitch removes the user's saved Twitch connection. They stay signed
// in, their dock link and relay key stay, and a stream that is already running
// goes on; they can connect Twitch again at any time.
func (s *Server) disconnectTwitch(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" {
		fail(w, r, http.StatusForbidden, codeForbidden, "only a Twitch sign-in has a Twitch connection")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.accounts.Disconnect(ctx, p.userID); err != nil {
		s.log.Error("twitch disconnect failed", "twitch_user", p.userID, "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "could not disconnect")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------- dock links --

// dockLink is a streamer's OBS dock link. token is null when there is no link,
// or the stored copy cannot be read (then they make a new one).
type dockLink struct {
	Token      *string    `json:"token"`
	CreatedAt  *time.Time `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

func (s *Server) dockLinkOf(channel string) dockLink {
	t, tok, ok := s.docks.Reveal(channel)
	out := dockLink{}
	if t.ID == "" {
		return out
	}
	c := t.CreatedAt
	out.CreatedAt = &c
	if lu := s.docks.LastUsed(t.ID); !lu.IsZero() {
		lu = lu.UTC()
		out.LastUsedAt = &lu
	}
	if ok {
		out.Token = &tok
	}
	return out
}

// getDock shows the channel's dock link (the same one every time). The link
// exists by default: it is made the first time anyone with access asks.
func (s *Server) getDock(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal) {
	if _, _, ok := s.docks.Reveal(e.Channel.ID()); !ok && len(s.docks.List(e.Channel.ID())) == 0 {
		if _, _, err := s.docks.Replace(e.Channel.ID(), p.userID); err != nil {
			s.log.Error("dock link could not be saved", "channel", e.Channel.ID(), "error", err.Error())
			fail(w, r, http.StatusInternalServerError, codeInternal, "the dock link could not be saved")
			return
		}
		s.log.Info("dock link created", "channel", e.Channel.ID())
	}
	writeJSON(w, http.StatusOK, s.dockLinkOf(e.Channel.ID()))
}

// resetDock makes the channel's dock link, replacing (and so revoking) the old
// one. Used to create the first link and to reset it.
func (s *Server) resetDock(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal) {
	t, _, err := s.docks.Replace(e.Channel.ID(), p.userID)
	if err != nil {
		s.log.Error("dock link could not be saved", "channel", e.Channel.ID(), "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the dock link could not be saved")
		return
	}
	s.log.Info("dock link reset", "channel", e.Channel.ID(), "dock_token", t.ID)
	writeJSON(w, http.StatusCreated, s.dockLinkOf(e.Channel.ID()))
}
