package ebconfig

// The no-launch-option setup: OBS (32.2 or newer) is given the configuration by hand, in
// Settings > Stream > Custom, with "Enable Config Override" and a block of JSON pasted
// into its box. It then never asks for a configuration, so the relay asks for it
// itself: Prepare makes the request OBS would have made (a description of the machine and
// the video settings), sends it to the configuration service with the streamer's own
// key, and returns what OBS should be given. The answer's ingest address is the relay's.
// When the stream starts, the same negotiation (or a fresh one) gives the relay the
// real address, key and configuration id for its own connection to Twitch.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// maxAge is how long a negotiation is trusted for starting a session (the temporary key
// in the answer does not last for ever). Older ones are made again.
const maxAge = 15 * time.Minute

// Settings are what the configuration request is made for: the video OBS is set to.
type Settings struct {
	Width, Height, FPS int
}

// DefaultSettings are used when nothing was asked for.
var DefaultSettings = Settings{Width: 1920, Height: 1080, FPS: 60}

// Valid keeps the numbers to what OBS can do.
func (s Settings) Valid() bool {
	return s.Width >= 640 && s.Width <= 7680 && s.Height >= 360 && s.Height <= 4320 && s.FPS >= 24 && s.FPS <= 120
}

// requestTemplate is the request OBS (33.0) makes, for a typical modern NVIDIA computer:
// what the service needs to choose encoders. The streamer's machine is not read (the relay
// cannot see it), so this is the one machine every setup is made for; an AMD or Intel
// GPU or software encoder is not covered yet. The canvases are filled in from Settings.
// There is no credential in it: the key is added when it is sent.
const requestTemplate = `{
 "capabilities": {
  "cpu": {"logical_cores": 16, "name": "AMD Ryzen 7 7800X3D 8-Core Processor", "physical_cores": 8, "speed": 4200},
  "gaming_features": {"game_bar_enabled": false, "game_dvr_allowed": null, "game_dvr_bg_recording": false, "game_dvr_enabled": false, "game_mode_enabled": null, "hags_enabled": false},
  "gpu": [{"dedicated_video_memory": 25314721792, "device_id": 9860, "driver_version": "32.0.16.2101", "model": "NVIDIA GeForce RTX 4090", "shared_system_memory": 68261859328, "vendor_id": 4318}],
  "memory": {"free": 34359738368, "total": 68719476736},
  "system": {"arm": false, "armEmulation": false, "bits": 64, "build": 19045, "name": "Windows", "release": "22H2", "revision": "7846", "version": "10.0"}
 },
 "client": {"name": "obs-studio", "supported_codecs": ["h264", "av1", "h265"], "version": "33.0.3"},
 "preferences": {
  "audio_channels": 2, "audio_fixed_buffering": false, "audio_max_buffering_ms": 960, "audio_samples_per_sec": 48000,
  "canvases": [],
  "composition_gpu_index": 0, "maximum_aggregate_bitrate": null, "maximum_video_tracks": null, "vod_track_audio": true
 },
 "schema_version": "2025-01-25",
 "service": "IVS"
}`

// request builds the configuration request for the video settings.
func request(s Settings) (map[string]json.RawMessage, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal([]byte(requestTemplate), &req); err != nil {
		return nil, err
	}
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(req["preferences"], &prefs); err != nil {
		return nil, err
	}
	canvas := []map[string]any{{
		"canvas_height": s.Height, "canvas_width": s.Width, "height": s.Height, "width": s.Width,
		"framerate": map[string]int{"denominator": 1, "numerator": s.FPS},
	}}
	prefs["canvases"], _ = json.Marshal(canvas)
	req["preferences"], _ = json.Marshal(prefs)
	return req, nil
}

// Prepare asks the configuration service for a channel without OBS asking, and returns
// the JSON to paste into OBS's Config Override box (the relay's address and the channel's
// relay key in place of the service's). The answer is also kept for starting the stream.
func (p *Proxy) Prepare(ctx context.Context, channelID string, s Settings) ([]byte, error) {
	if !s.Valid() {
		return nil, errors.New("the video size or frame rate is out of range")
	}
	p.mu.Lock()
	ch := p.channels[channelID]
	cached := p.current[channelID]
	p.mu.Unlock()
	if ch == nil || ch.RelayKey == nil {
		return nil, errors.New("this channel does not use Enhanced Broadcasting")
	}
	// While a stream runs, what it negotiated stays (OBS must keep encoding for it).
	if cached != nil && ch.SessionActive != nil && ch.SessionActive() {
		return indent(cached.obsResponse), nil
	}
	n, err := p.makeNegotiation(ctx, ch, s)
	if err != nil {
		return nil, err
	}
	return indent(n.obsResponse), nil
}

// PrepareOBS is Prepare for the control API: the video size and frame rate as numbers.
func (p *Proxy) PrepareOBS(ctx context.Context, channelID string, width, height, fps int) ([]byte, error) {
	return p.Prepare(ctx, channelID, Settings{Width: width, Height: height, FPS: fps})
}

func (p *Proxy) makeNegotiation(ctx context.Context, ch *Channel, s Settings) (*Negotiated, error) {
	relayKey, err := ch.RelayKey()
	if err != nil || relayKey == "" {
		return nil, errors.New("the relay key is not available")
	}
	req, err := request(s)
	if err != nil {
		return nil, err
	}
	n, err := p.negotiate(ctx, ch, req, relayKey)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.current[ch.ID] = n
	p.last[ch.ID] = s
	p.mu.Unlock()
	return n, nil
}

// Ensure is what starting a stream uses for the outgoing connection: the negotiation OBS's
// own request made (launch option), or the one made by Prepare, when it is recent; otherwise
// a new one for the video settings last used (or the default).
func (p *Proxy) Ensure(ctx context.Context, channelID string) (*Negotiated, error) {
	p.mu.Lock()
	ch := p.channels[channelID]
	cached := p.current[channelID]
	s, ok := p.last[channelID]
	p.mu.Unlock()
	if cached != nil && time.Since(cached.ObtainedAt) < maxAge {
		return cached, nil
	}
	if ch == nil || ch.RelayKey == nil {
		if cached != nil {
			return cached, nil
		}
		return nil, errors.New("no Enhanced Broadcasting configuration negotiated yet: start streaming in OBS first")
	}
	if !ok {
		s = DefaultSettings
	}
	n, err := p.makeNegotiation(ctx, ch, s)
	if err != nil {
		return nil, fmt.Errorf("could not get the configuration: %w", err)
	}
	return n, nil
}

// indent makes the JSON readable for pasting.
func indent(b []byte) []byte {
	var out bytes.Buffer
	if json.Indent(&out, b, "", "  ") != nil {
		return b
	}
	return out.Bytes()
}
