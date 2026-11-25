package main

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/config"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/faketwitch"
)

// fakeTwitch serves a local stand-in for Twitch's login, token and Get Stream
// Key endpoints. It logs only that requests happened, never a token or key, and
// refuses to bind anywhere but loopback.
func fakeTwitch(args []string) error {
	fs := flag.NewFlagSet("faketwitch", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:19420", "listen address (loopback only)")
	clientID := fs.String("client-id", "demo-client-id", "client id the relay is configured with")
	secretFile := fs.String("client-secret-file", "", "file holding the client secret the relay is configured with")
	redirect := fs.String("redirect-url", "", "the one redirect URL to accept, e.g. http://127.0.0.1:18090/auth/twitch/callback")
	users := fs.String("users", "1001:demo_streamer,1002:demo_friend,1003:demo_stranger", "comma-separated id:login synthetic accounts")
	loginAs := fs.String("login-as", "", "account id the simulated person signs in as (default: the first)")
	_ = fs.Parse(args)
	if *secretFile == "" || *redirect == "" {
		return fmt.Errorf("-client-secret-file and -redirect-url are required")
	}
	host := *listen
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		return fmt.Errorf("-listen must be a loopback address")
	}
	if u, err := url.Parse(*redirect); err != nil || u.Host == "" {
		return fmt.Errorf("-redirect-url is not a valid URL")
	}
	secret, err := config.ReadSecretFile(*secretFile)
	if err != nil {
		return err
	}
	var list []faketwitch.User
	for _, part := range strings.Split(*users, ",") {
		id, login, ok := strings.Cut(strings.TrimSpace(part), ":")
		if !ok || id == "" || login == "" {
			return fmt.Errorf("-users entries look like 1001:name")
		}
		list = append(list, faketwitch.User{ID: id, Login: login})
	}
	f := faketwitch.New(faketwitch.Options{ClientID: *clientID, ClientSecret: secret, RedirectURL: *redirect, Users: list, LoginAs: *loginAs})
	fmt.Printf("fake Twitch login on http://%s (synthetic accounts, no external contact)\n", *listen)
	srv := &http.Server{Addr: *listen, Handler: f.Handler(), ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}
