package privacy

import "testing"

// Samples are assembled at runtime so this file does not itself contain
// literal matches.
func j(parts ...string) string {
	s := ""
	for _, p := range parts {
		s += p
	}
	return s
}

func rulesOf(fs []Finding) map[string]bool {
	m := map[string]bool{}
	for _, f := range fs {
		m[f.Rule] = true
	}
	return m
}

func TestRules(t *testing.T) {
	s := &Scanner{rules: builtinRules}
	cases := []struct {
		line string
		rule string
	}{
		{j("path ", "C:", `\Users`, `\someone\project`), "windows-user-path"},
		{j(`cd "D:`, `\work\proj"`), "windows-absolute-path"},
		{j(`\\`, `fileserver\share`), "unc-path"},
		{j("cat /", "home/someone/.ssh"), "unix-home-path"},
		{j("/", "Users/someone/Library"), "unix-home-path"},
		{j("-----BEGIN ", "RSA PRIVATE KEY-----"), "private-key"},
		{j("key: lsr_", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"), "relay-ingest-key"},
		{j("live_", "123456789_", "abcdefghijklmnopqrstuvwxyz0123"), "twitch-stream-key"},
		{j("host 10.", "1.2.3"), "ip-address"},
		{j("mail person", "@", "gmail.com"), "email-address"},
	}
	for _, c := range cases {
		if !rulesOf(s.ScanFile("x.txt", []byte(c.line)))[c.rule] {
			t.Errorf("rule %s did not match its sample", c.rule)
		}
	}
}

func TestAllowedGenericValues(t *testing.T) {
	s := &Scanner{rules: builtinRules}
	for _, line := range []string{
		"listen 127.0.0.1:1935",
		"doc address 192.0.2.10 and 203.0.113.5",
		"go version go1.27.4",
		"%APPDATA%/obs-studio/basic/profiles",
		"$HOME/.config",
		"<workspace>/.local/go",
		j("noreply ", "123+LuunaVR@users.noreply.github.com"),
		j("C:", `\Users\someone `, AllowPragma, " generic example"),
		"rtmp://127.0.0.1:19350/app",
		"RFC 8216 §4.3.2.3 and § 1.2.3.4",
	} {
		if fs := s.ScanFile("x.txt", []byte(line)); len(fs) != 0 {
			t.Errorf("unexpected findings %v for generic line", fs)
		}
	}
}

func TestPrivateWordsRespectApprovedIdentifiers(t *testing.T) {
	s := &Scanner{rules: builtinRules}
	s.addWord("Alias")
	if fs := s.ScanFile("x.txt", []byte("Alias")); !rulesOf(fs)["private-identifier"] {
		t.Fatal("private word not detected")
	}
	// An approved identifier containing the word must not be flagged.
	ApprovedPublic = append(ApprovedPublic, "AliasVR")
	approvedRe = rebuildApproved()
	if fs := s.ScanFile("x.txt", []byte("credit AliasVR")); len(fs) != 0 {
		t.Fatalf("approved identifier flagged: %v", fs)
	}
}

func TestArtifactsAndEnv(t *testing.T) {
	s := &Scanner{rules: builtinRules}
	for _, p := range []string{"dist/app.zip", "build/relay.exe", ".env", "deploy/.env.production", "x.pem"} {
		if len(s.ScanFile(p, nil)) == 0 {
			t.Errorf("%s should be refused", p)
		}
	}
	if fs := s.ScanFile(".env.example", nil); len(fs) != 0 {
		t.Errorf(".env.example must be allowed, got %v", fs)
	}
}
