// Package publish enforces the server-side development lock that decides
// whether an outgoing session may be sent to a given destination.
//
// The lock fails closed. Only local test sinks are allowed by default.
// Twitch private bandwidth-test sessions and public broadcasts each need
// explicit configuration. Public publishing additionally needs a process
// environment unlock. Neither is ever possible inside test binaries or CI.
package publish

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
)

// Mode is the requested publishing mode for an outgoing session. It is fixed
// for the lifetime of the session; changing it requires stopping first.
type Mode string

const (
	// ModeLocal publishes only to loopback/private test sinks.
	ModeLocal Mode = "local"
	// ModePrivateTest publishes to a remote ingest with Twitch's bandwidth
	// test flag forced on. A query flag alone is NOT a privacy guarantee;
	// see docs/feasibility.md.
	ModePrivateTest Mode = "private-test"
	// ModePublic publishes for real. Requires explicit unlock.
	ModePublic Mode = "public"
)

// UnlockEnv is the environment variable that must equal UnlockValue, in
// addition to configuration, before public publishing is possible.
const (
	UnlockEnv   = "LSR_PUBLIC_PUBLISH_UNLOCK"
	UnlockValue = "i-understand-this-goes-live"
)

// Policy is the effective lock configuration.
type Policy struct {
	AllowPrivateTest bool
	PublicUnlocked   bool
	// LocalHosts are extra hostnames (e.g. Compose service names) treated as
	// local sinks. Their resolved addresses are still verified at dial time.
	LocalHosts []string
}

// Target is an outgoing destination. Key is secret.
type Target struct {
	ServerURL string
	Key       string
	Mode      Mode
}

var (
	ErrDenied = errors.New("publish: destination denied by development lock")
)

// Effective is the mode a channel really publishes in. The configured mode is
// the most the relay allows; a streamer who has Test Broadcast on (the default)
// publishes a private Twitch bandwidth test instead of going live, so going live
// has to be chosen on purpose and is still subject to the public unlock.
func Effective(configured Mode, testBroadcast bool) Mode {
	if configured == ModePublic && testBroadcast {
		return ModePrivateTest
	}
	return configured
}

// EffectivePolicy combines configuration with the process environment. Public
// publishing requires both, and both test modes are disabled inside test
// binaries and when CI is set.
func EffectivePolicy(cfgAllowPrivateTest, cfgPublicUnlock bool, localHosts []string) Policy {
	automated := testing.Testing() || os.Getenv("CI") != ""
	return Policy{
		AllowPrivateTest: cfgAllowPrivateTest && !automated,
		PublicUnlocked:   cfgPublicUnlock && os.Getenv(UnlockEnv) == UnlockValue && !automated,
		LocalHosts:       localHosts,
	}
}

// Authorize validates a target against the policy and returns the target to
// actually use (for private tests, the key is forced to carry the test flag).
func (p Policy) Authorize(t Target) (Target, error) {
	ep, err := rtmp.ParseEndpoint(t.ServerURL)
	if err != nil {
		return Target{}, err
	}
	local := p.isLocalHost(ep.Host)
	switch t.Mode {
	case ModeLocal:
		if !local {
			return Target{}, fmt.Errorf("%w: local mode requires a loopback/private test sink", ErrDenied)
		}
	case ModePrivateTest:
		if !p.AllowPrivateTest {
			return Target{}, fmt.Errorf("%w: private test mode is not enabled", ErrDenied)
		}
		t.Key = forceBandwidthTest(t.Key)
	case ModePublic:
		if !p.PublicUnlocked {
			return Target{}, fmt.Errorf("%w: public publishing is locked", ErrDenied)
		}
		if hasBandwidthTest(t.Key) {
			return Target{}, fmt.Errorf("%w: public mode must not carry a test flag", ErrDenied)
		}
	default:
		return Target{}, fmt.Errorf("%w: unknown mode", ErrDenied)
	}
	return t, nil
}

func (p Policy) isLocalHost(host string) bool {
	if strings.EqualFold(host, "localhost") || slices.Contains(p.LocalHosts, strings.ToLower(host)) {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && isPrivateAddr(addr)
}

func isPrivateAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast()
}

// LocalDialer returns a dialer that refuses connections unless every
// resolved address is loopback/private, defeating DNS tricks against the
// LocalHosts allowlist.
func LocalDialer() func(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, ErrDenied
		}
		for _, ip := range ips {
			if !isPrivateAddr(ip) {
				return nil, fmt.Errorf("%w: local sink resolved to a public address", ErrDenied)
			}
		}
		return d.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
	}
}

func splitKey(key string) (string, url.Values) {
	base, q, _ := strings.Cut(key, "?")
	vals, err := url.ParseQuery(q)
	if err != nil {
		vals = url.Values{}
	}
	return base, vals
}

func hasBandwidthTest(key string) bool {
	_, vals := splitKey(key)
	_, ok := vals["bandwidthtest"]
	return ok
}

func forceBandwidthTest(key string) string {
	base, vals := splitKey(key)
	vals.Set("bandwidthtest", "true")
	return base + "?" + vals.Encode()
}
