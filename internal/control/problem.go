package control

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Problem codes. They are stable and machine readable: the pages and scripts
// branch on the code, never on the human text.
const (
	codeUnauthorized      = "unauthorized"
	codeForbidden         = "forbidden"
	codeNotFound          = "not_found"
	codeMethodNotAllowed  = "method_not_allowed"
	codeInvalidRequest    = "invalid_request"
	codeUnsupportedMedia  = "unsupported_media_type"
	codeTooLarge          = "request_too_large"
	codeRateLimited       = "rate_limited"
	codeModeMismatch      = "mode_mismatch"
	codeModeActive        = "mode_active"
	codeNoInput           = "no_input"
	codeNoFallback        = "no_fallback"
	codeNotInOutage       = "not_in_outage"
	codeStreamRunning     = "stream_running"
	codeTermsRequired     = "terms_required"
	codeTermsChanged      = "terms_changed"
	codePublishDenied     = "publish_denied"
	codeTwitchReconnect   = "twitch_reconnect"
	codeRecordingBusy     = "recording_busy"
	codeRecordingNoInput  = "recording_no_input"
	codeRecordingLength   = "recording_length"
	codeRecordingDisabled = "recording_disabled"
	codeGenerationBusy    = "generation_busy"
	codeGenerationNA      = "generation_unavailable"
	codeUnsupportedImage  = "unsupported_image"
	codeUnsupportedVideo  = "unsupported_video"
	codeUnavailable       = "unavailable"
	codeUpstream          = "upstream_error"
	codeInternal          = "internal_error"
	codeTooManyAddresses  = "too_many_addresses"
)

var problemTitles = map[string]string{
	codeUnauthorized:      "Not signed in",
	codeForbidden:         "Not allowed for this sign-in",
	codeNotFound:          "Not found",
	codeMethodNotAllowed:  "Method not allowed",
	codeInvalidRequest:    "Invalid request",
	codeUnsupportedMedia:  "Unsupported media type",
	codeTooLarge:          "Request too large",
	codeRateLimited:       "Too many requests",
	codeTooManyAddresses:  "Too many approved addresses",
	codeModeMismatch:      "Mode confirmation does not match",
	codeModeActive:        "A session is running in another mode",
	codeNoInput:           "No valid input",
	codeNoFallback:        "No compatible fallback video",
	codeNotInOutage:       "The stream is not on the fallback",
	codeStreamRunning:     "Stop the stream first",
	codeTermsRequired:     "The terms have to be accepted",
	codeTermsChanged:      "The terms have changed",
	codePublishDenied:     "Destination denied",
	codeTwitchReconnect:   "Twitch needs to be connected again",
	codeRecordingBusy:     "A recording is already running",
	codeRecordingNoInput:  "Nothing to record",
	codeRecordingLength:   "Invalid recording length",
	codeRecordingDisabled: "Recording is not set up",
	codeGenerationBusy:    "A fallback is already being prepared",
	codeGenerationNA:      "Cannot prepare a fallback right now",
	codeUnsupportedImage:  "Picture not accepted",
	codeUnsupportedVideo:  "Video not accepted",
	codeUnavailable:       "Temporarily unavailable",
	codeUpstream:          "Twitch could not be reached",
	codeInternal:          "Internal error",
}

// problem is an RFC 9457 "problem details" document.
type problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail,omitempty"`
	Code      string `json:"code"`
	RequestID string `json:"requestId,omitempty"`
	// Extensions that carry no secret, for example the configured mode.
	ConfiguredMode string `json:"configuredMode,omitempty"`
}

// fail writes an application/problem+json response.
func fail(w http.ResponseWriter, r *http.Request, status int, code, detail string) {
	failWith(w, r, problem{Status: status, Code: code, Detail: detail})
}

func failWith(w http.ResponseWriter, r *http.Request, p problem) {
	if p.Title == "" {
		p.Title = problemTitles[p.Code]
	}
	p.Type = "urn:lsr:problem:" + p.Code
	p.RequestID = requestIDOf(r)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// writeJSON writes a JSON success body.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type requestIDKey struct{}

func requestIDOf(r *http.Request) string {
	id, _ := r.Context().Value(requestIDKey{}).(string)
	return id
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// peerIP is the TCP peer's address.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// clientIP is the address the rate limits count. Forwarding headers can be
// forged by anyone, so X-Forwarded-For is only read when the TCP peer is one of
// the configured trusted proxies (SetTrustedProxies); then the first address,
// walking from the right, that is not itself a trusted proxy is the client.
// Without trusted proxies it is just the peer, so behind an unconfigured proxy
// every user shares one budget, which only makes the limits stricter.
func (s *Server) clientIP(r *http.Request) string {
	peer := peerIP(r)
	if len(s.trusted) == 0 {
		return peer
	}
	pa, err := netip.ParseAddr(peer)
	if err != nil || !s.isTrusted(pa) {
		return peer
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				hops = append(hops, h)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(hops[i])
		if err != nil {
			return peer // a malformed header is not believed
		}
		if !s.isTrusted(a.Unmap()) {
			return a.Unmap().String()
		}
	}
	return peer
}

func (s *Server) isTrusted(a netip.Addr) bool {
	for _, p := range s.trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}
