package logbuf

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func logger(b *Buffer, level slog.Level) *slog.Logger { return slog.New(b.Handler(level)) }

func TestEntriesComeNewestFirstAndTheOldestFallOut(t *testing.T) {
	b := New(3)
	l := logger(b, slog.LevelDebug)
	for _, m := range []string{"one", "two", "three", "four", "five"} {
		l.Info(m)
	}
	got := b.Entries(Filter{})
	if len(got) != 3 || got[0].Message != "five" || got[2].Message != "three" {
		t.Fatalf("entries: %+v", got)
	}
	if two := b.Entries(Filter{Limit: 2}); len(two) != 2 || two[1].Message != "four" {
		t.Fatalf("limit: %+v", two)
	}
}

func TestFiltersByLevelChannelAndText(t *testing.T) {
	b := New(100)
	l := logger(b, slog.LevelDebug)
	l.Debug("noise")
	l.Info("output start requested", "channel", "alice", "mode", "private-test")
	l.Warn("input stalled", "channel", "bob")
	l.Error("destination failed", "channel", "alice", "error", "connection refused")
	if got := b.Entries(Filter{MinLevel: slog.LevelWarn}); len(got) != 2 || got[0].Level != "ERROR" {
		t.Fatalf("warn and up: %+v", got)
	}
	if got := b.Entries(Filter{Channel: "alice"}); len(got) != 2 {
		t.Fatalf("alice: %+v", got)
	}
	if got := b.Entries(Filter{Query: "REFUSED"}); len(got) != 1 || got[0].Message != "destination failed" {
		t.Fatalf("text in an attribute, any case: %+v", got)
	}
	if got := b.Entries(Filter{Query: "stalled", Channel: "alice"}); len(got) != 0 {
		t.Fatalf("filters must combine: %+v", got)
	}
}

func TestSecretsAreHiddenWhateverTheyAreCalled(t *testing.T) {
	b := New(10)
	l := logger(b, slog.LevelDebug).With("api_token", "SECRET-ONE")
	l.Info("signed in", "twitch_user", "1001", "refresh_token", "SECRET-TWO", "client_secret", "SECRET-THREE",
		slog.Group("auth", slog.String("Authorization", "SECRET-FOUR"), slog.String("who", "alice")), "stream_key", "SECRET-FIVE")
	e := b.Entries(Filter{})[0]
	for k, v := range e.Attrs {
		if strings.Contains(v, "SECRET") {
			t.Fatalf("%s = %q leaked", k, v)
		}
	}
	if e.Attrs["twitch_user"] != "1001" || e.Attrs["auth.who"] != "alice" || e.Attrs["api_token"] != "[hidden]" || e.Attrs["auth.Authorization"] != "[hidden]" {
		t.Fatalf("attrs: %+v", e.Attrs)
	}
}

func TestTeeKeepsTheNormalLogAndTheBuffer(t *testing.T) {
	b := New(10)
	var normal bytes.Buffer
	l := slog.New(Tee(slog.NewTextHandler(&normal, &slog.HandlerOptions{Level: slog.LevelWarn}), b.Handler(slog.LevelInfo)))
	l.Info("only the buffer wants this")
	l.Warn("both want this", "channel", "alice")
	if got := b.Entries(Filter{}); len(got) != 2 {
		t.Fatalf("buffer: %+v", got)
	}
	if out := normal.String(); strings.Contains(out, "only the buffer") || !strings.Contains(out, "both want this") {
		t.Fatalf("normal log: %q", out)
	}
	if !l.With("channel", "bob").Handler().Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("the tee should be enabled when any handler is")
	}
}
