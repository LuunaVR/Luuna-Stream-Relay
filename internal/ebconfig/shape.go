package ebconfig

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// credentialShape describes a credential the configuration service issued (the key OBS
// publishes with) for the log, without any of its secret: its length, how many dot separated
// parts it has, which characters it uses, and, when a part is base64 JSON, the names of the
// fields in it (the values only as a type and a length). It is how the relay learns what a
// credential is made of.
func credentialShape(s string) string {
	base, query, _ := strings.Cut(s, "?")
	parts := strings.Split(base, ".")
	var b strings.Builder
	fmt.Fprintf(&b, "%d chars, %d parts", len(base), len(parts))
	if query != "" {
		b.WriteString(", with a query")
	}
	for i, part := range parts {
		fmt.Fprintf(&b, "; part %d: %d chars %s", i+1, len(part), charClass(part))
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(part, "="))
		if err != nil {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(raw, &obj) != nil {
			continue
		}
		names := make([]string, 0, len(obj))
		for k, v := range obj {
			switch t := v.(type) {
			case string:
				names = append(names, fmt.Sprintf("%s=string(%d)", k, len(t)))
			case float64:
				names = append(names, k+"=number")
			default:
				names = append(names, fmt.Sprintf("%s=%T", k, v))
			}
		}
		sort.Strings(names)
		fmt.Fprintf(&b, " JSON{%s}", strings.Join(names, ","))
	}
	return b.String()
}

// charClass says which kinds of characters a string is made of.
func charClass(s string) string {
	var lower, upper, digit, urlSafe, other bool
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= '0' && r <= '9':
			digit = true
		case r == '-' || r == '_':
			urlSafe = true
		default:
			other = true
		}
	}
	var c []string
	for _, f := range []struct {
		on   bool
		name string
	}{{lower, "a-z"}, {upper, "A-Z"}, {digit, "0-9"}, {urlSafe, "-_"}, {other, "other"}} {
		if f.on {
			c = append(c, f.name)
		}
	}
	return "[" + strings.Join(c, " ") + "]"
}
