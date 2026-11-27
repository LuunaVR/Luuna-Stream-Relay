package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const baseChannel = `{"id":"dev","ingest_key_sha256":"` + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" + `","output":{"server_url":"rtmp://127.0.0.1:1/app","stream_key_file":"k","mode":"local"%s}%s}`

func load(t *testing.T, body string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "relay.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

const twitchBlock = `"twitch":{"client_id":"c","client_secret_file":"s","redirect_url":"http://localhost:8080/auth/twitch/callback","encryption_key_file":"e"},`

func chanJSON(output, extra string) string {
	return strings.Replace(strings.Replace(baseChannel, "%s", output, 1), "%s", extra, 1)
}

func TestTwitchConfigurationIsValidated(t *testing.T) {
	ok := `{"data_dir":"data",` + twitchBlock + `"channels":[` + chanJSON(`,"stream_key_source":"twitch"`, `,"twitch_user_id":"1001"`) + `]}`
	if _, err := load(t, ok); err != nil {
		t.Fatalf("a valid configuration was refused: %v", err)
	}
	cases := map[string]string{
		"twitch without data_dir":          `{` + twitchBlock + `"channels":[` + chanJSON("", "") + `]}`,
		"twitch with missing fields":       `{"data_dir":"d","twitch":{"client_id":"c"},"channels":[` + chanJSON("", "") + `]}`,
		"twitch key source without twitch": `{"data_dir":"d","channels":[` + chanJSON(`,"stream_key_source":"twitch"`, `,"twitch_user_id":"1001"`) + `]}`,
		"twitch key source without owner":  `{"data_dir":"d",` + twitchBlock + `"channels":[` + chanJSON(`,"stream_key_source":"twitch"`, "") + `]}`,
		"unknown key source":               `{"data_dir":"d",` + twitchBlock + `"channels":[` + chanJSON(`,"stream_key_source":"cloud"`, `,"twitch_user_id":"1001"`) + `]}`,
		"non-numeric owner":                `{"data_dir":"d",` + twitchBlock + `"channels":[` + chanJSON("", `,"twitch_user_id":"../x"`) + `]}`,
		"unknown field":                    `{"data_dir":"d","twitch":{"client_id":"c","client_secret":"inline-secret"},"channels":[` + chanJSON("", "") + `]}`,
	}
	for name, body := range cases {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAdminsAndRepositoryURL(t *testing.T) {
	block := `"twitch":{"client_id":"c","client_secret_file":"s","redirect_url":"http://localhost:8080/auth/twitch/callback","encryption_key_file":"e","admin_user_ids":["1001","42"]},`
	c, err := load(t, `{"data_dir":"d",`+block+`"channels":[`+chanJSON("", "")+`]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Twitch.AdminUserIDs) != 2 || c.UI.RepositoryURL != DefaultRepositoryURL {
		t.Fatalf("config = %+v %+v", c.Twitch, c.UI)
	}
	for name, body := range map[string]string{
		"non-numeric admin": `{"data_dir":"d","twitch":{"client_id":"c","client_secret_file":"s","redirect_url":"http://localhost/cb","encryption_key_file":"e","admin_user_ids":["root"]},"channels":[` + chanJSON("", "") + `]}`,
		"http repository":   `{"ui":{"repository_url":"http://example.invalid/x"},"channels":[` + chanJSON("", "") + `]}`,
	} {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c, err = load(t, `{"ui":{"repository_url":"https://example.invalid/repo"},"channels":[`+chanJSON("", "")+`]}`)
	if err != nil || c.UI.RepositoryURL != "https://example.invalid/repo" {
		t.Fatalf("custom url: %v", err)
	}
}

func TestIngestTLSSettings(t *testing.T) {
	c, err := load(t, `{"ingest":{"listen":"0.0.0.0:1936","tls_cert_file":"c.pem","tls_key_file":"k.pem"},"channels":[`+chanJSON("", "")+`]}`)
	if err != nil || c.Ingest.PublicURL != "rtmps://0.0.0.0:1936/app" {
		t.Fatalf("with TLS: %v %+v", err, c.Ingest)
	}
	c, err = load(t, `{"ingest":{"listen":"127.0.0.1:1935"},"channels":[`+chanJSON("", "")+`]}`)
	if err != nil || c.Ingest.PublicURL != "rtmp://127.0.0.1:1935/app" {
		t.Fatalf("without TLS: %v %+v", err, c.Ingest)
	}
	for _, body := range []string{
		`{"ingest":{"tls_cert_file":"c.pem"},"channels":[` + chanJSON("", "") + `]}`,
		`{"ingest":{"tls_key_file":"k.pem"},"channels":[` + chanJSON("", "") + `]}`,
	} {
		if _, err := load(t, body); err == nil {
			t.Error("a lone certificate or key file was accepted")
		}
	}
}

