// Package ebconfig implements the relay side of Twitch Enhanced Broadcasting
// configuration ("GetClientConfiguration", Amazon IVS multitrack video).
//
// OBS is pointed at the relay (OBS's --config-url flag, or a future plugin
// service) and sends its normal configuration request carrying the relay
// ingest key. The proxy:
//
//  1. authenticates the relay key and finds the channel;
//  2. replaces the key with the channel's Twitch stream key (server-side
//     only), forcing "?bandwidthtest=true" in private-test mode exactly as
//     OBS's own bandwidth-test option does;
//  3. forwards OBS's request body otherwise unchanged (real capabilities, no
//     fabricated hardware data) to the configured upstream;
//  4. keeps the upstream answer (ingest endpoint, temporary key, config_id)
//     privately for the outgoing session;
//  5. returns the same encoder/audio configuration to OBS with the ingest
//     endpoint rewritten to the relay and no Twitch credential.
//
// While an outgoing session is active, repeated requests (OBS restart) are
// answered from the cached configuration without contacting the upstream, so
// OBS encodes exactly what the running session negotiated.
package ebconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
)

// TwitchConfigURL is the GetClientConfiguration endpoint OBS uses for Twitch
// (plugins/rtmp-services/data/services.json).
const TwitchConfigURL = "https://ingest.twitch.tv/api/v3/GetClientConfiguration"

// Negotiated is the outcome of one upstream negotiation. Key is secret.
type Negotiated struct {
	ConfigID   string
	ServerURL  string // rtmp(s)://host/app, no key
	Key        string // full publish name: key + query (bandwidthtest, clientConfigId)
	Mode       publish.Mode
	ObtainedAt time.Time
	// obsResponse is the response returned to OBS (no Twitch credentials).
	obsResponse []byte
}

// Target returns the outgoing publish target.
func (n *Negotiated) Target() publish.Target {
	return publish.Target{ServerURL: n.ServerURL, Key: n.Key, Mode: n.Mode}
}

func (c *Channel) mode() publish.Mode {
	if c.ModeNow != nil {
		return c.ModeNow()
	}
	return c.Mode
}

// Channel describes how one channel negotiates.
type Channel struct {
	ID string
	// UpstreamURL is the GetClientConfiguration endpoint (Twitch or a local
	// fake). It is checked against the publishing lock like an RTMP target.
	UpstreamURL string
	Mode        publish.Mode
	// ModeNow, when set, gives the mode in force right now (it can change while
	// the relay runs, with the streamer's Test Broadcast setting); Mode is used
	// otherwise.
	ModeNow func() publish.Mode
	// TwitchKey returns the stream key at negotiation time (read from a
	// secret file; never logged).
	TwitchKey func() (string, error)
	// SessionActive reports whether an outgoing session is running; while
	// it is, the cached configuration is reused.
	SessionActive func() bool
	// RelayIngestURL is the rtmp(s)://host:port/app OBS should publish to.
	RelayIngestURL string
}

// Proxy serves GetClientConfiguration requests from OBS.
type Proxy struct {
	Lookup func(relayKey string) (channelID string, ok bool)
	Policy publish.Policy
	Client *http.Client

	mu       sync.Mutex
	channels map[string]*Channel
	current  map[string]*Negotiated
}

// NewProxy creates a proxy.
func NewProxy(lookup func(string) (string, bool), policy publish.Policy, channels []*Channel) *Proxy {
	p := &Proxy{
		Lookup:   lookup,
		Policy:   policy,
		Client:   &http.Client{Timeout: 10 * time.Second},
		channels: map[string]*Channel{},
		current:  map[string]*Negotiated{},
	}
	for _, c := range channels {
		p.channels[c.ID] = c
	}
	return p
}

// Current returns the latest negotiation for a channel, if any.
func (p *Proxy) Current(channelID string) (*Negotiated, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.current[channelID]
	return n, ok
}

var (
	errBadRequest   = errors.New("malformed configuration request")
	errUnauthorized = errors.New("unknown relay key")
)

// maxBody bounds request and upstream response sizes.
const maxBody = 256 << 10

// ServeHTTP handles POST requests from OBS.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		writeStatus(w, http.StatusBadRequest, errBadRequest)
		return
	}
	out, code, err := p.Handle(r.Context(), body)
	if err != nil {
		writeStatus(w, code, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// writeStatus answers in the GetClientConfiguration error shape so OBS shows
// a readable message ("status.html_en_us").
func writeStatus(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": map[string]any{"result": "error", "html_en_us": "Luuna Stream Relay: " + err.Error()},
	})
}

// Handle processes one request body and returns the response for OBS.
func (p *Proxy) Handle(ctx context.Context, body []byte) ([]byte, int, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, http.StatusBadRequest, errBadRequest
	}
	var presented string
	if err := json.Unmarshal(req["authentication"], &presented); err != nil || presented == "" {
		return nil, http.StatusBadRequest, errBadRequest
	}
	// OBS may append query parameters (e.g. its own bandwidth-test flag);
	// the relay decides the mode server-side, so they are ignored.
	relayKey, _, _ := strings.Cut(presented, "?")
	id, ok := p.Lookup(relayKey)
	if !ok {
		return nil, http.StatusForbidden, errUnauthorized
	}
	p.mu.Lock()
	ch := p.channels[id]
	cached := p.current[id]
	p.mu.Unlock()
	if ch == nil {
		return nil, http.StatusForbidden, errUnauthorized
	}
	if cached != nil && ch.SessionActive != nil && ch.SessionActive() {
		return cached.obsResponse, http.StatusOK, nil
	}

	n, err := p.negotiate(ctx, ch, req, relayKey)
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	p.mu.Lock()
	p.current[id] = n
	p.mu.Unlock()
	return n.obsResponse, http.StatusOK, nil
}

