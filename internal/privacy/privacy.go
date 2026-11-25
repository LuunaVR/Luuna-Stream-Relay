// Package privacy implements the project's privacy/secret scanning rules
// that complement Gitleaks: local paths, machine/account identifiers,
// private network addresses, personal e-mail addresses, project secret
// formats and unreviewable artifacts.
//
// Findings never include the matched text; only file, line and rule ID.
package privacy

import (
	"bytes"
	"net/netip"
	"os"
	"os/user"
	"path"
	"regexp"
	"strings"
)

// Finding is one redacted scanner hit.
type Finding struct {
	Path string
	Line int // 0 for path-level findings
	Rule string
}

// AllowPragma on a line suppresses findings on that line. Use only for
// narrowly reviewed generic examples, with a reason after the pragma.
const AllowPragma = "lsr-privacy:allow"

// ApprovedPublic are owner-approved public identifiers that may contain
// otherwise-private tokens (e.g. a handle that equals an account name).
var ApprovedPublic = []string{
	"github.com/LuunaVR/Luuna-Stream-Relay",
	"LuunaVR/Luuna-Stream-Relay",
	"Luuna-Stream-Relay",
	"Luuna Stream Relay",
	"obs-luuna-relay",
	"luuna-relay",
	"luuna_relay",
	"LuunaVR",
}

type rule struct {
	id string
	re *regexp.Regexp
	// check, if set, further validates a match given its line and offset.
	check func(line string, start int, m string) bool
}

var (
	reIPv4  = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
)

var builtinRules = []rule{
	{id: "windows-user-path", re: regexp.MustCompile(`(?i)\b[A-Z]:[\\/]+(?:Users|Documents and Settings)[\\/]+[^\\/\s"'<>]+`)},
	{id: "windows-absolute-path", re: regexp.MustCompile(`(?i)(?:^|[\s"'(=:,\[])[A-Z]:\\[A-Za-z0-9_.$ -]+\\`)},
	{id: "unc-path", re: regexp.MustCompile(`\\\\[A-Za-z0-9._-]{2,}\\[A-Za-z0-9$._-]+`)},
	{id: "unix-home-path", re: regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])/(?:home|Users)/[A-Za-z0-9._-]+`)},
	{id: "private-key", re: regexp.MustCompile(`-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----`)},
	{id: "relay-ingest-key", re: regexp.MustCompile(`\blsr_[A-Za-z0-9_-]{40,}`)},
	{id: "twitch-stream-key", re: regexp.MustCompile(`\blive_\d{5,}_[A-Za-z0-9]{20,}`)},
	{id: "twitch-oauth-token", re: regexp.MustCompile(`(?i)\boauth:[a-z0-9]{20,}`)},
	{id: "ip-address", re: reIPv4, check: isReportableIPv4},
	{id: "email-address", re: reEmail, check: func(_ string, _ int, m string) bool { return isReportableEmail(m) }},
}

func isReportableIPv4(line string, start int, m string) bool {
	// "§4.3.2.3" is a document section reference, not an address.
	if strings.HasSuffix(strings.TrimRight(line[:start], " "), "§") {
		return false
	}
	a, err := netip.ParseAddr(m)
	if err != nil {
		return false // not an address (e.g. a version string)
	}
	switch {
	case a.IsLoopback(), a.IsUnspecified():
		return false
	}
	for _, p := range []string{"192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24"} { // RFC 5737 documentation ranges
		if netip.MustParsePrefix(p).Contains(a) {
			return false
		}
	}
	return true
}

func isReportableEmail(m string) bool {
	l := strings.ToLower(m)
	for _, ok := range []string{"@users.noreply.github.com", "@example.com", "@example.org", "@example.net", "@example.invalid"} {
		if strings.HasSuffix(l, ok) {
			return false
		}
	}
	// Everything else, including SSH-style remotes, is reported: review it
	// and add a pragma only if it is genuinely generic.
	return true
}

// Scanner holds compiled rules, including runtime-only private patterns.
type Scanner struct {
	rules   []rule
	private []*regexp.Regexp // never printed
}

// NewScanner builds a scanner. Private patterns come from the optional file
// named by LSR_PRIVATE_PATTERNS_FILE (one regexp per line, kept outside the
// repository) plus the current OS account name and host name, which are
// matched as whole words after removing approved public identifiers.
func NewScanner() (*Scanner, error) {
	s := &Scanner{rules: builtinRules}
	if u, err := user.Current(); err == nil {
		name := u.Username
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:]
		}
		s.addWord(name)
	}
	if h, err := os.Hostname(); err == nil {
		s.addWord(h)
	}
	if f := os.Getenv("LSR_PRIVATE_PATTERNS_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(b), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			re, err := regexp.Compile(line)
			if err != nil {
				return nil, err // the error does not echo the pattern value
			}
			s.private = append(s.private, re)
		}
	}
	return s, nil
}

func (s *Scanner) addWord(w string) {
	if len(w) < 3 {
		return
	}
	s.private = append(s.private, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(w)+`\b`))
}

var approvedRe = rebuildApproved()

func rebuildApproved() *regexp.Regexp {
	parts := make([]string, len(ApprovedPublic))
	for i, p := range ApprovedPublic {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))
}

func (s *Scanner) scanLine(line string) []string {
	if strings.Contains(line, AllowPragma) {
		return nil
	}
	var hits []string
	for _, r := range s.rules {
		for _, loc := range r.re.FindAllStringIndex(line, -1) {
			if m := line[loc[0]:loc[1]]; r.check == nil || r.check(line, loc[0], m) {
				hits = append(hits, r.id)
				break
			}
		}
	}
	if len(s.private) > 0 {
		stripped := approvedRe.ReplaceAllString(line, " ")
		for _, re := range s.private {
			if re.MatchString(stripped) {
				hits = append(hits, "private-identifier")
				break
			}
		}
	}
	return hits
}

// unreviewable lists artifact extensions refused from the publication set.
var unreviewable = map[string]bool{
	".zip": true, ".tar": true, ".gz": true, ".tgz": true, ".7z": true, ".rar": true, ".xz": true,
	".exe": true, ".dll": true, ".so": true, ".dylib": true, ".pdb": true, ".dmp": true,
	".db": true, ".sqlite": true, ".sqlite3": true, ".pcap": true, ".pcapng": true,
	".pem": true, ".key": true, ".p12": true, ".pfx": true, ".kdbx": true,
}

// ScanFile scans a file's path and content.
func (s *Scanner) ScanFile(rel string, content []byte) []Finding {
	var out []Finding
	for _, id := range s.scanLine(rel) {
		out = append(out, Finding{Path: rel, Rule: "path:" + id})
	}
	base := path.Base(rel)
	if base == ".env" || (strings.HasPrefix(base, ".env.") && base != ".env.example") {
		out = append(out, Finding{Path: rel, Rule: "real-env-file"})
	}
	if unreviewable[strings.ToLower(path.Ext(rel))] {
		out = append(out, Finding{Path: rel, Rule: "unreviewable-artifact"})
	}
	// Binary content is scanned as text too: embedded paths in build
	// artifacts are a common leak.
	for i, line := range bytes.Split(content, []byte("\n")) {
		for _, id := range s.scanLine(string(line)) {
			out = append(out, Finding{Path: rel, Line: i + 1, Rule: id})
		}
	}
	return out
}
