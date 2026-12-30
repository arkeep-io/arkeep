package api

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arkeep-io/arkeep/server/internal/auth"
)

// TestRouter_UserRoleIsReadOnly pins every route that changes backup
// configuration or makes an agent act as admin-only. Objects have no owner, so
// a write open to the "user" role is a write on every agent: a user could back
// up any host to a repository they control, redirect an existing destination,
// or (through destination env vars) run commands on agents.
func TestRouter_UserRoleIsReadOnly(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000001"
	routes := []struct {
		method, path string
	}{
		{http.MethodPatch, "/api/v1/agents/" + id},
		{http.MethodGet, "/api/v1/agents/" + id + "/volumes"},
		{http.MethodPost, "/api/v1/agents/" + id + "/reset-identity"},
		{http.MethodGet, "/api/v1/agents/" + id + "/usage"},
		{http.MethodPost, "/api/v1/destinations"},
		{http.MethodPatch, "/api/v1/destinations/" + id},
		{http.MethodPost, "/api/v1/destinations/" + id + "/import"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/check-repo"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/trigger-retention"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/trigger-check"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/reset-repository"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/retention-scope/preview"},
		{http.MethodPut, "/api/v1/destinations/" + id + "/retention-scope"},
		{http.MethodPut, "/api/v1/destinations/" + id + "/maintenance"},
		{http.MethodPost, "/api/v1/destinations/" + id + "/repair"},
		{http.MethodGet, "/api/v1/destinations/" + id + "/usage"},
		{http.MethodPost, "/api/v1/policies"},
		{http.MethodPatch, "/api/v1/policies/" + id},
		{http.MethodPost, "/api/v1/jobs/" + id + "/cancel"},
		{http.MethodGet, "/api/v1/snapshots/" + id + "/browse"},
		{http.MethodPost, "/api/v1/settings/smtp/test"},
		{http.MethodPost, "/api/v1/settings/webhook/test"},
		{http.MethodGet, "/api/v1/settings/notification-providers"},
		{http.MethodPost, "/api/v1/settings/notification-providers"},
		{http.MethodPut, "/api/v1/settings/notification-providers/" + id},
		{http.MethodDelete, "/api/v1/settings/notification-providers/" + id},
		{http.MethodPost, "/api/v1/settings/notification-providers/test"},
		{http.MethodPost, "/api/v1/users/" + id + "/password"},
		{http.MethodGet, "/api/v1/api-tokens"},
		{http.MethodDelete, "/api/v1/api-tokens/" + id},
	}

	e := newTestEnv(t)
	token := e.userToken(t)
	for _, rt := range routes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			resp := e.doJSON(t, rt.method, rt.path, token, map[string]any{})
			_ = resp.Body.Close()
			assertStatus(t, resp, http.StatusForbidden)
		})
	}

	// Read routes stay open to the user role.
	for _, path := range []string{"/api/v1/agents", "/api/v1/destinations", "/api/v1/policies", "/api/v1/jobs", "/api/v1/snapshots"} {
		t.Run("GET "+path, func(t *testing.T) {
			resp := e.get(t, path, token)
			_ = resp.Body.Close()
			assertStatus(t, resp, http.StatusOK)
		})
	}
}

// publicRoutes are the /api/v1 routes served without Authenticate. A route
// added outside the authenticated group must be listed here, or
// TestRouter_APITokenScopes fails: it would be open to every token.
var publicRoutes = []string{
	"POST /api/v1/auth/login",
	"POST /api/v1/auth/refresh",
	"POST /api/v1/auth/login/2fa",
	"POST /api/v1/auth/login/password",
	"POST /api/v1/auth/logout",
	"GET /api/v1/auth/oidc/providers",
	"GET /api/v1/auth/oidc/login",
	"GET /api/v1/auth/password-reset/status",
	"POST /api/v1/auth/password-reset/request",
	"POST /api/v1/auth/password-reset/confirm",
	"GET /api/v1/setup/status",
	"POST /api/v1/setup/complete",
	"POST /api/v1/agents/enroll",
	"GET /api/v1/ws",
	"GET /api/v1/downloads/{ticket}",
}

// operateRoutes are the requests other than GET that an operate token may
// make (ADR 0030). The list is kept apart from apiTokenOperateRoutes on
// purpose: a route added there changes this test too.
var operateRoutes = []string{
	"POST /api/v1/policies/{id}/trigger",
	"POST /api/v1/destinations/{id}/trigger-retention",
	"POST /api/v1/destinations/{id}/trigger-check",
	"POST /api/v1/destinations/{id}/sync",
	"POST /api/v1/jobs/{id}/cancel",
}

