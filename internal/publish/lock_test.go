package publish

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestEffectivePolicyDisabledInTests(t *testing.T) {
	t.Setenv(UnlockEnv, UnlockValue)
	p := EffectivePolicy(true, true, nil)
	if p.PublicUnlocked || p.AllowPrivateTest {
		t.Fatal("test binaries must never be able to unlock remote publishing")
	}
}

func TestAuthorize(t *testing.T) {
	locked := Policy{LocalHosts: []string{"fakesink"}}
	cases := []struct {
		name   string
		p      Policy
		target Target
		ok     bool
	}{
		{"loopback local", locked, Target{ServerURL: "rtmp://127.0.0.1:19350/app", Mode: ModeLocal}, true},
		{"compose service local", locked, Target{ServerURL: "rtmp://fakesink/app", Mode: ModeLocal}, true},
		{"remote in local mode", locked, Target{ServerURL: "rtmp://ingest.example.invalid/app", Mode: ModeLocal}, false},
		{"private test not enabled", locked, Target{ServerURL: "rtmps://ingest.example.invalid/app", Mode: ModePrivateTest}, false},
		{"public locked", locked, Target{ServerURL: "rtmps://ingest.example.invalid/app", Mode: ModePublic}, false},
		{"public loopback still locked", locked, Target{ServerURL: "rtmp://127.0.0.1/app", Mode: ModePublic}, false},
		{"unknown mode", locked, Target{ServerURL: "rtmp://127.0.0.1/app", Mode: "other"}, false},
		{"private test enabled", Policy{AllowPrivateTest: true}, Target{ServerURL: "rtmps://ingest.example.invalid/app", Key: "k", Mode: ModePrivateTest}, true},
		{"public unlocked", Policy{PublicUnlocked: true}, Target{ServerURL: "rtmps://ingest.example.invalid/app", Key: "k", Mode: ModePublic}, true},
		{"public with test flag", Policy{PublicUnlocked: true}, Target{ServerURL: "rtmps://ingest.example.invalid/app", Key: "k?bandwidthtest=true", Mode: ModePublic}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := c.p.Authorize(c.target)
			if (err == nil) != c.ok {
				t.Fatalf("ok=%v err=%v", c.ok, err)
			}
			if err != nil && c.target.Mode != "" && !errors.Is(err, ErrDenied) {
				t.Fatalf("expected ErrDenied, got %v", err)
			}
		})
	}
}

func TestPrivateTestForcesFlag(t *testing.T) {
	p := Policy{AllowPrivateTest: true}
	for _, key := range []string{"k", "k?clientConfigId=abc", "k?bandwidthtest=false"} {
		got, err := p.Authorize(Target{ServerURL: "rtmps://ingest.example.invalid/app", Key: key, Mode: ModePrivateTest})
		if err != nil {
			t.Fatal(err)
		}
		forced, q := got.Key, url.Values{}
		if _, raw, ok := strings.Cut(forced, "?"); ok {
			q, _ = url.ParseQuery(raw)
		}
		if q.Get("bandwidthtest") != "true" {
			t.Fatalf("key %q not forced into test mode", key)
		}
		if strings.Contains(key, "clientConfigId") && q.Get("clientConfigId") != "abc" {
			t.Fatal("existing query parameters must be preserved")
		}
	}
}

func TestEffectiveModeGoesPublicOnlyOnPurpose(t *testing.T) {
	cases := []struct {
		configured Mode
		test       bool
		want       Mode
	}{
		{ModePublic, true, ModePrivateTest}, // Test Broadcast on (the default): a private test
		{ModePublic, false, ModePublic},     // turned off on purpose
		{ModePrivateTest, true, ModePrivateTest},
		{ModePrivateTest, false, ModePrivateTest}, // never more than the relay allows
		{ModeLocal, true, ModeLocal},
		{ModeLocal, false, ModeLocal},
	}
	for _, c := range cases {
		if got := Effective(c.configured, c.test); got != c.want {
			t.Errorf("Effective(%s, %v) = %s, want %s", c.configured, c.test, got, c.want)
		}
	}
}
