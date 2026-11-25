// Command luuna-relay runs the Luuna Stream Relay service.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/certreload"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/clipgen"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/config"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/control"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/ebconfig"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/ingest"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/logbuf"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relaykeys"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/usage"
)

// version is set at build time (-ldflags "-X main.version=..."); "dev" otherwise.
var version = "dev"

func main() {
	cfgPath := flag.String("config", "", "path to the relay configuration file (JSON)")
	health := flag.Bool("healthcheck", false, "check a running relay's /readyz (for container health checks) and exit 0 if ready")
	flag.Parse()
	if *health {
		os.Exit(healthcheck(*cfgPath))
	}
	// The admin view reads recent log lines from memory; the normal log goes to
	// stderr as before.
	logs := logbuf.New(2000)
	log := slog.New(logbuf.Tee(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}), logs.Handler(slog.LevelInfo)))
	if err := run(*cfgPath, log, logs); err != nil {
		log.Error("relay stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(cfgPath string, log *slog.Logger, logs *logbuf.Buffer) error {
	if cfgPath == "" {
		return errors.New("-config is required")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	policy := publish.EffectivePolicy(cfg.Publishing.AllowPrivateTest, cfg.Publishing.PublicUnlock, cfg.Publishing.LocalHosts)
	log.Info("publishing lock", "private_test_allowed", policy.AllowPrivateTest, "public_unlocked", policy.PublicUnlocked)

	generator := clipgen.New(cfg.Resolve(cfg.FFmpegPath))
	if cfg.DataDir != "" {
		if err := generator.Available(); err != nil {
			log.Warn("black-screen and image fallbacks are unavailable until FFmpeg with x265 is installed", "reason", err.Error())
		}
	}
	accounts, err := newAccounts(cfg, log)
	if err != nil {
		return err
	}
	var creds []ingest.Credential
	entries := map[string]control.ChannelEntry{}
	var ebChannels []*ebconfig.Channel
	// Finished stream sessions (hours, data, fallback time) for the admin view.
	usagePath := ""
	if cfg.DataDir != "" {
		usagePath = filepath.Join(cfg.Resolve(cfg.DataDir), "usage.jsonl")
	}
	usageStore, err := usage.New(usagePath)
	if err != nil {
		return fmt.Errorf("usage records: %w", err)
	}
	defer usageStore.Close()
	var proxy *ebconfig.Proxy // assigned below; referenced lazily by targets
	var channels []*relay.Channel
	defer func() {
		for _, ch := range channels {
			ch.Close()
		}
	}()
	for _, cc := range cfg.Channels {
		var hash [32]byte
		hasHash := cc.IngestKeySHA256 != ""
		if hasHash {
			var err error
			if hash, err = ingest.ParseKeyHash(cc.IngestKeySHA256); err != nil {
				return fmt.Errorf("channel %s: %w", cc.ID, err)
			}
		}
		rc := relay.Config{
			Delay:           time.Duration(cc.DelayMS) * time.Millisecond,
			StallTimeout:    time.Duration(cc.StallTimeoutMS) * time.Millisecond,
			ReturnStable:    time.Duration(cc.ReturnStableMS) * time.Millisecond,
			MaxFallback:     time.Duration(cc.MaxFallbackSec) * time.Second,
			RequireFallback: cc.RequireFallback == nil || *cc.RequireFallback,
			Policy:          policy,
			Usage:           usageStore,
		}
		clipDir := ""
		if cfg.DataDir != "" {
			clipDir = filepath.Join(cfg.Resolve(cfg.DataDir), "clips", cc.ID)
			rc.ClipDir = clipDir
			rc.Generator = generator
			switch p := cfg.FallbackPadKbps; {
			case p == nil: // follow the measured input bitrate
			case *p == 0:
				rc.PadKbps = -1
			default:
				rc.PadKbps = *p
			}
		}
		ch := relay.NewChannel(cc.ID, rc)
		channels = append(channels, ch)
		// A clip saved by an earlier run (recorded or prepared) is loaded by the
		// channel itself and takes precedence over the configured file.
		recorded := false
		if st, err := ch.Status(); err == nil && st.Fallback.Loaded {
			recorded = true
			log.Info("saved fallback clip loaded", "channel", cc.ID, "source", st.Fallback.Source)
		} else if clipDir != "" {
			if _, serr := os.Stat(relay.ClipPath(clipDir)); serr == nil {
				log.Warn("saved fallback clip not usable", "channel", cc.ID)
			}
		}
		if cc.FallbackClip != "" && !recorded {
			if err := loadClip(ch, cfg.Resolve(cc.FallbackClip)); err != nil {
				// A broken clip is reported, not fatal: starting is refused
				// later if a compatible fallback is required.
				log.Warn("fallback clip not loaded", "channel", cc.ID, "error", err.Error())
			}
		}
		out := cc.Output
		keyFile := cfg.Resolve(out.StreamKeyFile)
		readKey := func() (string, error) { return config.ReadSecretFile(keyFile) }
		keySource := "file"
		if out.StreamKeySource == "twitch" {
			// The key is fetched from the owner's connected Twitch account
			// each time it is needed, and never stored.
			keySource = "twitch"
			owner := cc.TwitchUserID
			readKey = func() (string, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				return accounts.StreamKey(ctx, owner)
			}
		}
		// The configured mode is the most this channel may do; the streamer's Test
		// Broadcast setting (on by default) turns "public" into a private test.
		configured := publish.Mode(out.Mode)
		modeNow := func() publish.Mode {
			st, err := ch.Settings()
			return publish.Effective(configured, err != nil || st.TestBroadcastOn())
		}
		target := func() (publish.Target, error) {
			key, err := readKey()
			if err != nil {
				return publish.Target{}, err
			}
			return publish.Target{ServerURL: out.ServerURL, Key: key, Mode: modeNow()}, nil
		}
		if out.EnhancedBroadcasting {
			id := cc.ID
			upstream := out.ConfigURL
			if upstream == "" {
				upstream = ebconfig.TwitchConfigURL
			}
			ebChannels = append(ebChannels, &ebconfig.Channel{
				ID:          id,
				UpstreamURL: upstream,
				Mode:        configured,
				ModeNow:     modeNow,
				TwitchKey:   readKey,
				SessionActive: func() bool {
					st, err := ch.Status()
					return err == nil && st.Output != relay.OutputIdle
				},
				RelayIngestURL: cfg.Ingest.PublicURL,
			})
			target = func() (publish.Target, error) {
				n, ok := proxy.Current(id)
				if !ok {
					return publish.Target{}, errors.New("no Enhanced Broadcasting configuration negotiated yet: start streaming in OBS first")
				}
				return n.Target(), nil
			}
		}
		entries[cc.ID] = control.ChannelEntry{Channel: ch, Mode: publish.Mode(out.Mode), Target: target, OwnerTwitchID: cc.TwitchUserID, KeySource: keySource,
			IngestURL: cfg.Ingest.PublicURL, EnhancedBroadcasting: out.EnhancedBroadcasting}
		if hasHash {
			creds = append(creds, ingest.Credential{KeySHA256: hash, Channel: ch})
		}
	}

	token, err := config.ReadSecretFile(cfg.Resolve(cfg.Control.AdminTokenFile))
	if err != nil {
		return fmt.Errorf("admin token: %w", err)
	}
	// The keys the relay makes for each channel (shown on the dashboard). Kept in
	// the data directory; without one they live in memory and change on restart.
	keysPath := ""
	if cfg.DataDir != "" {
		keysPath = filepath.Join(cfg.Resolve(cfg.DataDir), "relay-keys.json")
	} else if len(entries) > 0 {
		log.Warn("no data_dir: relay keys made by the relay are kept in memory and change when it restarts")
	}
	relayKeys, err := relaykeys.New(keysPath)
	if err != nil {
		return err
	}
	relayKeys.SetSecret(token)
	srv := ingest.NewServer(creds, ingest.Options{MaxConns: cfg.Ingest.MaxConns, Logger: log, Extra: func(key string) *relay.Channel {
		if id, ok := relayKeys.Lookup(key); ok {
			if e, ok := entries[id]; ok {
				return e.Channel
			}
		}
		return nil
	}})
	var ebHandler http.Handler
	if len(ebChannels) > 0 {
		proxy = ebconfig.NewProxy(func(key string) (string, bool) {
			if ch := srv.Lookup(key); ch != nil {
				return ch.ID(), true
			}
			return "", false
		}, policy, ebChannels)
		ebHandler = proxy
		log.Info("enhanced broadcasting configuration proxy enabled", "channels", len(ebChannels))
	}
	api, err := control.New(entries, token, log, ebHandler)
	if err != nil {
		return err
	}
	api.SetRelayKeys(relayKeys)
	api.SetUsage(usageStore)
	api.SetLogs(logs)
	api.SetAbout(control.AboutInfo{Version: version, RepositoryURL: cfg.UI.RepositoryURL})
	if cfg.Twitch != nil {
		api.SetAdmins(cfg.Twitch.AdminUserIDs)
	}
	if err := api.SetTrustedProxies(cfg.Control.TrustedProxies); err != nil {
		return err
	}
	if cfg.DataDir != "" {
		docks, err := control.NewDockTokens(filepath.Join(cfg.Resolve(cfg.DataDir), "dock-tokens.json"))
		if err != nil {
			return err
		}
		api.SetDockTokens(docks)
	}
	if accounts != nil {
		api.EnableAccounts(accounts, strings.HasPrefix(cfg.Twitch.RedirectURL, "https://"))
		log.Info("twitch sign-in enabled")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", cfg.Ingest.Listen)
	if err != nil {
		return fmt.Errorf("ingest listen: %w", err)
	}
	if cfg.Ingest.TLSCertFile != "" {
		// rtmps: the certificate is read at the first handshake and re-read when renewed.
		ln = tls.NewListener(ln, certreload.New(cfg.Resolve(cfg.Ingest.TLSCertFile), cfg.Resolve(cfg.Ingest.TLSKeyFile)).ServerConfig())
	}
	defer ln.Close()
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Error("ingest server failed", "error", err.Error())
			stop()
		}
	}()

	hs := api.NewHTTPServer(cfg.Control.Listen)
	useTLS := cfg.Control.TLSCertFile != ""
	if useTLS {
		hs.TLSConfig = certreload.New(cfg.Resolve(cfg.Control.TLSCertFile), cfg.Resolve(cfg.Control.TLSKeyFile)).ServerConfig()
	}
	go func() {
		var err error
		if useTLS {
			err = hs.ListenAndServeTLS("", "")
		} else {
			err = hs.ListenAndServe()
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("control server failed", "error", err.Error())
			stop()
		}
	}()
	log.Info("relay running", "ingest", cfg.Ingest.Listen, "control", cfg.Control.Listen, "control_tls", useTLS, "channels", len(channels))
	<-ctx.Done()
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(shutdownCtx)
	return nil
}

// newAccounts builds the Twitch sign-in service, or returns nil when the
// configuration has no twitch section. Only the channel owners may sign in.
func newAccounts(cfg *config.Config, log *slog.Logger) (*twitchauth.Service, error) {
	t := cfg.Twitch
	if t == nil {
		return nil, nil
	}
	secret, err := config.ReadSecretFile(cfg.Resolve(t.ClientSecretFile))
	if err != nil {
		return nil, fmt.Errorf("twitch client secret: %w", err)
	}
	encKey, err := config.ReadSecretFile(cfg.Resolve(t.EncryptionKeyFile))
	if err != nil {
		return nil, fmt.Errorf("twitch encryption key: %w", err)
	}
	client, err := twitchauth.NewClient(twitchauth.ClientConfig{
		ClientID: t.ClientID, ClientSecret: secret, RedirectURL: t.RedirectURL, TestBaseURL: t.TestBaseURL,
	})
	if err != nil {
		return nil, err
	}
	dataDir := cfg.Resolve(cfg.DataDir)
	store, err := twitchauth.NewStore(filepath.Join(dataDir, "accounts"), encKey)
	if err != nil {
		return nil, err
	}
	hours := t.SessionHours
	if hours == 0 {
		hours = 72
	}
	sessions, err := twitchauth.NewSessions(filepath.Join(dataDir, "sessions.json"), time.Duration(hours)*time.Hour)
	if err != nil {
		return nil, err
	}
	owners := map[string]bool{}
	for _, ch := range cfg.Channels {
		if ch.TwitchUserID != "" {
			owners[ch.TwitchUserID] = true
		}
	}
	for _, id := range t.AdminUserIDs {
		owners[id] = true // admins may always sign in
	}
	return twitchauth.NewService(twitchauth.Options{
		Client: client, Store: store, Sessions: sessions, Log: log,
		Allowed: func(id string) bool { return owners[id] },
	}), nil
}

// healthcheck asks the relay running with this configuration whether it is
// ready. It talks to the control address on this machine only; a self-signed or
// proxy-issued certificate on that loopback call is not verified.
func healthcheck(cfgPath string) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		return 2
	}
	host, port, err := net.SplitHostPort(cfg.Control.Listen)
	if err != nil {
		return 2
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	scheme := "http"
	client := &http.Client{Timeout: 4 * time.Second}
	if cfg.Control.TLSCertFile != "" {
		scheme = "https"
		client.Transport = &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // loopback readiness probe only
	}
	resp, err := client.Get(scheme + "://" + net.JoinHostPort(host, port) + "/readyz")
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func loadClip(ch *relay.Channel, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	clip, err := relay.LoadClipFLV("fallback", f, relay.DefaultClipLimits)
	if err != nil {
		return err
	}
	clip.Source = "file"
	return ch.SetClip(clip)
}
