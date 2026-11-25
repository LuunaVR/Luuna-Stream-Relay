package twitchauth

import (
	"errors"
	"net/http"
	"net/url"
)

const stateCookie = "lsr_oauth_state"

// Register adds the browser login routes (both GET):
//
//	/auth/twitch/login       sends the browser to Twitch to sign in (identity only)
//	/auth/twitch/callback    Twitch sends the browser back here, for a sign-in and
//	                         for "connect Twitch" (see BeginConnect)
//
// After a sign-in the page trades the one-time code in the URL fragment for a
// session with POST /api/v1/sessions (served by the control package). After
// "connect Twitch" the page just learns it worked (#connected=1) or why not
// (#connect_error=...).
//
// secureCookies marks the state cookie Secure (use it whenever the relay is
// served over https).
func (s *Service) Register(handle func(pattern string, h http.HandlerFunc), secureCookies bool) {
	s.secure = secureCookies
	handle("/auth/twitch/login", func(w http.ResponseWriter, r *http.Request) {
		state, to, err := s.BeginLogin()
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		http.SetCookie(w, s.StateCookie(state))
		http.Redirect(w, r, to, http.StatusFound)
	})

	handle("/auth/twitch/callback", func(w http.ResponseWriter, r *http.Request) {
		// The cookie is single use too.
		clear := s.StateCookie("")
		clear.MaxAge = -1
		http.SetCookie(w, clear)
		q := r.URL.Query()
		if q.Get("error") != "" {
			// Twitch's own description is never shown: only fixed reasons.
			reason := "failed"
			if q.Get("error") == "access_denied" {
				reason = "denied"
			}
			// Still burn the state so it cannot be replayed.
			p, _ := s.takePending(q.Get("state"))
			key := "login_error"
			if p.connectFor != "" {
				key = "connect_error"
			}
			http.Redirect(w, r, "/#"+key+"="+reason, http.StatusFound)
			return
		}
		var cookie string
		if c, err := r.Cookie(stateCookie); err == nil {
			cookie = c.Value
		}
		out, err := s.Complete(r.Context(), q.Get("code"), q.Get("state"), cookie)
		if err != nil {
			key := "login_error"
			if out.Connect {
				key = "connect_error"
			}
			http.Redirect(w, r, "/#"+key+"="+url.QueryEscape(reasonFor(err)), http.StatusFound)
			return
		}
		if out.Connect {
			http.Redirect(w, r, "/#connected=1", http.StatusFound)
			return
		}
		http.Redirect(w, r, "/#login="+url.QueryEscape(out.Code), http.StatusFound)
	})
}

// reasonFor maps an error to a fixed short reason the page can word.
func reasonFor(err error) string {
	switch {
	case errors.Is(err, ErrNotAllowedUser):
		return "not_allowed"
	case errors.Is(err, ErrLoginExpired):
		return "expired"
	case errors.Is(err, ErrMissingScope):
		return "scope"
	case errors.Is(err, ErrWrongAccount):
		return "wrong_account"
	default:
		return "failed"
	}
}
