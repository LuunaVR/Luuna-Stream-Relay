// Command luuna-relay runs the Luuna Stream Relay service.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/access"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/addrapprove"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/certreload"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/clipgen"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/config"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/control"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/ebconfig"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/ingest"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/logbuf"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/preview"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relaykeys"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/twitchauth"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/usage"
)

// version is the release number, shown in the page's footer. It is changed by hand when there is a
// release (the build can override it with -ldflags "-X main.version=...").
var version = "0.2.14"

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
		// An uploaded video is written here for FFmpeg: the container's /tmp is small.
		generator.TempDir = filepath.Join(cfg.Resolve(cfg.DataDir), "tmp")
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
	var proxy *ebconfig.Proxy      // assigned below; referenced lazily by targets
	var relayKeys *relaykeys.Store // assigned below; referenced lazily
	var channels []*relay.Channel
	var chMu sync.Mutex // channels also grow while the relay runs
	defer func() {
		chMu.Lock()
		defer chMu.Unlock()
		for _, ch := range channels {
			ch.Close()
		}
	}()
	// makeChannel builds one channel from its configuration: the ones in the file at
	// start-up, and one for each person an admin approves while the relay runs.
	previews := preview.New(cfg.Resolve(cfg.FFmpegPath))
	makeChannel := func(cc config.ChannelConfig) (control.ChannelEntry, *ebconfig.Channel, *relay.Channel, error) {
		rc := relay.Config{
			ClipReady:       previews.BuildClipPreview,
			Delay:           time.Duration(cc.DelayMS) * time.Millisecond,
			StallTimeout:    time.Duration(cc.StallTimeoutMS) * time.Millisecond,
			ReturnStable:    time.Duration(cc.ReturnStableMS) * time.Millisecond,
			MaxFallback:     time.Duration(cc.MaxFallbackSec) * time.Second,
			RequireFallback: cc.RequireFallback == nil || *cc.RequireFallback,
			Policy:          policy,
			Usage:           usageStore,
			Log:             log.With("channel", cc.ID),
		}
		// Starting with OBS needs the channel and its target, both made below.
		var self *relay.Channel
		var startTarget func() (publish.Target, error)
		rc.AutoStart = func() error {
			t, err := startTarget()
			if err != nil {
				return err
			}
			return self.Start(t)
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
		self = ch
		chMu.Lock()
		channels = append(channels, ch)
		chMu.Unlock()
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
		var ebch *ebconfig.Channel
		if out.EnhancedBroadcasting {
			id := cc.ID
			upstream := out.ConfigURL
			if upstream == "" {
				upstream = ebconfig.TwitchConfigURL
			}
			ebch = &ebconfig.Channel{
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
				RelayKey: func() (string, error) {
					info, err := relayKeys.Get(id)
					return info.Key, err
				},
			}
			// The outgoing connection is made with the credential and configuration id OBS
			// published with when it negotiated with Twitch itself (the Twitch service), so Twitch
			// sees exactly the session it agreed with OBS. Otherwise it starts from what OBS
			// negotiated through the relay (launch option) or from the configuration the relay
			// asked for itself (Config Override).
			target = func() (publish.Target, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				n, nerr := proxy.Ensure(ctx, id)
				if cred := ch.IngestCredential(); cred != "" {
					if key, ok := ebconfig.ForwardKey(cred, modeNow()); ok {
						server := out.ServerURL
						if nerr == nil {
							server = n.ServerURL // the ingest endpoint Twitch chose for this account
						}
						return publish.Target{ServerURL: server, Key: key, Mode: modeNow()}, nil
					}
				}
				if nerr != nil {
					return publish.Target{}, nerr
				}
				return n.Target(), nil
			}
		}
		startTarget = target
		return control.ChannelEntry{Channel: ch, Mode: publish.Mode(out.Mode), Target: target, OwnerTwitchID: cc.TwitchUserID, KeySource: keySource,
			IngestURL: cfg.Ingest.PublicURL, EnhancedBroadcasting: out.EnhancedBroadcasting}, ebch, ch, nil
	}

	for _, cc := range cfg.Channels {
		entry, ebch, ch, err := makeChannel(cc)
		if err != nil {
			return err
		}
		entries[cc.ID] = entry
		if ebch != nil {
			ebChannels = append(ebChannels, ebch)
		}
		if cc.IngestKeySHA256 != "" {
			hash, err := ingest.ParseKeyHash(cc.IngestKeySHA256)
			if err != nil {
				return fmt.Errorf("channel %s: %w", cc.ID, err)
			}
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
	relayKeys, err = relaykeys.New(keysPath)
	if err != nil {
		return err
	}
	relayKeys.SetSecret(token)
	var registry *control.Registry // the channels as they are now; set once the API exists
	// A connection with a channel's key from an address its owner has not approved waits for
	// approval on the dashboard (see internal/addrapprove).
	var approvals *addrapprove.Store
	if cfg.Ingest.ApprovalRequired() {
		path := ""
		if cfg.DataDir != "" {
			path = filepath.Join(cfg.Resolve(cfg.DataDir), "addresses.json")
		} else {
			log.Warn("no data_dir: approved addresses are kept in memory and must be approved again when the relay restarts")
		}
		if approvals, err = addrapprove.Open(path); err != nil {
			return err
		}
	}
	srv := ingest.NewServer(creds, ingest.Options{MaxConns: cfg.Ingest.MaxConns, Logger: log, Approvals: approvals, Extra: func(key string) *relay.Channel {
		if id, ok := relayKeys.Lookup(key); ok && registry != nil {
			if e, ok := registry.Active(id); ok { // a channel that was switched off takes no input
				return e.Channel
			}
		}
		return nil
	}})
	var ebHandler http.Handler
	accessOn := cfg.Access != nil && cfg.Access.Enabled
	if len(ebChannels) > 0 || (accessOn && cfg.Access.Channel.Output.EnhancedBroadcasting) {
		proxy = ebconfig.NewProxy(func(key string) (string, bool) {
			if ch := srv.Lookup(key); ch != nil {
				return ch.ID(), true
			}
			return "", false
		}, policy, ebChannels)
		ebHandler = proxy
		proxy.Log = log
		log.Info("enhanced broadcasting configuration proxy enabled", "channels", len(ebChannels))
	}
	api, err := control.New(entries, token, log, ebHandler)
	if err != nil {
		return err
	}
	api.SetRelayKeys(relayKeys)
	api.SetAddresses(approvals)
	if proxy != nil {
		api.SetOBSConfig(proxy)
	}
	registry = api.Registry()
	if accessOn {
		if err := setUpAccess(cfg, api, log, makeChannel, proxy); err != nil {
			return err
		}
	}
	if err := previews.CanConvert(); err != nil {
		log.Warn("the 480p preview is unavailable until FFmpeg with H.264 is installed", "reason", err.Error())
	}
	api.SetPreview(previews)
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
		rl := certreload.New(cfg.Resolve(cfg.Ingest.TLSCertFile), cfg.Resolve(cfg.Ingest.TLSKeyFile))
		// Only a client that asks for the host name OBS is given is answered, so a scan by
		// address is not shown the certificate (and the name in it).
		if u, perr := url.Parse(cfg.Ingest.PublicURL); perr == nil && !cfg.Ingest.TLSAnyServerName {
			if host := u.Hostname(); host != "" && net.ParseIP(host) == nil {
				rl.RequireServerName(host)
				log.Info("rtmps answers only clients that ask for its name")
			}
		}
		ln = tls.NewListener(ln, rl.ServerConfig())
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
	anyone := cfg.Access != nil && cfg.Access.Enabled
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
		// With the approval list on, anyone may sign in to say who they are and ask for
		// access; the list decides what they may do.
		Allowed: func(id string) bool { return anyone || owners[id] },
	}), nil
}

