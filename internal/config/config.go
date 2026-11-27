// Package config loads the relay configuration. Secrets are never stored in
// the configuration itself: only paths to secret files (read at startup,
// ideally mounted read-only from outside the project tree) and SHA-256
// digests of relay ingest keys.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is the root configuration document.
type Config struct {
	Ingest     IngestConfig     `json:"ingest"`
	Control    ControlConfig    `json:"control"`
	Publishing PublishingConfig `json:"publishing"`
	Channels   []ChannelConfig  `json:"channels"`
	// Access limits who may use the relay to people an admin approves (see AccessConfig).
	Access *AccessConfig `json:"access"`
	// DataDir holds recorded fallback clips (data_dir/clips/<channel>/). It is
	// created with owner-only permissions. Empty disables recording.
	DataDir string `json:"data_dir"`
	// FallbackPadKbps pads black-screen and image fallbacks with filler data
	// the way a constant-bitrate encoder does, so Twitch sees the same bitrate
	// as from OBS: absent follows the input bitrate measured from OBS, 0 turns
	// it off, a number sets the average in kbps (up to 12000).
	FallbackPadKbps *int `json:"fallback_pad_kbps"`
	// FFmpegPath is the ffmpeg binary used to prepare black-screen and image
	// fallbacks (default: LSR_FFMPEG or PATH). It needs libx265.
	FFmpegPath string `json:"ffmpeg_path"`
	// UI holds settings for the pages.
	UI UIConfig `json:"ui"`
	// Twitch enables "sign in with Twitch" and fetching stream keys from the
	// connected account. Needs DataDir.
	Twitch *TwitchConfig `json:"twitch"`

	dir string
}

// UIConfig holds display settings.
type UIConfig struct {
	// RepositoryURL is the project link shown in the footer and credits
	// (default: the project's GitHub address).
	RepositoryURL string `json:"repository_url"`
}

// DefaultRepositoryURL is the project's public address.
const DefaultRepositoryURL = "https://github.com/LuunaVR/Luuna-Stream-Relay"

// TwitchConfig configures the Twitch application used for login. The client
// secret and the account-encryption secret are read from files, never stored
// here.
type TwitchConfig struct {
	ClientID string `json:"client_id"`
	// ClientSecretFile holds the Twitch application's client secret.
	ClientSecretFile string `json:"client_secret_file"`
	// RedirectURL is the callback registered in the Twitch developer console,
	// for example https://relay.example.net/auth/twitch/callback. http is only
	// accepted for localhost.
	RedirectURL string `json:"redirect_url"`
	// EncryptionKeyFile holds the secret that encrypts saved Twitch logins. It
	// should live outside data_dir so a copy of the data cannot be read.
	EncryptionKeyFile string `json:"encryption_key_file"`
	// AdminUserIDs are the numeric Twitch user ids that may use the admin panel
	// (every channel and user). They may always sign in.
	AdminUserIDs []string `json:"admin_user_ids"`
	// SessionHours is how long a browser stays signed in (default 72).
	SessionHours int `json:"session_hours"`
	// TestBaseURL points Twitch calls at a local fake (loopback only).
	TestBaseURL string `json:"test_base_url"`
}

type IngestConfig struct {
	Listen   string `json:"listen"`
	MaxConns int    `json:"max_conns"`
	// PublicURL is the rtmp(s)://host:port/app address OBS publishes to,
	// returned in Enhanced Broadcasting configuration. Defaults to the
	// listen address.
	PublicURL string `json:"public_url"`
	// TLSCertFile and TLSKeyFile make the ingest speak rtmps (RTMP over TLS),
	// which keeps the relay key out of the clear on the internet. Both or
	// neither. The pair is re-read when a proxy renews it.
	TLSCertFile string `json:"tls_cert_file"`
	TLSKeyFile  string `json:"tls_key_file"`
	// TLSAnyServerName turns off the check that a client asks for the host name in
	// public_url. By default, with a host name (not an address) in public_url, a
	// client that asks for another name, or none, is refused before it is shown the
	// certificate: a scan by address learns nothing. OBS asks for the name it connects to.
	TLSAnyServerName bool `json:"tls_any_server_name"`
	// RequireAddressApproval makes a connection that has a channel's key but comes from an
	// address its owner has not approved wait on the dashboard until it is approved. On by
	// default: the key sits in the address OBS is given, where a screenshot or a shared log can
	// show it. Set to false for a relay used only on a trusted network.
	RequireAddressApproval *bool `json:"require_address_approval"`
}

// ApprovalRequired reports whether new addresses must be approved (the default).
func (i IngestConfig) ApprovalRequired() bool {
	return i.RequireAddressApproval == nil || *i.RequireAddressApproval
}

