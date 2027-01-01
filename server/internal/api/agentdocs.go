package api

import (
	_ "embed"
	"net/http"
)

// The descriptions of the API for programs and AI agents: /llms.txt (the
// llms.txt convention, https://llmstxt.org) and an OpenAPI 3 document. Both
// are static and hold no data about the instance, so they are served without
// authentication. agentdocs_test.go compares the paths, fields and token scopes
// they name with the code, so they cannot drift from it.

//go:embed agentdocs/llms.txt
var llmsTxt []byte

//go:embed agentdocs/openapi.json
var openAPISpec []byte

// serveLLMsTxt handles GET /llms.txt.
func serveLLMsTxt(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(llmsTxt)
}

// serveOpenAPISpec handles GET /api/v1/openapi.json.
func serveOpenAPISpec(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPISpec)
}
