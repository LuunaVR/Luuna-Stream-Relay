package control

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"path"
	"strings"
)

// The browser interface is static files embedded in the binary: the dashboard
// (/), the OBS dock page (/dock) and shared assets (/assets/). It uses the same
// authenticated API as everything else; the pages themselves carry no secrets
// and no data.
//
//go:embed web/index.html web/dock.html web/assets
var webFS embed.FS

// uiContentSecurityPolicy allows only the pages' own script, styles and API
// calls: no inline code, no third-party content, no framing.
const uiContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

func isUIPath(p string) bool {
	return p == "/" || p == "/dock" || strings.HasPrefix(p, "/assets/")
}

var assetTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".svg": "image/svg+xml",
}

// serveFile serves an embedded file with an ETag so browsers revalidate
// cheaply and always get a changed file.
func serveFile(name, ctype string) http.HandlerFunc {
	b, err := webFS.ReadFile(name)
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	return func(w http.ResponseWriter, r *http.Request) {
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", ctype)
		h.Set("ETag", etag)
		h.Set("Cache-Control", "no-cache")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(b)
	}
}

func (s *Server) registerUI() {
	s.handle("GET", "/{$}", serveFile("web/index.html", "text/html; charset=utf-8"))
	s.handle("GET", "/dock", serveFile("web/dock.html", "text/html; charset=utf-8"))
	s.handle("GET", "/assets/{file}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		ctype, ok := assetTypes[path.Ext(name)]
		if !ok || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
			http.NotFound(w, r)
			return
		}
		serveFile("web/assets/"+name, ctype)(w, r)
	}))
}
