package control

import (
	"errors"
	"net/http"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// SetAddresses turns on the approval of the addresses OBS connects from. Without it the list is
// empty and nothing can be approved (the ingest lets in any connection with the key).
func (s *Server) SetAddresses(st *addrapprove.Store) { s.addresses = st }

// addressView is one address as the dashboard shows it.
type addressView struct {
	ID        string     `json:"id"`
	Address   string     `json:"address"`
	Client    string     `json:"client,omitempty"`
	FirstSeen time.Time  `json:"firstSeen"`
	LastSeen  time.Time  `json:"lastSeen"`
	Attempts  int        `json:"attempts"`
	Approved  *time.Time `json:"approvedAt,omitempty"`
	ExpiresAt time.Time  `json:"expiresAt"`
	You       bool       `json:"you"` // the address this request was made from
}

type addressList struct {
	Required    bool          `json:"required"`
	MaxApproved int           `json:"maxApproved"`
	Approved    []addressView `json:"approved"`
	Pending     []addressView `json:"pending"`
}

func (s *Server) addressList(r *http.Request, channel string) addressList {
	out := addressList{Required: s.addresses != nil, MaxApproved: addrapprove.MaxApproved, Approved: []addressView{}, Pending: []addressView{}}
	if s.addresses == nil {
		return out
	}
	me := addrapprove.Normalize(s.clientIP(r))
	approved, pending := s.addresses.List(channel)
	view := func(e addrapprove.Entry, life time.Duration) addressView {
		v := addressView{ID: e.ID, Address: e.Address, Client: e.Client, FirstSeen: e.FirstSeen, LastSeen: e.LastSeen,
			Attempts: e.Attempts, ExpiresAt: e.LastSeen.Add(life), You: me != "" && e.Address == me}
		if !e.Approved.IsZero() {
			t := e.Approved
			v.Approved = &t
		}
		return v
	}
	for _, e := range approved {
		out.Approved = append(out.Approved, view(e, addrapprove.ApprovedLifetime))
	}
	for _, e := range pending {
		out.Pending = append(out.Pending, view(e, addrapprove.PendingLifetime))
	}
	return out
}

func (s *Server) listAddresses(w http.ResponseWriter, r *http.Request, e ChannelEntry, _ principal) {
	writeJSON(w, http.StatusOK, s.addressList(r, e.Channel.ID()))
}

func (s *Server) approveAddress(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal) {
	if s.addresses == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "addresses are not approved on this relay")
		return
	}
	switch err := s.addresses.Approve(e.Channel.ID(), r.PathValue("addr")); {
	case err == nil:
		s.log.Info("address approved", "channel", e.Channel.ID(), "by", p.login)
		writeJSON(w, http.StatusOK, s.addressList(r, e.Channel.ID()))
	case errors.Is(err, addrapprove.ErrTooMany):
		fail(w, r, http.StatusConflict, codeTooManyAddresses, "too many addresses are approved already, remove one first")
	default:
		fail(w, r, http.StatusNotFound, codeNotFound, "there is no such request, it may have run out")
	}
}

func (s *Server) removeAddress(w http.ResponseWriter, r *http.Request, e ChannelEntry, p principal) {
	if s.addresses == nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "addresses are not approved on this relay")
		return
	}
	if err := s.addresses.Remove(e.Channel.ID(), r.PathValue("addr")); err != nil {
		fail(w, r, http.StatusNotFound, codeNotFound, "there is no such address")
		return
	}
	s.log.Info("address removed", "channel", e.Channel.ID(), "by", p.login)
	w.WriteHeader(http.StatusNoContent)
}

// statusWithAddresses is the channel's status and how many addresses are waiting for approval.
type statusWithAddresses struct {
	relay.Status
	PendingAddresses int `json:"pendingAddresses,omitempty"`
}