// healthcheck asks the relay running with this configuration whether it is
// ready. Its TLS probe trusts the configured certificate and verifies its name.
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
		tlsConfig, err := healthcheckTLSConfig(cfg.Resolve(cfg.Control.TLSCertFile))
		if err != nil {
			return 1
		}
		client.Transport = &http.Transport{TLSClientConfig: tlsConfig}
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

func healthcheckTLSConfig(certPath string) (*tls.Config, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("healthcheck: TLS certificate file contains no PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, err
	}
	serverName := ""
	if len(cert.DNSNames) > 0 {
		serverName = cert.DNSNames[0]
	} else if len(cert.IPAddresses) > 0 {
		serverName = cert.IPAddresses[0].String()
	}
	if serverName == "" {
		return nil, errors.New("healthcheck: TLS certificate has no DNS or IP subject alternative name")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		RootCAs:    roots,
		ServerName: serverName,
	}, nil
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

// setUpAccess turns on the approval list: it is kept in the data directory, and a
// channel is made from the template for each person an admin approves (and again for
// the people approved earlier, each time the relay starts).
func setUpAccess(cfg *config.Config, api *control.Server, log *slog.Logger,
	makeChannel func(config.ChannelConfig) (control.ChannelEntry, *ebconfig.Channel, *relay.Channel, error), proxy *ebconfig.Proxy) error {
	store, err := access.New(filepath.Join(cfg.Resolve(cfg.DataDir), "access.json"))
	if err != nil {
		return err
	}
	var mu sync.Mutex
	prov := provisionerFunc(func(userID, login, channelID string) error {
		mu.Lock()
		defer mu.Unlock()
		if _, ok := api.Registry().Get(channelID); ok {
			return nil
		}
		cc := cfg.Access.Channel
		cc.ID, cc.TwitchUserID = channelID, userID
		entry, ebch, _, err := makeChannel(cc)
		if err != nil {
			return err
		}
		if ebch != nil && proxy != nil {
			proxy.AddChannel(ebch)
		}
		if err := api.Registry().Add(channelID, entry); err != nil {
			entry.Channel.Close()
			return err
		}
		log.Info("channel made for an approved person", "channel", channelID, "twitch_user", userID)
		return nil
	})
	api.SetAccess(store, prov)
	for _, rec := range store.List() {
		if rec.ChannelID == "" || (rec.Status != access.Approved && rec.Status != access.Revoked) {
			continue
		}
		if err := prov.Provision(rec.UserID, rec.Login, rec.ChannelID); err != nil {
			log.Error("could not bring back an approved person's channel", "channel", rec.ChannelID, "error", err.Error())
			continue
		}
		if rec.Status == access.Revoked {
			api.Registry().SetDisabled(rec.ChannelID, true)
		}
	}
	log.Info("approval list on", "people", len(store.List()), "waiting", store.Pending())
	return nil
}

type provisionerFunc func(userID, login, channelID string) error

func (f provisionerFunc) Provision(userID, login, channelID string) error {
	return f(userID, login, channelID)
}
