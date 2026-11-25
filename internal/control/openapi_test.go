package control

import (
	"encoding/json"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The OpenAPI document is part of the product: this test fails if it and the
// real routes ever disagree, in either direction, or if its security claims are
// not what the server does.

type specOp struct {
	Security []map[string]any `json:"security"`
	Scope    string           `json:"x-scope"`
}

func loadSpec(t *testing.T) map[string]map[string]specOp {
	t.Helper()
	b, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]specOp `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("docs/openapi.json is not valid JSON: %v", err)
	}
	return doc.Paths
}

func TestOpenAPIMatchesTheRoutes(t *testing.T) {
	r := newAcctRig(t)
	// Make the optional protocol endpoint exist too.
	withEB, err := New(map[string]ChannelEntry{}, testToken, r.s.log, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, route := range append(r.s.Routes(), withEB.Routes()...) {
		routes[route] = true
	}
	ui := map[string]bool{"GET /{$}": true, "GET /dock": true, "GET /assets/{file}": true} // pages, not API
	documented := map[string]bool{}
	for path, ops := range loadSpec(t) {
		for method := range ops {
			documented[strings.ToUpper(method)+" "+path] = true
		}
	}
	var problems []string
	for route := range routes {
		if !ui[route] && !documented[route] {
			problems = append(problems, "route not documented: "+route)
		}
	}
	for doc := range documented {
		if !routes[doc] {
			problems = append(problems, "documented but no such route: "+doc)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatal("docs/openapi.json and the routes disagree:\n  " + strings.Join(problems, "\n  "))
	}
}

// TestOpenAPISecurityClaimsAreTrue calls every documented operation without any
// credential: the ones documented as secured must answer 401, the public ones
// must not.
func TestOpenAPISecurityClaimsAreTrue(t *testing.T) {
	r := newAcctRig(t)
	n := 0 // each call comes from its own address: failed sign-ins are rate limited per address
	for path, ops := range loadSpec(t) {
		url := strings.NewReplacer("{id}", "alice", "{tokenId}", "abcdef").Replace(path)
		for method, op := range ops {
			if path == "/api/v3/GetClientConfiguration" {
				continue // not registered in this server
			}
			secured := len(op.Security) > 0
			body := ""
			if method == "post" || method == "put" {
				body = `{}`
			}
			n++
			rec := doFrom(t, r.s, "198.51.100."+strconv.Itoa(n)+":4000", strings.ToUpper(method), url, "", body)
			if secured && rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s is documented as secured but answered %d without a credential", method, path, rec.Code)
			}
			if !secured && rec.Code == http.StatusUnauthorized && path != "/api/v1/sessions" {
				t.Errorf("%s %s is documented as public but demanded a credential", method, path)
			}
			if secured && op.Scope == "" {
				t.Errorf("%s %s is secured but documents no x-scope", method, path)
			}
		}
	}
}

// TestOpenAPIScopesAreTrue checks the documented scope against a dock token,
// which has read and control only.
func TestOpenAPIScopesAreTrue(t *testing.T) {
	r := newAcctRig(t)
	owner, _ := r.login("1001")
	dock := mintDock(t, r.s, owner, "alice")
	for path, ops := range loadSpec(t) {
		url := strings.NewReplacer("{id}", "alice", "{tokenId}", "abcdef").Replace(path)
		for method, op := range ops {
			if len(op.Security) == 0 {
				continue
			}
			body := ""
			if method == "post" || method == "put" {
				body = `{}`
			}
			rec := do(t, r.s, strings.ToUpper(method), url, dock, body)
			restricted := op.Scope == "manage" || op.Scope == "admin"
			if restricted && rec.Code != http.StatusForbidden {
				t.Errorf("%s %s is documented as %s-only but a dock token got %d", method, path, op.Scope, rec.Code)
			}
			if !restricted && rec.Code == http.StatusForbidden {
				t.Errorf("%s %s is documented as %s but a dock token was refused", method, path, op.Scope)
			}
		}
	}
}
