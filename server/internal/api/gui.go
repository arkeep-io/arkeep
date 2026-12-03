package api

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"
)

// Cache-Control values of the GUI files. Vite emits every bundle under
// assets/ with a content hash in its name, so a given URL never changes and
// the browser may keep it for a year without asking again. Every other file
// (the service worker, the web manifest, icons, robots.txt) keeps its name
// across releases and is revalidated on each use. index.html is never stored,
// so a new release is picked up on the next load.
const (
	cacheControlHashed = "public, max-age=31536000, immutable"
	cacheControlStatic = "no-cache"
	cacheControlIndex  = "no-store"
)

// hashedAssetsDir is the directory Vite writes its content-hashed bundles to
// (build.assetsDir, "assets" by default).
const hashedAssetsDir = "assets/"

// MountGUI registers the embedded GUI static files on the router as a
// catch-all. All requests that do not match an /api/v1 route are served
// from the embedded filesystem, enabling Vue Router history mode.
// Pass nil to disable GUI serving (useful in tests).
func MountGUI(r *chi.Mux, assets fs.FS) {
	if assets == nil {
		return
	}

	fileServer := http.FileServer(http.FS(assets))

	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheControlIndex)
		http.ServeFileFS(w, r, assets, "index.html")
	}

	handler := func(w http.ResponseWriter, r *http.Request) {
		reqPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")

		// Root request -> SPA entrypoint
		if reqPath == "." || reqPath == "" {
			serveIndex(w, r)
			return
		}

		// If the requested file exists in the embedded FS, serve it directly.
		if info, err := fs.Stat(assets, reqPath); err == nil {
			if !info.IsDir() {
				if strings.HasPrefix(reqPath, hashedAssetsDir) {
					w.Header().Set("Cache-Control", cacheControlHashed)
				} else {
					w.Header().Set("Cache-Control", cacheControlStatic)
				}
			}
			fileServer.ServeHTTP(w, r)
			return
		}

		// If it looks like a static file but does not exist, return 404.
		// Avoid serving index.html for missing assets like .js/.css/.ico/.mp4.
		if path.Ext(reqPath) != "" {
			http.NotFound(w, r)
			return
		}

		// Otherwise assume it's a SPA route and serve index.html.
		serveIndex(w, r)
	}

	r.Get("/*", handler)
	r.Head("/*", handler)
}