type ControlConfig struct {
	Listen         string `json:"listen"`
	AdminTokenFile string `json:"admin_token_file"`
	// TLSCertFile and TLSKeyFile serve the control page over https. Both or
	// neither. Needed for Twitch login on a public address (Twitch requires an
	// https redirect URL); `lsr-dev mkcert` makes a throwaway one for local use.
	TLSCertFile string `json:"tls_cert_file"`
	TLSKeyFile  string `json:"tls_key_file"`
	// TrustedProxies are the reverse proxies (addresses or CIDR ranges, for
	// example the Docker network the proxy runs in) whose X-Forwarded-For header
	// is believed when counting failed sign-ins and login attempts per client.
	TrustedProxies []string `json:"trusted_proxies"`
}

type PublishingConfig struct {
	AllowPrivateTest bool     `json:"allow_private_test"`
	PublicUnlock     bool     `json:"public_unlock"`
	LocalHosts       []string `json:"local_hosts"`
}

type OutputConfig struct {
	ServerURL     string `json:"server_url"`
	StreamKeyFile string `json:"stream_key_file"`
	// StreamKeySource is "file" (default: stream_key_file) or "twitch" (fetched
	// from the owner's connected Twitch account when a session starts).
	StreamKeySource string `json:"stream_key_source"`
	Mode            string `json:"mode"`
	// EnhancedBroadcasting makes the relay negotiate the outgoing session
	// through GetClientConfiguration (requests from OBS are proxied); the
	// ingest endpoint then comes from the negotiation, not ServerURL.
	EnhancedBroadcasting bool `json:"enhanced_broadcasting"`
	// ConfigURL overrides the GetClientConfiguration upstream (default:
	// Twitch). Local fakes are used for testing.
	ConfigURL string `json:"config_url"`
}

// AccessConfig turns on the approval list: anyone can sign in with Twitch, but only the
// admins, the owners of the channels in this file and the people an admin approves can
// use the relay. Everyone else is told so and can ask for access, after accepting the
// terms. Approving someone makes a channel for them from Channel.
type AccessConfig struct {
	Enabled bool `json:"enabled"`
	// Channel is the template of the channel made for each approved person: its output
	// (stream_key_source must be twitch), delay and fallback timing. id, twitch_user_id,
	// ingest_key_sha256 and fallback_clip are left out: they belong to the person.
	Channel ChannelConfig `json:"channel"`
}

type ChannelConfig struct {
	ID string `json:"id"`
	// TwitchUserID is the numeric Twitch account that owns this channel. That
	// account may sign in and control the channel, and is the only account
	// whose stream key it uses.
	TwitchUserID    string       `json:"twitch_user_id"`
	IngestKeySHA256 string       `json:"ingest_key_sha256"`
	FallbackClip    string       `json:"fallback_clip"`
	Output          OutputConfig `json:"output"`
	DelayMS         int          `json:"delay_ms"`
	StallTimeoutMS  int          `json:"stall_timeout_ms"`
	ReturnStableMS  int          `json:"return_stable_ms"`
	// MaxFallbackSec is the default time one outage may last on the fallback
	// before the broadcast ends; a streamer can pick another in the dashboard.
	// 0 means 600 (10 minutes); the most allowed is 1800.
	MaxFallbackSec  int   `json:"max_fallback_s"`
	RequireFallback *bool `json:"require_fallback"`
}

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	userIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// Load reads and validates a configuration file. Relative paths inside it
// are resolved against the file's directory.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	var c Config
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	c.dir = filepath.Dir(abs)
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) validate() error {
	if c.Ingest.Listen == "" {
		c.Ingest.Listen = "127.0.0.1:1935"
	}
	if c.Control.Listen == "" {
		c.Control.Listen = "127.0.0.1:8080"
	}
	if p := c.FallbackPadKbps; p != nil && (*p < 0 || *p > 12000) {
		return errors.New("config: fallback_pad_kbps must be between 0 and 12000")
	}
	if c.UI.RepositoryURL == "" {
		c.UI.RepositoryURL = DefaultRepositoryURL
	}
	if !strings.HasPrefix(c.UI.RepositoryURL, "https://") {
		return errors.New("config: ui.repository_url must be an https address")
	}
	if (c.Control.TLSCertFile == "") != (c.Control.TLSKeyFile == "") {
		return errors.New("config: control.tls_cert_file and control.tls_key_file must be set together")
	}
	for _, e := range c.Control.TrustedProxies {
		if _, err := netip.ParsePrefix(e); err != nil {
			if _, err := netip.ParseAddr(e); err != nil {
				return errors.New("config: control.trusted_proxies must be addresses or CIDR ranges")
			}
		}
	}
	if (c.Ingest.TLSCertFile == "") != (c.Ingest.TLSKeyFile == "") {
		return errors.New("config: ingest.tls_cert_file and ingest.tls_key_file must be set together")
	}
	if c.Ingest.PublicURL == "" {
		scheme := "rtmp"
		if c.Ingest.TLSCertFile != "" {
			scheme = "rtmps"
		}
		c.Ingest.PublicURL = scheme + "://" + c.Ingest.Listen + "/app"
	}
	if len(c.Channels) == 0 {
		return errors.New("config: at least one channel is required")
	}
	if t := c.Twitch; t != nil {
		if c.DataDir == "" {
			return errors.New("config: twitch needs data_dir (saved logins are stored there)")
		}
		if t.ClientID == "" || t.ClientSecretFile == "" || t.RedirectURL == "" || t.EncryptionKeyFile == "" {
			return errors.New("config: twitch needs client_id, client_secret_file, redirect_url and encryption_key_file")
		}
		for _, id := range t.AdminUserIDs {
			if !userIDPattern.MatchString(id) {
				return fmt.Errorf("config: twitch.admin_user_ids must be numeric Twitch user ids")
			}
		}
		if t.SessionHours < 0 || t.SessionHours > 24*90 {
			return errors.New("config: twitch.session_hours must be between 0 and 2160")
		}
	}
	seen := map[string]bool{}
	for i := range c.Channels {
		ch := &c.Channels[i]
		if err := c.validateChannel(ch, seen); err != nil {
			return err
		}
	}
	if a := c.Access; a != nil && a.Enabled {
		if c.Twitch == nil || c.DataDir == "" {
			return errors.New("config: access needs the twitch section and data_dir (the list of people is stored there)")
		}
		t := a.Channel
		if t.ID != "" || t.TwitchUserID != "" || t.IngestKeySHA256 != "" || t.FallbackClip != "" {
			return errors.New("config: access.channel must not set id, twitch_user_id, ingest_key_sha256 or fallback_clip (they belong to each person)")
		}
		if t.Output.StreamKeySource != "twitch" {
			return errors.New("config: access.channel.output.stream_key_source must be twitch (each person's own stream key is read from their own account)")
		}
		t.ID, t.TwitchUserID = "template", "1"
		if err := c.validateChannel(&t, map[string]bool{}); err != nil {
			return err
		}
	}
	return nil
}