// TestExampleConfigurationsStayValid loads every example configuration with its
// placeholders filled in, so the examples cannot drift from what the relay
// accepts.
func TestExampleConfigurationsStayValid(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	for _, name := range []string{"../../examples/relay.example.json", "../../examples/relay.twitch.example.json", "../../examples/compose/relay.json", "../../deploy/relay.example.json"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		s = strings.NewReplacer(
			"REPLACE_WITH_THE_NUMERIC_TWITCH_USER_ID", "1001",
			"REPLACE_WITH_YOUR_NUMERIC_TWITCH_USER_ID", "1001",
			"REPLACE_WITH_THE_SHA256_OF_THE_RELAY_KEY_YOU_GIVE_OBS", hash,
			"REPLACE_WITH_OUTPUT_OF_lsr-dev_keygen_0000000000000000000000000", hash,
		).Replace(s)
		if _, err := load(t, s); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The production template is locked to private tests and serves rtmps and https.
	b, _ := os.ReadFile("../../deploy/relay.example.json")
	s := strings.NewReplacer("REPLACE_WITH_YOUR_NUMERIC_TWITCH_USER_ID", "1001", "REPLACE_WITH_THE_SHA256_OF_THE_RELAY_KEY_YOU_GIVE_OBS", hash).Replace(string(b))
	c, err := load(t, s)
	if err != nil {
		t.Fatal(err)
	}
	if c.Publishing.PublicUnlock || c.Channels[0].Output.Mode == "public" {
		t.Fatal("the production template must not enable public publishing")
	}
	if !strings.HasPrefix(c.Ingest.PublicURL, "rtmps://") || c.Ingest.TLSCertFile == "" || len(c.Control.TrustedProxies) == 0 {
		t.Fatalf("the production template lost its TLS or proxy settings: %+v", c.Ingest)
	}
}

func TestDefaultOutageLimitIsBounded(t *testing.T) {
	for _, ok := range []string{"", `,"max_fallback_s":0`, `,"max_fallback_s":300`, `,"max_fallback_s":1800`} {
		if _, err := load(t, `{"channels":[`+chanJSON("", ok)+`]}`); err != nil {
			t.Errorf("%q was refused: %v", ok, err)
		}
	}
	for _, bad := range []string{`,"max_fallback_s":-1`, `,"max_fallback_s":1801`, `,"max_fallback_s":86400`} {
		if _, err := load(t, `{"channels":[`+chanJSON("", bad)+`]}`); err == nil {
			t.Errorf("%q was accepted: there is no unlimited setting", bad)
		}
	}
}

func TestTheIngestKeyHashMayBeLeftOut(t *testing.T) {
	without := `{"channels":[{"id":"dev","output":{"server_url":"rtmp://127.0.0.1:1/app","stream_key_file":"k","mode":"local"}}]}`
	if _, err := load(t, without); err != nil {
		t.Fatalf("a channel without ingest_key_sha256 was refused (the relay makes the key): %v", err)
	}
	short := `{"channels":[{"id":"dev","ingest_key_sha256":"abc","output":{"server_url":"rtmp://127.0.0.1:1/app","stream_key_file":"k","mode":"local"}}]}`
	if _, err := load(t, short); err == nil {
		t.Fatal("a malformed ingest_key_sha256 was accepted")
	}
}

func TestTheApprovalListConfigurationIsValidated(t *testing.T) {
	owner := chanJSON(`,"stream_key_source":"twitch"`, `,"twitch_user_id":"1001"`)
	tmpl := func(output, extra string) string {
		return `"access":{"enabled":true,"channel":{"output":{"server_url":"rtmps://live.twitch.tv/app","mode":"public"` + output + `}` + extra + `}},`
	}
	good := `{"data_dir":"d",` + twitchBlock + tmpl(`,"stream_key_source":"twitch"`, "") + `"channels":[` + owner + `]}`
	c, err := load(t, good)
	if err != nil {
		t.Fatalf("a valid configuration was refused: %v", err)
	}
	if c.Access == nil || !c.Access.Enabled || c.Access.Channel.Output.ServerURL == "" {
		t.Fatalf("access = %+v", c.Access)
	}
	cases := map[string]string{
		"without the twitch section": `{"data_dir":"d",` + tmpl(`,"stream_key_source":"twitch"`, "") + `"channels":[` + chanJSON("", "") + `]}`,
		"without data_dir":           `{` + twitchBlock + tmpl(`,"stream_key_source":"twitch"`, "") + `"channels":[` + owner + `]}`,
		"a key file in the template": `{"data_dir":"d",` + twitchBlock + tmpl(`,"stream_key_file":"k"`, "") + `"channels":[` + owner + `]}`,
		"an owner in the template":   `{"data_dir":"d",` + twitchBlock + tmpl(`,"stream_key_source":"twitch"`, `,"twitch_user_id":"5"`) + `"channels":[` + owner + `]}`,
		"an id in the template":      `{"data_dir":"d",` + twitchBlock + tmpl(`,"stream_key_source":"twitch"`, `,"id":"x"`) + `"channels":[` + owner + `]}`,
		"a bad mode":                 `{"data_dir":"d",` + twitchBlock + `"access":{"enabled":true,"channel":{"output":{"server_url":"rtmps://x/app","mode":"live","stream_key_source":"twitch"}}},"channels":[` + owner + `]}`,
	}
	for name, body := range cases {
		if _, err := load(t, body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Off, the section is not checked at all.
	off := `{"data_dir":"d",` + twitchBlock + `"access":{"enabled":false},"channels":[` + owner + `]}`
	if _, err := load(t, off); err != nil {
		t.Fatalf("a switched-off section was refused: %v", err)
	}
}
