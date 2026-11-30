package admin

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// uidist is the built UI: `make ui` copies ui/dist here, and the Dockerfile
// does the same before go build. In a plain checkout it holds only .gitkeep.
//
//go:embed all:uidist
var uidist embed.FS

// UIFiles is the built SPA: index.html at the root and hashed files under
// assets/.
type UIFiles = fs.FS

// Embedded is the UI built into the binary.
func Embedded() UIFiles {
	sub, err := fs.Sub(uidist, "uidist")
	if err != nil {
		panic(err) // the directory is embedded; this can't happen
	}
	return sub
}

// Cache-Control values (ui.md "Serving at /ui").
const (
	CacheImmutable = "public, max-age=31536000, immutable"
	CacheNoCache   = "no-cache"
)

// staticHandler serves GET and HEAD /ui/*:
//   - /ui/assets/<file>: the hashed file with CacheImmutable; a missing asset
//     is a 404, never index.html;
//   - another existing file (for example /ui/favicon.svg): that file with
//     CacheNoCache;
//   - anything else: index.html with CacheNoCache (SPA fallback), so
//     /ui/system and /ui/pr?session=... load the app.
//
// /ui/api/* never reaches it: that subtree has its own handler.
func staticHandler(ui fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			WriteError(w, CodeInvalidArgument, "method "+r.Method+" not allowed on "+r.URL.Path)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/ui")
		name = strings.TrimPrefix(name, "/")
		if strings.HasPrefix(name, "assets/") {
			if !serveFile(w, r, ui, name, CacheImmutable) {
				http.NotFound(w, r)
			}
			return
		}
		if name != "" && name != "index.html" && serveFile(w, r, ui, name, CacheNoCache) {
			return
		}
		if !serveFile(w, r, ui, "index.html", CacheNoCache) {
			WriteError(w, CodeUnavailable, "the UI is not built into this proxy (make ui)")
		}
	})
}

// serveFile serves one regular file from ui, or reports false if there is
// none by that name.
func serveFile(w http.ResponseWriter, r *http.Request, ui fs.FS, name, cacheControl string) bool {
	if !fs.ValidPath(name) {
		return false
	}
	f, err := ui.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		return false
	}
	w.Header().Set("Cache-Control", cacheControl)
	// Embedded files have no modtime; ServeContent then skips Last-Modified.
	http.ServeContent(w, r, path.Base(name), st.ModTime(), rs)
	return true
}