// validateChannel checks one channel (or the template for approved people).
func (c *Config) validateChannel(ch *ChannelConfig, seen map[string]bool) error {
	if !idPattern.MatchString(ch.ID) {
		return fmt.Errorf("config: channel id %q must match %s", ch.ID, idPattern)
	}
	if seen[ch.ID] {
		return fmt.Errorf("config: duplicate channel id %q", ch.ID)
	}
	seen[ch.ID] = true
	if ch.IngestKeySHA256 != "" && len(ch.IngestKeySHA256) != 64 {
		return fmt.Errorf("config: channel %s: ingest_key_sha256 must be a SHA-256 hex digest (or left out: the relay then makes the channel's key, shown on the dashboard)", ch.ID)
	}
	if ch.TwitchUserID != "" && !userIDPattern.MatchString(ch.TwitchUserID) {
		return fmt.Errorf("config: channel %s: twitch_user_id must be the numeric Twitch user id", ch.ID)
	}
	switch ch.Output.StreamKeySource {
	case "", "file":
	case "twitch":
		if c.Twitch == nil || ch.TwitchUserID == "" {
			return fmt.Errorf("config: channel %s: stream_key_source twitch needs the twitch section and twitch_user_id", ch.ID)
		}
	default:
		return fmt.Errorf("config: channel %s: stream_key_source must be file or twitch", ch.ID)
	}
	switch ch.Output.Mode {
	case "local", "private-test", "public":
	default:
		return fmt.Errorf("config: channel %s: output.mode must be local, private-test or public", ch.ID)
	}
	if ch.MaxFallbackSec < 0 || ch.MaxFallbackSec > 30*60 {
		return fmt.Errorf("config: channel %s: max_fallback_s must be between 0 (the default, 10 minutes) and 1800 (30 minutes); there is no unlimited setting", ch.ID)
	}
	if strings.Contains(ch.Output.ServerURL, "?") || strings.Contains(ch.Output.ServerURL, "@") {
		return fmt.Errorf("config: channel %s: server_url must not contain credentials or a query; use stream_key_file", ch.ID)
	}
	return nil
}

// Resolve returns p relative to the configuration file directory.
func (c *Config) Resolve(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.dir, p)
}

// ReadSecretFile reads a single-line secret, trimming surrounding whitespace.
// The value must never be logged.
func ReadSecretFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("secret file path is empty")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		// Do not include file contents; the path itself is configuration.
		return "", fmt.Errorf("cannot read secret file: %w", err)
	}
	s := strings.TrimSpace(string(b))
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return "", errors.New("secret file must contain exactly one non-empty line")
	}
	return s, nil
}
