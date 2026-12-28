package api

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// API token scopes (ADR 0030). Authenticate decides what scope a request
// made with an API token needs from its method and its route, so a route
// added without a thought for tokens is safe by default:
//
//   - GET needs read.
//   - The routes listed in apiTokenOperateRoutes need operate.
//   - Every other method needs write.
//
// The scope only lets a token through to the route: the route's own checks
// (RequireRole, RequireSession) still apply. A read token carries the "user"
// role, an operate or write token its owner's role, and the routes that
// manage accounts and credentials take a session only (RequireSession).

// apiTokenOperateRoutes are the requests an operate token may make besides
// GET, keyed by method and chi route pattern. They start or stop work on what
// is already configured, and change no configuration. A pattern that matches
// no route makes its request need write, never less: the router tests check
// that every entry is a route.
var apiTokenOperateRoutes = map[string]bool{
	"POST /api/v1/policies/{id}/trigger":               true,
	"POST /api/v1/destinations/{id}/trigger-retention": true,
	"POST /api/v1/destinations/{id}/trigger-check":     true,
	"POST /api/v1/destinations/{id}/sync":              true,
	"POST /api/v1/jobs/{id}/cancel":                    true,
}

// requiredAPITokenScope returns the scope a request made with an API token
// needs. It must run once the route is matched, as the middlewares of a chi
// group do, to read the route pattern.
func requiredAPITokenScope(r *http.Request) string {
	if r.Method == http.MethodGet {
		return auth.APITokenScopeRead
	}
	if rctx := chi.RouteContext(r.Context()); rctx != nil && apiTokenOperateRoutes[r.Method+" "+rctx.RoutePattern()] {
		return auth.APITokenScopeOperate
	}
	return auth.APITokenScopeWrite
}

// apiTokenAuditMark records whether a request made with an API token wrote
// an entry to the audit log, so auditAPITokenWrites writes one only for the
// requests whose handler did not.
type apiTokenAuditMark struct{ logged atomic.Bool }

func apiTokenAuditMarkFromCtx(ctx context.Context) *apiTokenAuditMark {
	m, _ := ctx.Value(contextKeyAPITokenAudit).(*apiTokenAuditMark)
	return m
}

// setAPITokenAuditFields records on entry the API token that authenticated
// the request, if any, and notes that the request was audited.
func setAPITokenAuditFields(ctx context.Context, entry *db.AuditLog) {
	token := apiTokenFromCtx(ctx)
	if token == nil {
		return
	}
	id := token.ID
	entry.APITokenID = &id
	entry.APITokenName = token.Name
	if m := apiTokenAuditMarkFromCtx(ctx); m != nil {
		m.logged.Store(true)
	}
}

// auditAPITokenWrites writes an "api_token.request" entry to the audit log
// for every request made with an API token, other than GET, that succeeded
// without its handler writing an entry of its own (marking a notification as
// read, cancelling a job). With the entries the handlers write, which record
// the token too, every change made with a token is in the audit log. It must
// run after Authenticate.
func auditAPITokenWrites(repo repositories.AuditRepository, logger *zap.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || apiTokenFromCtx(r.Context()) == nil {
				next.ServeHTTP(w, r)
				return
			}
			mark := &apiTokenAuditMark{}
			r = r.WithContext(context.WithValue(r.Context(), contextKeyAPITokenAudit, mark))
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)

			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			if mark.logged.Load() || status >= http.StatusBadRequest {
				return
			}
			pattern := ""
			if rctx := chi.RouteContext(r.Context()); rctx != nil {
				pattern = rctx.RoutePattern()
			}
			logAudit(r, repo, logger, "api_token.request", "", "", map[string]any{
				"method": r.Method,
				"route":  pattern,
				"path":   r.URL.Path,
				"status": status,
			})
		})
	}
}

// refuseTokenCredentialChange refuses, with 403 api_token_forbidden, a request
// made with an API token that sets a destination's credentials (ADR 0030), its
// maintenance credentials included (ADR 0031).
// Like accounts, credentials take a session only: a token that could set them
// could point the backups at storage someone else controls, or plant
// credentials that outlive its own revocation. A token may still change the
// destination's other fields. It reports whether it refused the request.
func refuseTokenCredentialChange(w http.ResponseWriter, r *http.Request, setsCredentials bool) bool {
	if !setsCredentials || apiTokenFromCtx(r.Context()) == nil {
		return false
	}
	errJSON(w, http.StatusForbidden, "API tokens cannot set a destination's credentials: it needs a session", "api_token_forbidden")
	return true
}