func (p *Proxy) negotiate(ctx context.Context, ch *Channel, req map[string]json.RawMessage, relayKey string) (*Negotiated, error) {
	if err := p.checkUpstream(ch); err != nil {
		return nil, err
	}
	twitchKey, err := ch.TwitchKey()
	if err != nil {
		return nil, errors.New("stream key unavailable")
	}
	userKey := twitchKey
	if ch.mode() == publish.ModePrivateTest {
		userKey += "?bandwidthtest=true"
	}
	auth, _ := json.Marshal(userKey)
	req["authentication"] = auth
	fwd, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, ch.UpstreamURL, bytes.NewReader(fwd))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := p.Client.Do(hreq)
	if err != nil {
		return nil, errors.New("configuration service unreachable")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return nil, errors.New("invalid configuration response")
	}
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("invalid configuration response (HTTP %d)", resp.StatusCode)
	}
	if msg := statusError(cfg); msg != "" {
		return nil, fmt.Errorf("configuration refused: %s", msg)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("configuration service returned HTTP %d", resp.StatusCode)
	}

	var meta struct {
		ConfigID string `json:"config_id"`
	}
	_ = json.Unmarshal(cfg["meta"], &meta)
	var endpoints []struct {
		Protocol       string `json:"protocol"`
		URLTemplate    string `json:"url_template"`
		Authentication string `json:"authentication"`
	}
	if err := json.Unmarshal(cfg["ingest_endpoints"], &endpoints); err != nil || len(endpoints) == 0 {
		return nil, errors.New("configuration has no ingest endpoints")
	}
	// Prefer RTMPS for the relay's own outgoing connection.
	best := endpoints[0]
	for _, e := range endpoints {
		if strings.EqualFold(e.Protocol, "RTMPS") {
			best = e
			break
		}
	}
	server, ok := strings.CutSuffix(best.URLTemplate, "/{stream_key}")
	if !ok {
		return nil, errors.New("unexpected ingest url_template")
	}
	if _, err := rtmp.ParseEndpoint(server); err != nil {
		return nil, errors.New("invalid ingest endpoint in configuration")
	}

	// Publish name exactly as OBS builds it: the temporary key if supplied,
	// else the user's key, plus the user key's query items, plus
	// clientConfigId.
	// Any query already present on either value is dropped: the relay owns
	// the query (bandwidthtest, clientConfigId) so the final name is always
	// well-formed and the private-test flag cannot be shadowed.
	base, q := twitchKey, url.Values{}
	if best.Authentication != "" {
		base = best.Authentication
	}
	base, _, _ = strings.Cut(base, "?")
	if ch.mode() == publish.ModePrivateTest {
		q.Set("bandwidthtest", "true")
	}
	if meta.ConfigID != "" {
		q.Set("clientConfigId", meta.ConfigID)
	}
	key := base
	if len(q) > 0 {
		key += "?" + q.Encode()
	}

	// Response for OBS: same configuration, relay ingest, relay key, no
	// upstream credential.
	relayEndpoint, _ := json.Marshal([]map[string]string{{
		"protocol":       strings.ToUpper(strings.SplitN(ch.RelayIngestURL, ":", 2)[0]),
		"url_template":   strings.TrimSuffix(ch.RelayIngestURL, "/") + "/{stream_key}",
		"authentication": relayKey,
	}})
	cfg["ingest_endpoints"] = relayEndpoint
	obsResp, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return &Negotiated{
		ConfigID:    meta.ConfigID,
		ServerURL:   server,
		Key:         key,
		Mode:        ch.mode(),
		ObtainedAt:  time.Now(),
		obsResponse: obsResp,
	}, nil
}

// checkUpstream applies the publishing lock to the configuration request:
// contacting a real service with the owner's key is as sensitive as
// publishing to it.
func (p *Proxy) checkUpstream(ch *Channel) error {
	u, err := url.Parse(ch.UpstreamURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("invalid configuration upstream URL")
	}
	// Reuse the RTMP target rules by expressing the host as an RTMP URL.
	_, err = p.Policy.Authorize(publish.Target{ServerURL: "rtmp://" + u.Host + "/check", Mode: ch.mode()})
	if err != nil {
		return err
	}
	if u.Scheme == "http" && !isLocalHost(u.Hostname()) {
		return errors.New("remote configuration upstream must use HTTPS")
	}
	return nil
}

func isLocalHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && (a.IsLoopback() || a.IsPrivate())
}

func statusError(cfg map[string]json.RawMessage) string {
	var st struct {
		Result string `json:"result"`
		HTML   string `json:"html_en_us"`
	}
	if err := json.Unmarshal(cfg["status"], &st); err != nil || st.Result != "error" {
		return ""
	}
	// Keep the message short and free of markup; it can be shown to users.
	msg := st.HTML
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return strings.Map(func(r rune) rune {
		if r == '<' || r == '>' {
			return ' '
		}
		return r
	}, msg)
}
