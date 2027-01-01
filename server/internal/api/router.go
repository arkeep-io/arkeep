package api

import (
	"database/sql"
	"net/netip"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/checkscheduler"
	grpccerts "github.com/arkeep-io/arkeep/server/internal/grpc"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
	"github.com/arkeep-io/arkeep/server/internal/metrics"
	"github.com/arkeep-io/arkeep/server/internal/repairs"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/arkeep-io/arkeep/server/internal/retentionscheduler"
	"github.com/arkeep-io/arkeep/server/internal/scheduler"
	"github.com/arkeep-io/arkeep/server/internal/snapshotsync"
	"github.com/arkeep-io/arkeep/server/internal/websocket"
)

// RouterConfig holds all dependencies needed to build the HTTP router.
type RouterConfig struct {
	AuthService *auth.AuthService
	Scheduler   *scheduler.Scheduler
	// RetentionScheduler runs each destination's retention sweep on its own
	// schedule (issue #130). Optional — if nil, retention config is still
	// stored but never dispatched (only relevant for tests).
	RetentionScheduler *retentionscheduler.RetentionScheduler
	// CheckScheduler runs each destination's integrity check on its own
	// schedule (issue #307). Optional, like RetentionScheduler.
	CheckScheduler *checkscheduler.CheckScheduler
	AgentManager   *agentmanager.Manager
	Logger         *zap.Logger
	Hub            *websocket.Hub

	// Repositories — used directly by handlers that do not need service-layer logic.
	Users         repositories.UserRepository
	Agents        repositories.AgentRepository
	Destinations  repositories.DestinationRepository
	Policies      repositories.PolicyRepository
	Jobs          repositories.JobRepository
	Snapshots     repositories.SnapshotRepository
	Notifications repositories.NotificationRepository
	OIDCProviders repositories.OIDCProviderRepository
	Settings      repositories.SettingsRepository
	Dashboard     repositories.DashboardRepository
	Audit         repositories.AuditRepository
	ResetTokens   repositories.PasswordResetTokenRepository
	RefreshTokens repositories.RefreshTokenRepository
	Challenges    repositories.TwoFactorChallengeRepository
	RecoveryCodes repositories.RecoveryCodeRepository

	// APITokens holds the API tokens (ADR 0027, scopes in ADR 0030), and
	// APITokenValidator authenticates requests made with one. When
	// APITokenValidator is nil, API tokens are refused.
	APITokens         repositories.APITokenRepository
	APITokenValidator APITokenAuthenticator

	// NotificationProviders manages the push and chat services events are
	// sent to (Settings → Notifications).
	NotificationProviders repositories.NotificationProviderRepository

	// PasswordChanges holds the login step of an account that must set a new
	// password before a session is issued.
	PasswordChanges repositories.PasswordChangeChallengeRepository

	// LogRetention triggers an on-demand job_logs prune (Settings → Log
	// Retention "run now"). Satisfied by *logretention.Service. Optional — if
	// nil, the manual-prune endpoint responds 503.
	LogRetention LogPruner

	// JobReport reschedules the job report email after its settings change.
	// Satisfied by *jobreport.Service. Optional — if nil, a change takes
	// effect at the next server start.
	JobReport JobReportScheduler

	// SnapshotSync records snapshots found in a destination's repository and
	// evicts the records of snapshots no longer there (import, sync). Required.
	SnapshotSync *snapshotsync.Service
	// Pinger sends Healthchecks.io pings: cancelled backups and the policy
	// form's test ping. Optional — if nil, no pings are sent and the test
	// endpoint responds 503.
	Pinger *healthcheck.Pinger

	// Queue is the destination queue (issue #285), notified when a cancel
	// frees a destination. Optional.
	Queue QueueNotifier

	// Mailer sends transactional emails (e.g. password reset links) and reports
	// whether SMTP is configured. Satisfied by *notification.NotificationService.
	Mailer Mailer

	// Secure controls whether auth cookies are set with the Secure flag.
	Secure bool

	// PublicBaseURL is the trusted external URL of the server (scheme://host),
	// used to build absolute links in outbound email (e.g. password reset).
	// When empty, links fall back to the request-derived host. Set this in
	// production to prevent Host header injection into reset links.
	PublicBaseURL string

	// MetricsToken, when set, must be presented as a bearer token to read
	// /metrics. When empty, /metrics is public.
	MetricsToken string

	// TrustedProxies are the networks whose X-Forwarded-For is believed when
	// resolving the client address (see RealIP). Nil trusts no proxy.
	TrustedProxies []netip.Prefix

	// AutoCerts is the auto-generated PKI used for gRPC mTLS enrollment.
	AutoCerts *grpccerts.AutoCerts

	// AgentSecret is the shared bootstrap secret agents must present when enrolling.
	AgentSecret string

	// ServerVersion is the running server binary version (injected at build time
	// via ldflags). Used by the version endpoint to report the current version
	// and check for updates.
	ServerVersion string

	// UpdateCheck enables the GitHub lookup behind GET /api/v1/version that
	// reports whether a newer release exists.
	UpdateCheck bool

	// Metrics is the Prometheus metrics collector used to instrument HTTP
	// requests. Optional — if nil, HTTP metrics are not recorded.
	Metrics *metrics.Metrics

	// DB is the underlying sql.DB used by the /health/ready endpoint to
	// verify database reachability. Required for readiness checks.
	DB *sql.DB
}

