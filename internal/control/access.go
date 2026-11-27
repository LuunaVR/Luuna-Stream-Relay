package control

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/access"
)

// TermsVersion is the version of the terms people accept (the same string is in
// web/assets/tos.js; a test keeps them equal). Change both when the terms change:
// everybody then has to accept the new version before they can carry on.
const TermsVersion = "2026-11-26"

// Provisioner makes the channel for a person who was approved. It is given the channel
// id to use; making it twice for the same person is not an error.
type Provisioner interface {
	Provision(userID, login, channelID string) error
}

// SetAccess turns on the approval list: only admins, the owners of configured
// channels and approved people can use the relay. store is the list.
func (s *Server) SetAccess(store *access.Store, p Provisioner) {
	s.access, s.provisioner = store, p
}

// Registry is the set of channels (for the ingest server and others that have to follow it).
func (s *Server) Registry() *Registry { return s.reg }

// accessInfo is what a person can see about their own access.
type accessInfo struct {
	// Status is approved, pending, denied, revoked, or none (never asked).
	Status string `json:"status"`
	// TermsVersion is the version of the terms in force now.
	TermsVersion string `json:"termsVersion"`
	// NeedsTerms says the person has access but has not accepted this version of the
	// terms yet (they changed): nothing else works until they do.
	NeedsTerms bool `json:"needsTerms"`
	// CanAskAt is when a declined or revoked person may ask again.
	CanAskAt    *time.Time `json:"canAskAt,omitempty"`
	RequestedAt *time.Time `json:"requestedAt,omitempty"`
}

// accessFor works out where a Twitch account stands.
func (s *Server) accessFor(userID string, now time.Time) accessInfo {
	if s.access == nil || s.admins[userID] {
		return accessInfo{Status: "approved", TermsVersion: TermsVersion}
	}
	info := accessInfo{Status: "none", TermsVersion: TermsVersion}
	if rec, ok := s.access.Get(userID); ok {
		info.Status = string(rec.Status)
		if !rec.RequestedAt.IsZero() {
			t := rec.RequestedAt
			info.RequestedAt = &t
		}
		switch rec.Status {
		case access.Approved:
			info.NeedsTerms = rec.TermsVersion != TermsVersion
		case access.Denied, access.Revoked:
			if t := rec.DecidedAt.Add(access.RequestCooldown); t.After(now) {
				info.CanAskAt = &t
			}
		}
		return info
	}
	// Not in the list: the owner of a channel in the configuration file has access.
	for _, e := range s.reg.All() {
		if e.OwnerTwitchID == userID {
			info.Status = "approved"
			return info
		}
	}
	return info
}

// hasAccess is whether the account may use the relay right now.
func (i accessInfo) hasAccess() bool { return i.Status == "approved" && !i.NeedsTerms }

var channelIDChars = regexp.MustCompile(`[^a-z0-9]+`)

// channelIDFor picks the id of a new person's channel: their Twitch login, tidied to
// the characters a channel id may have, or u<id> if that is empty or taken.
func channelIDFor(login, userID string, taken func(string) bool) string {
	id := strings.Trim(channelIDChars.ReplaceAllString(strings.ToLower(login), "-"), "-")
	if len(id) > 32 {
		id = strings.Trim(id[:32], "-")
	}
	if id == "" || taken(id) {
		id = "u" + userID
		if len(id) > 32 {
			id = id[:32]
		}
	}
	return id
}

// ------------------------------------------------------------ the person --

func (s *Server) myAccess(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" {
		writeJSON(w, http.StatusOK, accessInfo{Status: "approved", TermsVersion: TermsVersion})
		return
	}
	writeJSON(w, http.StatusOK, s.accessFor(p.userID, time.Now()))
}

type termsBody struct {
	Accept       bool   `json:"accept"`
	TermsVersion string `json:"termsVersion"`
}

// checkTerms refuses a request that does not accept the current terms.
func checkTerms(w http.ResponseWriter, r *http.Request, b termsBody) bool {
	if !b.Accept {
		fail(w, r, http.StatusBadRequest, codeTermsRequired, "the terms have to be accepted")
		return false
	}
	if b.TermsVersion != TermsVersion {
		fail(w, r, http.StatusConflict, codeTermsChanged, "the terms have changed, reload the page and read them again")
		return false
	}
	return true
}

// requestAccess records that the signed-in person read and accepted the terms and asks
// for access. An admin decides.
func (s *Server) requestAccess(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" || s.access == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "access requests are not used here")
		return
	}
	var b termsBody
	if !decodeJSON(w, r, &b) || !checkTerms(w, r, b) {
		return
	}
	name := s.accounts.DisplayName(p.userID)
	if name == "" {
		name = p.login
	}
	rec, err := s.access.Request(p.userID, p.login, name, TermsVersion, time.Now())
	switch {
	case err == nil:
		s.log.Info("access requested", "twitch_user", p.userID)
		writeJSON(w, http.StatusAccepted, s.accessFor(p.userID, time.Now()))
	case errors.Is(err, access.ErrApproved):
		fail(w, r, http.StatusConflict, codeInvalidRequest, "you already have access")
	case errors.Is(err, access.ErrTooSoon):
		t := rec.DecidedAt.Add(access.RequestCooldown)
		w.Header().Set("Retry-After", "3600")
		fail(w, r, http.StatusTooManyRequests, codeRateLimited, "you can ask again after "+t.UTC().Format("2006-01-02 15:04")+" UTC")
	default:
		s.log.Error("saving an access request failed", "error", err.Error())
		fail(w, r, http.StatusInternalServerError, codeInternal, "the request could not be saved")
	}
}