// sessionOnly reports whether a route manages accounts or credentials, and
// so refuses every API token, whatever its scope (ADR 0030).
func sessionOnly(method, pattern string) bool {
	switch {
	case strings.HasPrefix(pattern, "/api/v1/users/me/api-tokens"),
		strings.HasPrefix(pattern, "/api/v1/api-tokens"),
		strings.HasPrefix(pattern, "/api/v1/settings/oidc"),
		strings.HasPrefix(pattern, "/api/v1/settings/smtp"):
		return true
	case pattern == "/api/v1/users/me":
		return method != http.MethodGet
	case strings.HasPrefix(pattern, "/api/v1/auth/2fa/"):
		return method != http.MethodGet
	case pattern == "/api/v1/users", strings.HasPrefix(pattern, "/api/v1/users/{id}"):
		return true
	}
	return false
}

// apiRoutes returns every /api/v1 route of the router as "METHOD pattern".
func apiRoutes(t *testing.T, e *testEnv) []string {
	t.Helper()
	routes, ok := e.Config.Handler.(chi.Routes)
	if !ok {
		t.Fatal("the test server does not serve a chi router")
	}
	var out []string
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(route, "/api/v1/") {
			out = append(out, method+" "+route)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk routes: %v", err)
	}
	if len(out) < 50 {
		t.Fatalf("walked %d routes, want the whole API", len(out))
	}
	return out
}

// tokenRefusal returns the error code of a request refused because of its
// API token: api_token_read_only, api_token_scope or api_token_forbidden.
// It returns "" for any other response.
func tokenRefusal(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		return ""
	}
	body, _ := io.ReadAll(resp.Body)
	var env struct {
		Error errorResponse `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil || !strings.HasPrefix(env.Error.Code, "api_token_") {
		return ""
	}
	return env.Error.Code
}

// TestRouter_APITokenScopes walks every route of the API and checks what each
// scope of API token may do on it (ADR 0030): a read token makes no request
// other than GET, an operate token only the requests that start or stop
// work, a write token everything but the routes that manage accounts and
// credentials, which refuse every token. A new route is covered as soon as it
// is registered: Authenticate needs write for any request other than GET
// unless the route is listed as an operation.
func TestRouter_APITokenScopes(t *testing.T) {
	e := newTestEnv(t)
	adminID := createDBUser(t, e.deps, "admin@test.local", "admin")
	tokens := map[string]string{}
	for _, scope := range []string{auth.APITokenScopeRead, auth.APITokenScopeOperate, auth.APITokenScopeWrite} {
		tokens[scope] = createDBAPITokenWithScope(t, e.deps, adminID, scope)
	}

	routes := apiRoutes(t, e)
	for _, want := range append(slices.Clone(publicRoutes), operateRoutes...) {
		if !slices.Contains(routes, want) {
			t.Errorf("%s is not a route", want)
		}
	}
	for key := range apiTokenOperateRoutes {
		if !slices.Contains(operateRoutes, key) {
			t.Errorf("apiTokenOperateRoutes lists %s, which this test does not expect", key)
		}
	}

	const id = "00000000-0000-0000-0000-000000000001"
	for _, route := range routes {
		if slices.Contains(publicRoutes, route) {
			continue
		}
		method, pattern, _ := strings.Cut(route, " ")
		path := strings.NewReplacer("{id}", id, "{ticket}", "x").Replace(pattern)
		var body any
		if method != http.MethodGet {
			body = map[string]any{}
		}

		t.Run(route, func(t *testing.T) {
			do := func(scope string) string {
				return tokenRefusal(t, e.doJSON(t, method, path, tokens[scope], body))
			}

			// Read: GET only.
			got := do(auth.APITokenScopeRead)
			switch {
			case method != http.MethodGet && got != "api_token_read_only":
				t.Errorf("read token: refusal %q, want api_token_read_only", got)
			case method == http.MethodGet && sessionOnly(method, pattern) && got != "" && got != "api_token_forbidden":
				t.Errorf("read token: refusal %q", got)
			case method == http.MethodGet && !sessionOnly(method, pattern) && got != "":
				t.Errorf("read token: refused with %q", got)
			}

			// Operate: GET and the operations.
			got = do(auth.APITokenScopeOperate)
			switch {
			case sessionOnly(method, pattern) && got == "":
				t.Error("operate token: not refused on a session-only route")
			case method != http.MethodGet && !slices.Contains(operateRoutes, route) && got != "api_token_scope":
				t.Errorf("operate token: refusal %q, want api_token_scope", got)
			case !sessionOnly(method, pattern) && (method == http.MethodGet || slices.Contains(operateRoutes, route)) && got != "":
				t.Errorf("operate token: refused with %q", got)
			}

			// Write: everything but accounts and credentials.
			got = do(auth.APITokenScopeWrite)
			switch {
			case sessionOnly(method, pattern) && got != "api_token_forbidden":
				t.Errorf("write token: refusal %q, want api_token_forbidden", got)
			case !sessionOnly(method, pattern) && got != "":
				t.Errorf("write token: refused with %q", got)
			}
		})
	}
}
