package control

import (
	"context"
	"net/http"
	"runtime"
	"sort"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// AboutInfo is shown in the page footer and the credits.
type AboutInfo struct {
	Version       string
	RepositoryURL string
}

// SetAbout sets the build information shown by the pages.
func (s *Server) SetAbout(a AboutInfo) { s.about = a }

func (s *Server) aboutInfo(w http.ResponseWriter, r *http.Request) {
	v := s.about.Version
	if v == "" {
		v = "dev"
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"name": "Luuna Stream Relay", "version": v, "repositoryUrl": s.about.RepositoryURL, "goVersion": runtime.Version(),
	})
}

// userAvatar serves a user's Twitch profile picture (fetched by the relay, so
// the browser never contacts Twitch's image servers). A user can see their own;
// admins can see everyone's.
func (s *Server) userAvatar(w http.ResponseWriter, r *http.Request, p principal) {
	id := r.PathValue("userId")
	if s.accounts == nil || (id != p.userID && p.scopes&scopeAdmin == 0) {
		fail(w, r, http.StatusNotFound, codeNotFound, "no picture")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	data, ctype, err := s.accounts.Avatar(ctx, id)
	if err != nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "no picture")
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	_, _ = w.Write(data)
}

// ------------------------------------------------------------- admin --

type adminChannel struct {
	ID          string       `json:"id"`
	Mode        publish.Mode `json:"mode"`
	KeySource   string       `json:"keySource,omitempty"`
	OwnerUserID string       `json:"ownerUserId,omitempty"`
	OwnerName   string       `json:"ownerName,omitempty"`
	// OwnerHasPicture says the owner's profile picture can be shown (/users/{id}/avatar).
	OwnerHasPicture bool       `json:"ownerHasPicture"`
	LiveSince       *time.Time `json:"liveSince,omitempty"`
	Output          string     `json:"output"`
	Source          string     `json:"source"`
	InputConnected  bool       `json:"inputConnected"`
	InputBitrateBps float64    `json:"inputBitrateBps"`
	OutBitrateBps   float64    `json:"outputBitrateBps"`
	FallbackLoaded  bool       `json:"fallbackLoaded"`
}

// pictureOwners is the set of Twitch users who have a profile picture to show.
func (s *Server) pictureOwners() map[string]bool {
	have := map[string]bool{}
	if s.accounts != nil {
		for _, a := range s.accounts.Accounts() {
			if a.HasPicture {
				have[a.UserID] = true
			}
		}
	}
	return have
}

func (s *Server) ownerName(id string) string {
	if id == "" || s.accounts == nil {
		return ""
	}
	return s.accounts.DisplayName(id)
}

// adminChannels is every channel on this relay with its live state.
func (s *Server) adminChannels(w http.ResponseWriter, r *http.Request, _ principal) {
	all := s.reg.All()
	items := make([]adminChannel, 0, len(all))
	pics := s.pictureOwners()
	for id, e := range all {
		c := adminChannel{ID: id, Mode: s.modeOf(e), KeySource: e.KeySource, OwnerUserID: e.OwnerTwitchID, OwnerName: s.ownerName(e.OwnerTwitchID), OwnerHasPicture: pics[e.OwnerTwitchID]}
		if st, err := e.Channel.Status(); err == nil {
			c.Output, c.Source, c.LiveSince = string(st.Output), string(st.Source), st.LiveSince
			c.InputConnected, c.InputBitrateBps, c.OutBitrateBps, c.FallbackLoaded = st.InputConnected, st.InputBitrate, st.OutputBitrate, st.FallbackLoaded
		} else {
			c.Output = "unavailable"
		}
		items = append(items, c)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type adminUser struct {
	UserID      string     `json:"userId"`
	Login       string     `json:"login,omitempty"`
	DisplayName string     `json:"displayName,omitempty"`
	Admin       bool       `json:"admin"`
	Connected   bool       `json:"twitchConnected"`
	LinkedAt    *time.Time `json:"linkedAt,omitempty"`
	HasPicture  bool       `json:"hasPicture"`
	Sessions    int        `json:"sessions"`
	DockLinks   int        `json:"dockLinks"`
	Channels    []string   `json:"channels"`
}

// adminUsers lists every Twitch account the relay knows: connected ones, plus
// owners and admins who have not signed in yet.
func (s *Server) adminUsers(w http.ResponseWriter, r *http.Request, _ principal) {
	byID := map[string]*adminUser{}
	get := func(id string) *adminUser {
		u := byID[id]
		if u == nil {
			u = &adminUser{UserID: id, Channels: []string{}}
			byID[id] = u
		}
		return u
	}
	if s.accounts != nil {
		for _, a := range s.accounts.Accounts() {
			u := get(a.UserID)
			var linked *time.Time
			if a.Connected {
				t := a.LinkedAt
				linked = &t
			}
			u.Login, u.DisplayName, u.Connected, u.LinkedAt, u.HasPicture, u.Sessions = a.Login, a.DisplayName, a.Connected, linked, a.HasPicture, a.Sessions
		}
	}
	for id, e := range s.reg.All() {
		if e.OwnerTwitchID != "" {
			u := get(e.OwnerTwitchID)
			u.Channels = append(u.Channels, id)
		}
	}
	for id := range s.admins {
		get(id)
	}
	items := make([]adminUser, 0, len(byID))
	for id, u := range byID {
		u.Admin = s.admins[id]
		u.DockLinks = s.docks.CountOwner(id)
		sort.Strings(u.Channels)
		items = append(items, *u)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UserID < items[j].UserID })
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// adminSignOutUser ends every browser session of a user (their Twitch
// connection and dock links stay).
func (s *Server) adminSignOutUser(w http.ResponseWriter, r *http.Request, _ principal) {
	if s.accounts == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "Twitch sign-in is off")
		return
	}
	s.accounts.SignOutEverywhere(r.PathValue("userId"))
	w.WriteHeader(http.StatusNoContent)
}

// adminDisconnectUser removes a user's Twitch connection, sessions and dock
// links, as if they had pressed Disconnect themselves.
func (s *Server) adminDisconnectUser(w http.ResponseWriter, r *http.Request, p principal) {
	if s.accounts == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "Twitch sign-in is off")
		return
	}
	id := r.PathValue("userId")
	if _, ok := s.accounts.Connected(id); !ok {
		fail(w, r, http.StatusNotFound, codeNotFound, "no connection for that user")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.accounts.Disconnect(ctx, id); err != nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "no connection for that user")
		return
	}
	s.log.Info("admin removed a twitch connection", "twitch_user", id, "by", p.kind)
	w.WriteHeader(http.StatusNoContent)
}