// acceptTerms records that an approved person accepted a newer version of the terms.
func (s *Server) acceptTerms(w http.ResponseWriter, r *http.Request, p principal) {
	if p.kind != "twitch" || s.access == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "terms are not used here")
		return
	}
	var b termsBody
	if !decodeJSON(w, r, &b) || !checkTerms(w, r, b) {
		return
	}
	if info := s.accessFor(p.userID, time.Now()); info.Status != "approved" {
		fail(w, r, http.StatusForbidden, codeForbidden, "you do not have access")
		return
	}
	if err := s.access.AcceptTerms(p.userID, TermsVersion, time.Now()); err != nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "nothing to accept")
		return
	}
	writeJSON(w, http.StatusOK, s.accessFor(p.userID, time.Now()))
}

// ------------------------------------------------------------- the admin --

type accessRow struct {
	UserID          string     `json:"userId"`
	Login           string     `json:"login"`
	DisplayName     string     `json:"displayName"`
	HasPicture      bool       `json:"hasPicture"`
	Status          string     `json:"status"`
	ChannelID       string     `json:"channelId,omitempty"`
	RequestedAt     time.Time  `json:"requestedAt"`
	Requests        int        `json:"requests"`
	DecidedAt       *time.Time `json:"decidedAt,omitempty"`
	DecidedBy       string     `json:"decidedBy,omitempty"`
	TermsVersion    string     `json:"termsVersion,omitempty"`
	TermsAcceptedAt *time.Time `json:"termsAcceptedAt,omitempty"`
}

func (s *Server) adminAccess(w http.ResponseWriter, r *http.Request, _ principal) {
	items := []accessRow{}
	waiting := 0
	if s.access != nil {
		pics := s.pictureOwners()
		for _, rec := range s.access.List() {
			row := accessRow{UserID: rec.UserID, Login: rec.Login, DisplayName: rec.DisplayName, HasPicture: pics[rec.UserID], Status: string(rec.Status),
				ChannelID: rec.ChannelID, RequestedAt: rec.RequestedAt, Requests: rec.Requests, DecidedBy: rec.DecidedBy, TermsVersion: rec.TermsVersion}
			if !rec.DecidedAt.IsZero() {
				t := rec.DecidedAt
				row.DecidedAt = &t
			}
			if !rec.TermsAcceptedAt.IsZero() {
				t := rec.TermsAcceptedAt
				row.TermsAcceptedAt = &t
			}
			if rec.Status == access.Pending {
				waiting++
			}
			items = append(items, row)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": s.access != nil, "termsVersion": TermsVersion, "waiting": waiting, "items": items})
}

// decideAccess approves, declines or revokes. Approving makes the person's channel.
func (s *Server) decideAccess(decision string) func(http.ResponseWriter, *http.Request, principal) {
	return func(w http.ResponseWriter, r *http.Request, p principal) {
		if s.access == nil {
			fail(w, r, http.StatusNotFound, codeNotFound, "access requests are not used here")
			return
		}
		id := r.PathValue("userId")
		rec, ok := s.access.Get(id)
		if !ok {
			fail(w, r, http.StatusNotFound, codeNotFound, "no such request")
			return
		}
		by := p.userID
		if by == "" {
			by = "operator"
		}
		now := time.Now()
		var err error
		switch decision {
		case "approve":
			err = s.approve(rec, by, now)
		case "deny":
			_, err = s.access.Decide(id, access.Denied, by, now)
		case "revoke":
			_, err = s.access.Decide(id, access.Revoked, by, now)
			if err == nil {
				s.cutOff(rec)
			}
		}
		switch {
		case err == nil:
			s.log.Info("access decision", "twitch_user", id, "decision", decision, "by", by)
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, access.ErrNotPending):
			fail(w, r, http.StatusConflict, codeInvalidRequest, "that does not apply to this person now")
		default:
			s.log.Error("access decision failed", "twitch_user", id, "decision", decision, "error", err.Error())
			fail(w, r, http.StatusInternalServerError, codeInternal, "the channel could not be made")
		}
	}
}

// approve makes (or switches back on) the person's channel, then records the decision.
func (s *Server) approve(rec access.Record, by string, now time.Time) error {
	if rec.Status == access.Approved {
		return access.ErrNotPending
	}
	id := rec.ChannelID
	if id == "" {
		id = channelIDFor(rec.Login, rec.UserID, func(c string) bool { _, ok := s.reg.Get(c); return ok })
	}
	if _, exists := s.reg.Get(id); exists {
		s.reg.SetDisabled(id, false) // they had a channel before: it comes back as it was
	} else if s.provisioner != nil {
		if err := s.provisioner.Provision(rec.UserID, rec.Login, id); err != nil {
			return err
		}
	} else {
		return errors.New("control: no way to make a channel")
	}
	if _, err := s.access.Decide(rec.UserID, access.Approved, by, now); err != nil {
		return err
	}
	return s.access.SetChannel(rec.UserID, id)
}

// cutOff ends everything of a person whose access was taken away: their stream, their
// sign-ins and their channel (kept as it is, switched off, in case they come back).
func (s *Server) cutOff(rec access.Record) {
	if rec.ChannelID != "" {
		s.reg.SetDisabled(rec.ChannelID, true)
		if e, ok := s.reg.Get(rec.ChannelID); ok {
			_ = e.Channel.Stop()
		}
	}
	if s.accounts != nil {
		s.accounts.SignOutEverywhere(rec.UserID)
	}
	s.docks.DeleteOwner(rec.UserID)
}
