package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/go-chi/chi/v5"
)

// TestGUICacheControl checks the caching of the GUI files: the
// content-hashed bundles under assets/ are immutable, so a full page load
// does not fetch every chunk again, while index.html is never stored and
// the files that keep their name across releases are revalidated.
func TestGUICacheControl(t *testing.T) {
	r := chi.NewRouter()
	MountGUI(r, fstest.MapFS{
		"index.html":                      {Data: []byte("<!doctype html>")},
		"assets/index-DiwrgTda.js":        {Data: []byte("console.log(1)")},
		"assets/index-C2pVd9Xs.css":       {Data: []byte("body{}")},
		"sw.js":                           {Data: []byte("self.skipWaiting()")},
		"manifest.webmanifest":            {Data: []byte("{}")},
		"icons/pwa-192x192.png":           {Data: []byte("png")},
		"robots.txt":                      {Data: []byte("User-agent: *\n")},
		"assets/fonts/inter-Bx8fGJ.woff2": {Data: []byte("font")},
	})
	gui := httptest.NewServer(r)
	t.Cleanup(gui.Close)

	const (
		immutable = "public, max-age=31536000, immutable"
		noCache   = "no-cache"
		noStore   = "no-store"
	)
	for _, tt := range []struct {
		name, path string
		status     int
		want       string
	}{
		{"hashed script", "/assets/index-DiwrgTda.js", http.StatusOK, immutable},
		{"hashed stylesheet", "/assets/index-C2pVd9Xs.css", http.StatusOK, immutable},
		{"hashed asset in a subdirectory", "/assets/fonts/inter-Bx8fGJ.woff2", http.StatusOK, immutable},
		{"entrypoint", "/", http.StatusOK, noStore},
		{"SPA route", "/policies/42", http.StatusOK, noStore},
		{"service worker", "/sw.js", http.StatusOK, noCache},
		{"web manifest", "/manifest.webmanifest", http.StatusOK, noCache},
		{"icon", "/icons/pwa-192x192.png", http.StatusOK, noCache},
		{"robots.txt", "/robots.txt", http.StatusOK, noCache},
		// A bundle of another release must not be cached as immutable: it
		// may exist once the new release is deployed.
		{"missing asset", "/assets/index-0ld0ld00.js", http.StatusNotFound, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := http.Get(gui.URL + tt.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tt.path, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.status {
				t.Fatalf("GET %s = %d, want %d", tt.path, resp.StatusCode, tt.status)
			}
			if got := resp.Header.Get("Cache-Control"); got != tt.want {
				t.Errorf("GET %s Cache-Control = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}