// NewRouter builds and returns the fully configured Chi router.
func NewRouter(cfg RouterConfig) *chi.Mux {
	cfg.Logger = quietCanceled(cfg.Logger)
	r := chi.NewRouter()

	// First, so the request log, rate limits and audit see the client address.
	r.Use(RealIP(cfg.TrustedProxies, cfg.Logger))
	r.Use(middleware.RequestID)
	r.Use(RequestLogger(cfg.Logger))
	r.Use(middleware.Recoverer)
	r.Use(SecurityHeaders)
	if cfg.Metrics != nil {
		r.Use(cfg.Metrics.HTTPMiddleware)
	}

	// --- Initialize handlers ---
	setupHandler := NewSetupHandler(cfg.Users, cfg.Audit, cfg.Logger)
	authHandler := NewAuthHandler(cfg.AuthService, cfg.Users, cfg.Challenges, cfg.RecoveryCodes, cfg.PasswordChanges, cfg.Audit, cfg.Logger, cfg.Secure)
	apiTokenHandler := NewAPITokenHandler(cfg.APITokens, cfg.Users, cfg.Audit, cfg.Logger)
	twoFactorHandler := NewTwoFactorHandler(cfg.Users, cfg.Challenges, cfg.RecoveryCodes, cfg.RefreshTokens, cfg.APITokens, cfg.Audit, cfg.Logger)
	passwordResetHandler := NewPasswordResetHandler(cfg.Users, cfg.ResetTokens, cfg.RefreshTokens, cfg.APITokens, cfg.Mailer, cfg.Audit, cfg.Logger, cfg.PublicBaseURL)
	// Registered without auto-PKI too: it then answers 405 with a proof that
	// the agent can check (ADR 0023), instead of an unauthenticated 405.
	enrollHandler := NewEnrollHandler(cfg.AutoCerts, cfg.AgentSecret, cfg.Logger)
	agentHandler := NewAgentHandler(cfg.Agents, cfg.Policies, cfg.Destinations, cfg.AgentManager, cfg.Audit, cfg.Logger)
	destinationHandler := NewDestinationHandler(cfg.Destinations, cfg.Policies, cfg.Agents, cfg.AgentManager, cfg.RetentionScheduler, cfg.CheckScheduler, cfg.SnapshotSync, cfg.Audit, cfg.Logger)
	policyHandler := NewPolicyHandler(cfg.Policies, cfg.Agents, cfg.Jobs, cfg.Destinations, cfg.Scheduler, cfg.Pinger, cfg.Audit, cfg.Logger)
	jobHandler := NewJobHandler(cfg.Jobs, cfg.AgentManager, cfg.Hub, cfg.Pinger, cfg.Queue, cfg.Logger)
	snapshotHandler := NewSnapshotHandler(cfg.Snapshots, cfg.Destinations, cfg.Policies, cfg.Jobs, cfg.AgentManager, cfg.Audit, cfg.Logger)
	userHandler := NewUserHandler(cfg.Users, cfg.RefreshTokens, cfg.APITokens, cfg.PasswordChanges, cfg.Audit, cfg.Logger)
	notificationHandler := NewNotificationHandler(cfg.Notifications, cfg.Logger)
	settingsHandler := NewSettingsHandler(cfg.OIDCProviders, cfg.Settings, cfg.Audit, cfg.LogRetention, cfg.JobReport, cfg.Logger)
	notificationProviderHandler := NewNotificationProviderHandler(cfg.NotificationProviders, cfg.Audit, cfg.Logger)
	wsHandler := NewWSHandler(cfg.Hub, cfg.AuthService, cfg.Logger)
	dashboardHandler := NewDashboardHandler(cfg.Dashboard, cfg.Logger)
	versionHandler := newVersionHandler(cfg.ServerVersion, cfg.UpdateCheck)
	auditHandler := NewAuditHandler(cfg.Audit, cfg.Logger)
	repairHandler := NewRepairHandler(cfg.Destinations,
		repairs.New(cfg.Destinations, cfg.Agents, cfg.Jobs, cfg.AgentManager, cfg.Logger),
		cfg.Queue, cfg.Audit, cfg.Logger)

	healthHandler := newHealthHandler(cfg.DB, cfg.Scheduler)
	r.Get("/health/live", healthHandler.Live)
	r.Get("/health/ready", healthHandler.Ready)

	// Prometheus metrics endpoint — public unless a metrics token is set
	// (SEC-36); otherwise protect it at network level or via a reverse proxy.
	r.Mount("/metrics", requireBearer(cfg.MetricsToken, metrics.Handler()))

	// OIDC callback — registered at the root so the redirect URI registered
	// with identity providers does not carry the /api/v1 prefix.
	r.Get("/auth/oidc/callback", authHandler.OIDCCallback)

	// The API description for programs and AI agents (llms.txt convention),
	// at the root where agents look for it. Static and public.
	r.Get("/llms.txt", serveLLMsTxt)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(NoStore)

		// --- Public routes ---
		r.Group(func(r chi.Router) {
			// Login is rate-limited to 5 requests per minute per IP to prevent
			// brute-force attacks on credentials. Refresh has its own budget:
			// every open tab refreshes on its own, and sharing the login bucket
			// let a few tabs lock their user out of logging in (SEC-19).
			loginLimiter := NewRateLimiter(5, time.Minute)
			r.With(RateLimit(loginLimiter)).Post("/auth/login", authHandler.Login)
			r.With(RateLimit(NewRateLimiter(30, time.Minute))).Post("/auth/refresh", authHandler.Refresh)

			// Second step of a two-factor login. It gets its own limiter rather
			// than sharing loginLimiter's cumulative 5/min budget, because a
			// legitimate user may retry a mistyped code a few times.
			r.With(RateLimit(NewRateLimiter(10, time.Minute))).
				Post("/auth/login/2fa", authHandler.LoginTwoFactor)

			// New password of a login whose account must change it, after an
			// admin's Set password. Its own limiter, like the 2FA step.
			r.With(RateLimit(NewRateLimiter(10, time.Minute))).
				Post("/auth/login/password", authHandler.LoginPasswordChange)

			// Logout is public so that a session whose access token already
			// expired can still revoke its refresh token (SEC-13).
			r.With(RateLimit(NewRateLimiter(20, time.Minute))).
				Post("/auth/logout", authHandler.Logout)

			// OIDC flow — public because the user is not yet authenticated.
			// /providers lists enabled providers for the login page SSO buttons.
			// /login?provider_id={id} initiates the flow for a specific provider.
			r.Get("/auth/oidc/providers", authHandler.ListOIDCProviders)
			r.Get("/auth/oidc/login", authHandler.OIDCLogin)

			// Self-service password reset (local accounts only). status is a
			// cheap unauthenticated check used to gate the UI; request and
			// confirm are rate-limited like login to deter abuse.
			r.Get("/auth/password-reset/status", passwordResetHandler.Status)
			r.With(RateLimit(loginLimiter)).Post("/auth/password-reset/request", passwordResetHandler.Request)
			r.With(RateLimit(loginLimiter)).Post("/auth/password-reset/confirm", passwordResetHandler.Confirm)

			r.Get("/setup/status", setupHandler.GetStatus)

			// The OpenAPI document of the endpoints /llms.txt describes.
			r.Get("/openapi.json", serveOpenAPISpec)
			r.With(RateLimit(NewRateLimiter(5, time.Minute))).Post("/setup/complete", setupHandler.Complete)

			r.Post("/agents/enroll", enrollHandler.Enroll)

			r.Get("/ws", wsHandler.ServeWS)

			// Snapshot file download — the single-use ticket issued by the
			// admin-only POST /snapshots/{id}/download is the credential, so a
			// plain browser download (which cannot send headers) works.
			r.Get("/downloads/{ticket}", snapshotHandler.Download)
		})

		// --- Authenticated routes ---
		//
		// The "user" role is read-only: it can view dashboards, agents,
		// destinations, policies, jobs, snapshots and its own notifications.
		// Everything that changes backup configuration or makes an agent act
		// (including browsing a snapshot or listing an agent's volumes) is
		// admin-only, because destinations and policies decide what runs on
		// the agents and where their data goes. Objects have no owner, so a
		// write open to "user" would be a write on every agent.
		//
		// API tokens (ADR 0030) reach these routes as far as their scope
		// allows (requiredAPITokenScope): read for GET, operate for the
		// routes in apiTokenOperateRoutes, write for everything else. The
		// routes that manage accounts and credentials take a session only
		// (RequireSession). Every change made with a token is audited.
		r.Group(func(r chi.Router) {
			r.Use(Authenticate(cfg.AuthService, cfg.APITokenValidator))
			r.Use(auditAPITokenWrites(cfg.Audit, cfg.Logger))

			r.Get("/dashboard", dashboardHandler.Get)
			r.Get("/version", versionHandler.Get)

			r.Get("/users/me", userHandler.GetMe)
			r.With(RequireSession).Patch("/users/me", userHandler.UpdateMe)

			// API tokens (ADR 0027): each user manages their own, from a
			// session only.
			r.With(RequireSession).Get("/users/me/api-tokens", apiTokenHandler.ListMine)
			r.With(RequireSession).Post("/users/me/api-tokens", apiTokenHandler.CreateMine)
			r.With(RequireSession).Delete("/users/me/api-tokens/{id}", apiTokenHandler.RevokeMine)

			// Two-factor self-service enrollment. These live under /api/v1/auth
			// so the refresh cookie (scoped to /api/v1/auth) reaches Verify.
			r.Get("/auth/2fa/status", twoFactorHandler.Status)
			r.With(RequireSession).Post("/auth/2fa/setup", twoFactorHandler.Setup)
			r.With(RequireSession).Post("/auth/2fa/verify", twoFactorHandler.Verify)
			r.With(RequireSession).Post("/auth/2fa/disable", twoFactorHandler.Disable)
			r.With(RequireSession).Post("/auth/2fa/recovery-codes/regenerate", twoFactorHandler.RegenerateRecoveryCodes)

			// Agents
			r.Get("/agents", agentHandler.List)
			r.Get("/agents/{id}", agentHandler.GetByID)
			r.With(RequireRole("admin")).Patch("/agents/{id}", agentHandler.Update)
			r.With(RequireRole("admin")).Delete("/agents/{id}", agentHandler.Delete)
			r.With(RequireRole("admin")).Post("/agents/{id}/reset-identity", agentHandler.ResetIdentity)
			r.With(RequireRole("admin")).Get("/agents/{id}/usage", agentHandler.Usage)
			r.With(RequireRole("admin")).Get("/agents/{id}/volumes", agentHandler.ListVolumes)

			// Destinations
			r.Get("/destinations", destinationHandler.List)
			r.With(RequireRole("admin")).Post("/destinations", destinationHandler.Create)
			r.Get("/destinations/{id}", destinationHandler.GetByID)
			r.With(RequireRole("admin")).Patch("/destinations/{id}", destinationHandler.Update)
			r.With(RequireRole("admin")).Delete("/destinations/{id}", destinationHandler.Delete)
			r.With(RequireRole("admin")).Get("/destinations/{id}/usage", destinationHandler.Usage)
			r.With(RequireRole("admin")).Post("/destinations/{id}/import", destinationHandler.Import)
			r.With(RequireRole("admin")).Post("/destinations/{id}/check-repo", destinationHandler.CheckRepo)
			r.With(RequireRole("admin")).Post("/destinations/{id}/trigger-retention", destinationHandler.TriggerRetention)
			r.With(RequireRole("admin")).Post("/destinations/{id}/trigger-check", destinationHandler.TriggerCheck)
			r.With(RequireRole("admin")).Post("/destinations/{id}/sync", destinationHandler.Sync)
			r.With(RequireRole("admin")).Post("/destinations/{id}/reset-repository", destinationHandler.ResetRepository)
			r.With(RequireRole("admin")).Post("/destinations/{id}/retention-scope/preview", destinationHandler.PreviewRetentionScope)
			r.With(RequireRole("admin")).Put("/destinations/{id}/retention-scope", destinationHandler.SetRetentionScope)
			// Maintenance mode and repairs (ADR 0026): no job can claim a
			// destination in maintenance, and a repair runs one restic repair
			// command on its maintenance agent.
			r.With(RequireRole("admin")).Put("/destinations/{id}/maintenance", repairHandler.SetMaintenance)
			r.With(RequireRole("admin")).Post("/destinations/{id}/repair", repairHandler.Repair)

			// Policies
			r.Get("/policies", policyHandler.List)
			r.With(RequireRole("admin")).Post("/policies", policyHandler.Create)
			r.With(RequireRole("admin")).Post("/policies/healthcheck/test", policyHandler.TestHealthcheck)
			r.Get("/policies/{id}", policyHandler.GetByID)
			r.With(RequireRole("admin")).Patch("/policies/{id}", policyHandler.Update)
			r.With(RequireRole("admin")).Delete("/policies/{id}", policyHandler.Delete)
			r.With(RequireRole("admin")).Post("/policies/{id}/trigger", policyHandler.Trigger)
			r.Get("/policies/{id}/jobs", jobHandler.ListByPolicy)

			// Jobs
			r.Get("/jobs", jobHandler.List)
			r.Get("/jobs/{id}", jobHandler.GetByID)
			r.Get("/jobs/{id}/logs", jobHandler.GetLogs)
			r.With(RequireRole("admin")).Post("/jobs/{id}/cancel", jobHandler.Cancel)

			// Snapshots
			r.Get("/snapshots", snapshotHandler.List)
			r.Get("/snapshots/{id}", snapshotHandler.GetByID)
			r.With(RequireRole("admin")).Delete("/snapshots/{id}", snapshotHandler.Delete)
			r.With(RequireRole("admin")).Post("/snapshots/{id}/restore", snapshotHandler.Restore)
			r.With(RequireRole("admin")).Get("/snapshots/{id}/browse", snapshotHandler.Browse)
			r.With(RequireRole("admin")).Post("/snapshots/{id}/download", snapshotHandler.CreateDownload)

			// Notifications
			r.Get("/notifications", notificationHandler.List)
			r.Patch("/notifications/{id}/read", notificationHandler.MarkAsRead)
			r.Patch("/notifications/read-all", notificationHandler.MarkAllAsRead)

			// --- Admin-only routes ---
			r.Group(func(r chi.Router) {
				r.Use(RequireRole("admin"))

				// Every user's API tokens, from a session only.
				r.With(RequireSession).Get("/api-tokens", apiTokenHandler.ListAll)
				r.With(RequireSession).Delete("/api-tokens/{id}", apiTokenHandler.Revoke)

				// Accounts and credentials, from a session only (ADR 0030):
				// users and their passwords, OIDC providers, and SMTP, which
				// carries password reset links. A token, whatever its scope,
				// can neither create an account nor take one over.
				r.Group(func(r chi.Router) {
					r.Use(RequireSession)

					// User management
					r.Get("/users", userHandler.List)
					r.Post("/users", userHandler.Create)
					r.Get("/users/{id}", userHandler.GetByID)
					r.Patch("/users/{id}", userHandler.Update)
					r.Delete("/users/{id}", userHandler.Delete)
					r.Post("/users/{id}/2fa/reset", twoFactorHandler.AdminReset)
					r.Post("/users/{id}/password", userHandler.SetPassword)

					// OIDC provider configuration (multiple providers supported)
					r.Get("/settings/oidc", settingsHandler.ListOIDC)
					r.Post("/settings/oidc", settingsHandler.CreateOIDC)
					r.Get("/settings/oidc/{id}", settingsHandler.GetOIDCByID)
					r.Put("/settings/oidc/{id}", settingsHandler.UpdateOIDC)
					r.Delete("/settings/oidc/{id}", settingsHandler.DeleteOIDC)

					// SMTP configuration
					r.Get("/settings/smtp", settingsHandler.GetSMTP)
					r.Put("/settings/smtp", settingsHandler.UpsertSMTP)
					// Test sends reach out to a server of the admin's choice: rate
					// limited so they cannot become a way to send mail or requests.
					r.With(RateLimit(NewRateLimiter(5, time.Minute))).Post("/settings/smtp/test", settingsHandler.TestSMTP)
				})

				// Webhook configuration
				r.Get("/settings/webhook", settingsHandler.GetWebhook)
				r.Put("/settings/webhook", settingsHandler.UpsertWebhook)
				r.With(RateLimit(NewRateLimiter(5, time.Minute))).Post("/settings/webhook/test", settingsHandler.TestWebhook)

				// Notification providers (Gotify, ntfy, Telegram...)
				r.Get("/settings/notification-providers", notificationProviderHandler.List)
				r.Post("/settings/notification-providers", notificationProviderHandler.Create)
				r.Put("/settings/notification-providers/{id}", notificationProviderHandler.Update)
				r.Delete("/settings/notification-providers/{id}", notificationProviderHandler.Delete)
				r.With(RateLimit(NewRateLimiter(5, time.Minute))).Post("/settings/notification-providers/test", notificationProviderHandler.Test)

				// Notification event toggles
				r.Get("/settings/notifications", settingsHandler.GetNotificationSettings)
				r.Put("/settings/notifications", settingsHandler.UpsertNotificationSettings)

				// Job-log retention
				r.Get("/settings/logs", settingsHandler.GetLogRetention)
				r.Put("/settings/logs", settingsHandler.UpsertLogRetention)
				r.Post("/settings/logs/prune", settingsHandler.PruneLogsNow)
				r.Get("/settings/jobs-queue", settingsHandler.GetJobQueue)
				r.Put("/settings/jobs-queue", settingsHandler.UpsertJobQueue)

				// Periodic snapshot sync
				r.Get("/settings/snapshot-sync", settingsHandler.GetSnapshotSync)
				r.Put("/settings/snapshot-sync", settingsHandler.UpsertSnapshotSync)

				// Notification delivery queue visibility
				r.Get("/notifications/queue", notificationHandler.ListDeliveryQueue)

				// Audit log — read-only, append-only records of admin mutations
				r.Get("/audit", auditHandler.List)
			})
		})
	})

	return r
}
