package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.uber.org/zap"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/agentwatchdog"
	"github.com/arkeep-io/arkeep/server/internal/api"
	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/changes"
	"github.com/arkeep-io/arkeep/server/internal/checkscheduler"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destqueue"
	grpcserver "github.com/arkeep-io/arkeep/server/internal/grpc"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
	"github.com/arkeep-io/arkeep/server/internal/housekeeping"
	"github.com/arkeep-io/arkeep/server/internal/jobreport"
	"github.com/arkeep-io/arkeep/server/internal/logretention"
	"github.com/arkeep-io/arkeep/server/internal/metrics"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/arkeep-io/arkeep/server/internal/retentionscheduler"
	"github.com/arkeep-io/arkeep/server/internal/scheduler"
	"github.com/arkeep-io/arkeep/server/internal/snapshotsync"
	"github.com/arkeep-io/arkeep/server/internal/staleness"
	"github.com/arkeep-io/arkeep/server/internal/telemetry"
	"github.com/arkeep-io/arkeep/server/internal/websocket"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type config struct {
	httpAddr      string
	grpcAddr      string
	grpcTLSCert   string
	grpcTLSKey    string
	dbDriver      string
	dbDSN         string
	secretKey     string
	logLevel      string
	dataDir       string
	agentSecret   string
	baseURL       string
	secureCookies bool
	telemetry     bool
	updateCheck   bool
	grpcInsecure  bool
	// trustedProxies is ARKEEP_TRUSTED_PROXIES (see api.ParseTrustedProxies).
	trustedProxies string
	// metricsToken, when set, is required as a bearer token on /metrics.
	metricsToken string
}

func main() {
	if err := newRootCmd().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	cfg := &config{}

	root := &cobra.Command{
		Use:   "arkeep-server",
		Short: "Arkeep server — central backup management server",
		Long: `Arkeep server is the central component of the Arkeep backup system.
It exposes a REST API for the web GUI, a gRPC server for agents,
and manages scheduling, policies, and notifications.`,
		// A runtime error is not a usage error: printing the help after it only
		// buries the error in the logs.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg.secretsFromEnv()
			return run(cmd.Context(), cfg)
		},
	}

	root.AddCommand(newVersionCmd())

	root.PersistentFlags().StringVar(&cfg.httpAddr, "http-addr", envOrDefault("ARKEEP_HTTP_ADDR", ":8080"), "HTTP API and GUI listen address")
	root.PersistentFlags().StringVar(&cfg.grpcAddr, "grpc-addr", envOrDefault("ARKEEP_GRPC_ADDR", ":9090"), "gRPC server listen address for agents")
	root.PersistentFlags().StringVar(&cfg.grpcTLSCert, "grpc-tls-cert", envOrDefault("ARKEEP_GRPC_TLS_CERT", ""), "Path to PEM certificate file for gRPC TLS (requires --grpc-tls-key)")
	root.PersistentFlags().StringVar(&cfg.grpcTLSKey, "grpc-tls-key", envOrDefault("ARKEEP_GRPC_TLS_KEY", ""), "Path to PEM private key file for gRPC TLS (requires --grpc-tls-cert)")
	root.PersistentFlags().StringVar(&cfg.dbDriver, "db-driver", envOrDefault("ARKEEP_DB_DRIVER", "sqlite"), "Database driver (sqlite or postgres)")
	root.PersistentFlags().StringVar(&cfg.dbDSN, "db-dsn", envOrDefault("ARKEEP_DB_DSN", "./arkeep.db"), "Database DSN or file path for SQLite")
	root.PersistentFlags().StringVar(&cfg.secretKey, "secret-key", "", "Master secret key for encrypting credentials at rest (required; or ARKEEP_SECRET_KEY)")
	root.PersistentFlags().StringVar(&cfg.logLevel, "log-level", envOrDefault("ARKEEP_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
	root.PersistentFlags().StringVar(&cfg.dataDir, "data-dir", envOrDefault("ARKEEP_DATA_DIR", "./data"), "Directory for server data (RSA keys, etc.)")
	root.PersistentFlags().StringVar(&cfg.agentSecret, "agent-secret", "", "Shared secret agents present to enroll and authenticate (required; or ARKEEP_AGENT_SECRET)")
	root.PersistentFlags().StringVar(&cfg.baseURL, "base-url", envOrDefault("ARKEEP_BASE_URL", ""), "External base URL of the server (e.g. https://arkeep.example.com); used for links in outbound email. Required for self-service password reset emails (disabled when unset)")
	root.PersistentFlags().BoolVar(&cfg.secureCookies, "secure-cookies", envOrDefault("ARKEEP_SECURE_COOKIES", "false") == "true", "Set Secure flag on auth cookies (enable in production over HTTPS)")
	root.PersistentFlags().BoolVar(&cfg.telemetry, "telemetry", envOrDefault("ARKEEP_TELEMETRY", "true") != "false", "Send anonymous usage stats (opt-out)")
	root.PersistentFlags().BoolVar(&cfg.updateCheck, "update-check", envOrDefault("ARKEEP_UPDATE_CHECK", "true") != "false", "Check GitHub for new Arkeep releases (set to false to never contact api.github.com)")
	root.PersistentFlags().StringVar(&cfg.trustedProxies, "trusted-proxies", envOrDefault("ARKEEP_TRUSTED_PROXIES", ""), "Comma-separated IPs/CIDRs of reverse proxies whose X-Forwarded-For is trusted for the client address (default: loopback only; \"none\" to trust none)")
	root.PersistentFlags().StringVar(&cfg.metricsToken, "metrics-token", "", "Bearer token required to read /metrics (unset: /metrics is public; or ARKEEP_METRICS_TOKEN)")
	root.PersistentFlags().BoolVar(&cfg.grpcInsecure, "grpc-insecure", envOrDefault("ARKEEP_GRPC_INSECURE", "false") == "true", "Disable TLS for gRPC transport (development only — never use in production)")

	return root
}

// secretsFromEnv reads from the environment the secrets not given as flags.
// They are not the flags' default values, which the help prints.
func (c *config) secretsFromEnv() {
	if c.secretKey == "" {
		c.secretKey = os.Getenv("ARKEEP_SECRET_KEY")
	}
	if c.agentSecret == "" {
		c.agentSecret = os.Getenv("ARKEEP_AGENT_SECRET")
	}
	if c.metricsToken == "" {
		c.metricsToken = os.Getenv("ARKEEP_METRICS_TOKEN")
	}
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("arkeep-server %s (commit: %s, built: %s)\n", version, commit, date)
		},
	}
}

func run(ctx context.Context, cfg *config) error {
	logger, err := buildLogger(cfg.logLevel)
	if err != nil {
		return fmt.Errorf("failed to build logger: %w", err)
	}
	defer logger.Sync() //nolint:errcheck

	if cfg.secretKey == "" {
		return fmt.Errorf("secret key is required — set --secret-key or ARKEEP_SECRET_KEY")
	}

	// Without an agent secret, enrollment would hand an mTLS client
	// certificate to anyone who can reach the HTTP port, and the gRPC port
	// would accept any client: refuse to start rather than run open.
	if cfg.agentSecret == "" {
		return fmt.Errorf("agent secret is required — set --agent-secret or ARKEEP_AGENT_SECRET (generate one with: openssl rand -hex 24)")
	}

	trustedProxies, err := api.ParseTrustedProxies(cfg.trustedProxies)
	if err != nil {
		return fmt.Errorf("invalid --trusted-proxies / ARKEEP_TRUSTED_PROXIES: %w", err)
	}
	if cfg.metricsToken == "" {
		logger.Warn("/metrics is public and leaves out the per-policy and per-destination metrics: set ARKEEP_METRICS_TOKEN to require a bearer token and include them, or block it at the reverse proxy")
	}

	// Password reset links are only ever built from the configured base URL,
	// never from request headers, so without it reset emails are disabled.
	if cfg.baseURL == "" {
		logger.Warn("base-url not configured — self-service password reset emails are disabled (set ARKEEP_BASE_URL)")
	}

	logger.Info("starting arkeep server",
		zap.String("version", version),
		zap.String("http_addr", cfg.httpAddr),
		zap.String("grpc_addr", cfg.grpcAddr),
		zap.String("db_driver", cfg.dbDriver),
		zap.String("log_level", cfg.logLevel),
	)

	// --- Signal handling ---
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// --- Encryption ---
	// InitEncryption must be called before opening the database so that
	// EncryptedString fields can encrypt/decrypt transparently on read/write.
	// The key is derived via SHA-256 so that the full 256 bits of AES-256 are
	// always used regardless of the length or content of the secret key string.
	// A short secret (e.g. 8 chars) would otherwise leave most of the key as
	// zero bytes, dramatically reducing the effective brute-force resistance.
	keySum := sha256.Sum256([]byte(cfg.secretKey))
	if err := db.InitEncryption(keySum[:]); err != nil {
		return fmt.Errorf("failed to initialize encryption: %w", err)
	}

	// --- Database ---
	gormDB, err := connectDB(ctx, cfg.dbDriver, func() (*gorm.DB, error) {
		return db.New(db.Config{
			Driver:   cfg.dbDriver,
			DSN:      cfg.dbDSN,
			Logger:   logger,
			LogLevel: gormLogLevel(cfg.logLevel),
		})
	}, logger, dbWaitTimeout, dbRetryInterval)
	if err != nil {
		return fmt.Errorf("failed to connect to database: %w", err)
	}
	sqlDB, err := gormDB.DB()
	if err != nil {
		return fmt.Errorf("failed to get sql.DB: %w", err)
	}
	defer func() {
		if err := sqlDB.Close(); err != nil {
			logger.Warn("failed to close database", zap.Error(err))
		}
	}()

	// --- Repositories ---
	// The hub is created first: the repositories of the objects the GUI lists
	// announce their writes on it (changes topics), so that open pages refresh
	// themselves. Bursts of changes are coalesced to one per type and second.
	wsHub := websocket.NewHub()
	changePublisher := changes.Coalesce(wsHub, changes.CoalesceWindow)
	userRepo := changes.NewUserRepository(repositories.NewUserRepository(gormDB), changePublisher)
	refreshTokenRepo := repositories.NewRefreshTokenRepository(gormDB)
	agentRepo := changes.NewAgentRepository(repositories.NewAgentRepository(gormDB), changePublisher)
	destinationRepo := changes.NewDestinationRepository(repositories.NewDestinationRepository(gormDB), changePublisher)
	policyRepo := changes.NewPolicyRepository(repositories.NewPolicyRepository(gormDB), changePublisher)
	jobRepo := changes.NewJobRepository(repositories.NewJobRepository(gormDB), changePublisher)
	snapshotRepo := changes.NewSnapshotRepository(repositories.NewSnapshotRepository(gormDB), changePublisher)
	notificationRepo := repositories.NewNotificationRepository(gormDB)
	oidcProviderRepo := repositories.NewOIDCProviderRepository(gormDB)
	notificationProviderRepo := repositories.NewNotificationProviderRepository(gormDB)
	settingsRepo := repositories.NewSettingsRepository(gormDB)
	dashboardRepo := repositories.NewDashboardRepository(gormDB)
	auditRepo := changes.NewAuditRepository(repositories.NewAuditRepository(gormDB), changePublisher)
	resetTokenRepo := repositories.NewPasswordResetTokenRepository(gormDB)
	challengeRepo := repositories.NewTwoFactorChallengeRepository(gormDB)
	passwordChangeRepo := repositories.NewPasswordChangeChallengeRepository(gormDB)
	recoveryCodeRepo := repositories.NewRecoveryCodeRepository(gormDB)
	apiTokenRepo := repositories.NewAPITokenRepository(gormDB)

	// The initial admin can only be created within api.SetupWindow of this
	// start (see api/setup.go); tell the operator before the window closes.
	if _, users, err := userRepo.List(ctx, repositories.ListOptions{Limit: 1}); err == nil && users == 0 {
		logger.Warn("initial setup pending — open the web UI and create the admin account before the setup window closes; restart the server to reopen it",
			zap.Duration("setup_window", api.SetupWindow))
	}

	// --- Auth ---
	// In development (no data dir or missing key files), ephemeral keys are
	// generated in memory. In production, persistent PEM files are used so
	// tokens survive server restarts.
	jwtManager, err := buildJWTManager(cfg.dataDir, logger)
	if err != nil {
		return fmt.Errorf("failed to initialize JWT manager: %w", err)
	}

	localProvider := auth.NewLocalAuthProvider(userRepo, refreshTokenRepo, jwtManager, logger)
	oidcProvider := auth.NewOIDCAuthProvider(oidcProviderRepo, userRepo, refreshTokenRepo, apiTokenRepo, jwtManager, logger)
	denylist := auth.NewDenylist()
	authService := auth.NewAuthService(localProvider, oidcProvider, refreshTokenRepo, jwtManager, denylist)

	// --- gRPC PKI (auto-generated) ---
	// EnsureCerts is only called when no external TLS cert is configured.
	// When an external cert is provided (e.g. via Let's Encrypt / cert-manager),
	// the auto-PKI and the enrollment endpoint are skipped entirely.
	var autoCerts *grpcserver.AutoCerts
	if cfg.grpcTLSCert == "" && !cfg.grpcInsecure {
		autoCerts, err = grpcserver.EnsureCerts(cfg.dataDir, logger)
		if err != nil {
			return fmt.Errorf("failed to initialize gRPC PKI: %w", err)
		}
		logger.Info("gRPC CA cert available for agent enrollment",
			zap.String("ca_cert", autoCerts.CACertFile),
			zap.String("enroll_endpoint", "POST /api/v1/agents/enroll"),
		)
	}

	// --- Agent Manager ---
	agentMgr := agentmanager.New(logger)

	// --- Metrics ---
	// Register custom collectors against the default Prometheus registry so that
	// Go runtime and process metrics (from default collectors) are included automatically.
	m := metrics.New(prometheus.DefaultRegisterer)
	metrics.RegisterAgentsGauge(prometheus.DefaultRegisterer, agentMgr.ConnectedAgentsCount)
	// The per-policy and per-destination gauges carry names and query the
	// database on every scrape, so they are never exposed without a token.
	if cfg.metricsToken != "" {
		if err := metrics.RegisterStateCollector(prometheus.DefaultRegisterer, repositories.NewMetricsRepository(gormDB), logger); err != nil {
			return fmt.Errorf("failed to register per-policy metrics: %w", err)
		}
	}

	// --- Recover jobs orphaned by a server restart ---
	// A job that was running when the process stopped has no stream teardown to
	// recover it and would stay "running" forever. Marking it interrupted lets the
	// normal resume path pick it up when its agent reconnects. Runs before the
	// scheduler and the gRPC server so no agent can reconnect mid-sweep.
	if n, err := jobRepo.MarkRunningJobsInterrupted(ctx, "server restarted"); err != nil {
		logger.Warn("failed to recover jobs left running by a previous run", zap.Error(err))
	} else if n > 0 {
		logger.Info("recovered jobs left running by a previous run", zap.Int64("count", n))
	}
	// Then clear any destination busy gate still held by a job that is no longer
	// pending/running — e.g. one cancelled before its release reached the gate
	// (issue #290) — so the GUI's busy state only shows operations in flight.
	if n, err := destinationRepo.ReleaseStaleBusy(ctx); err != nil {
		logger.Warn("failed to release stale destination busy gates", zap.Error(err))
	} else if n > 0 {
		logger.Info("released stale destination busy gates", zap.Int64("count", n))
	}

	// --- Retention migration backfill (issue #130) ---
	// One-time: populates each destination's new retention fields from
	// whichever policy used to own that value. Must run before the retention
	// scheduler starts, so its first tick already sees correct schedules.
	if err := backfillDestinationRetention(ctx, gormDB, destinationRepo, settingsRepo, logger); err != nil {
		logger.Warn("destination retention backfill failed", zap.Error(err))
	}

	// One-time: erase secrets removed before secure_delete was enabled from
	// the SQLite file's free space (issue #289).
	if err := vacuumSecretResidue(ctx, gormDB, settingsRepo, logger); err != nil {
		logger.Warn("database vacuum for removed secrets failed", zap.Error(err))
	}

	// --- Destination queue ---
	// Jobs that find a destination busy with another backup or retention sweep
	// wait here and start once all their destinations are free (issue #285).
	// Both schedulers enqueue into it and register as its starters.
	destQueue := destqueue.New(jobRepo, destinationRepo, settingsRepo, agentMgr, logger)

	// --- Scheduler ---
	sched, err := scheduler.New(policyRepo, jobRepo, destinationRepo, agentMgr, logger)
	if err != nil {
		return fmt.Errorf("failed to create scheduler: %w", err)
	}
	sched.SetQueue(destQueue)
	destQueue.RegisterStarter("backup", sched)
	if err := sched.Start(ctx); err != nil {
		return fmt.Errorf("failed to start scheduler: %w", err)
	}
	defer func() {
		if err := sched.Stop(); err != nil {
			logger.Warn("scheduler shutdown error", zap.Error(err))
		}
	}()

	// --- Retention scheduler ---
	// Runs each destination's retention sweep on its own independent
	// schedule, fully detached from backup jobs (issue #130).
	retentionSched, err := retentionscheduler.New(destinationRepo, jobRepo, agentRepo, agentMgr, logger)
	if err != nil {
		return fmt.Errorf("failed to create retention scheduler: %w", err)
	}
	retentionSched.SetQueue(destQueue)
	destQueue.RegisterStarter("retention", retentionSched)
	if err := retentionSched.Start(ctx); err != nil {
		return fmt.Errorf("failed to start retention scheduler: %w", err)
	}
	defer func() {
		if err := retentionSched.Stop(); err != nil {
			logger.Warn("retention scheduler shutdown error", zap.Error(err))
		}
	}()

	// --- Check scheduler ---
	// Runs each destination's repository integrity check (restic check) on
	// its own schedule (issue #307).
	checkSched, err := checkscheduler.New(destinationRepo, jobRepo, agentMgr, logger)
	if err != nil {
		return fmt.Errorf("failed to create check scheduler: %w", err)
	}
	checkSched.SetQueue(destQueue)
	destQueue.RegisterStarter("check", checkSched)
	if err := checkSched.Start(ctx); err != nil {
		return fmt.Errorf("failed to start check scheduler: %w", err)
	}
	defer func() {
		if err := checkSched.Stop(); err != nil {
			logger.Warn("check scheduler shutdown error", zap.Error(err))
		}
	}()

	// --- WebSocket Hub ---
	// The hub must start before the HTTP server so clients can connect
	// immediately after the server is ready.

	// background tracks the long-running services started below. They all
	// return once ctx is cancelled, and shutdown waits for them before the
	// deferred calls stop the schedulers and close the database, so none of
	// them is left querying a closed database.
	var background sync.WaitGroup
	background.Go(func() { wsHub.Run(ctx) })

	// --- Notification Service ---
	// Must be created after the hub so it can publish real-time in-app
	// notifications. The service is the single writer to the notifications
	// table and the single caller of hub.Publish on notification topics.
	notifService := notification.NewService(notification.Config{
		NotifRepo:    notificationRepo,
		UserRepo:     userRepo,
		SettingsRepo: settingsRepo,
		PolicyRepo:   policyRepo,
		JobRepo:      jobRepo,
		ProviderRepo: notificationProviderRepo,
		Hub:          wsHub,
		Logger:       logger,
		BaseURL:      cfg.baseURL,
	})
	// Start the background delivery retrier. It polls every 30 s for pending
	// email/webhook deliveries and retries them with exponential backoff
	// (max 3 attempts: +5 min → +30 min → exhausted).
	background.Go(func() { notifService.Start(ctx) })

	// The scheduler is built before the hub, so it gets the notification service
	// here. It uses it only to report that automatic resume of a repeatedly
	// interrupted backup has given up.
	sched.SetNotificationService(notifService)

	// --- Healthchecks pinger ---
	// Pings each policy's Healthchecks.io check on backup start, success and
	// failure (issue #294), and each destination's checks for its retention
	// sweeps and integrity checks. Policies and destinations without a ping
	// URL are skipped.
	hcPinger := healthcheck.NewPinger(jobRepo, policyRepo, destinationRepo, logger)
	sched.SetPinger(hcPinger)
	retentionSched.SetPinger(hcPinger)
	checkSched.SetPinger(hcPinger)

	// The queue reports a job that timed out waiting like any failed backup.
	destQueue.SetNotificationService(notifService)
	destQueue.SetPinger(hcPinger)
	destQueue.SetHub(wsHub)
	background.Go(func() { destQueue.Run(ctx) })

	// --- Log retention ---
	// Periodically prunes old job_logs rows so the database does not grow
	// without bound. Disabled by default (see Settings → Log Retention); it only
	// deletes rows once an administrator configures a retention window.
	logRetentionSvc := logretention.NewService(jobRepo, settingsRepo, logger)
	background.Go(func() { logRetentionSvc.Start(ctx) })

	// --- Job report ---
	// Emails one report of all jobs that finished since the previous one,
	// hourly or daily (see Settings → Notifications). Off by default.
	jobReportSvc, err := jobreport.New(settingsRepo, notifService, logger)
	if err != nil {
		return fmt.Errorf("failed to create job report service: %w", err)
	}
	if err := jobReportSvc.Start(ctx); err != nil {
		return fmt.Errorf("failed to start job report service: %w", err)
	}
	defer func() {
		if err := jobReportSvc.Stop(); err != nil {
			logger.Warn("job report shutdown error", zap.Error(err))
		}
	}()

	// --- Housekeeping ---
	// Deletes expired refresh tokens and notifications read more than 30 days
	// ago, once a day.
	housekeepingSvc := housekeeping.NewService(refreshTokenRepo, notificationRepo, logger)
	background.Go(func() { housekeepingSvc.Start(ctx) })
	background.Go(func() { db.CleanWAL(ctx, gormDB, logger) })

	// --- Snapshot sync ---
	// Lists each destination's repository through a connected agent and makes
	// the snapshot records match it, so snapshots pruned or added outside
	// arkeep show up (issue #288). Runs on demand from the API, and
	// periodically once an administrator sets an interval (Settings →
	// Snapshot Sync).
	snapshotSyncSvc := snapshotsync.NewService(destinationRepo, snapshotRepo, settingsRepo, agentMgr, logger)
	background.Go(func() { snapshotSyncSvc.Start(ctx) })

	// --- Agent watchdog ---
	// Detects agents that stopped sending heartbeats (network partition, crash,
	// unplugged cable — anything that doesn't cleanly close the gRPC stream) and
	// marks them offline. Without this, such an agent would stay "online"
	// forever, since the only other trigger for "offline" is the StreamJobs
	// stream actually closing.
	agentWatchdogSvc := agentwatchdog.NewService(agentRepo, jobRepo, agentMgr, notifService, wsHub, logger)
	background.Go(func() { agentWatchdogSvc.Start(ctx) })

	// --- Staleness alerts ---
	// Notifies the admins once when a policy has had no successful backup, or
	// a destination no successful retention sweep or integrity check, for
	// longer than its staleness limit, and once when that ends: the case of
	// jobs that never run, so never fail.
	stalenessSvc := staleness.NewService(policyRepo, destinationRepo, jobRepo, notifService, logger)
	background.Go(func() { stalenessSvc.Start(ctx) })

	// --- gRPC server ---
	grpcSrv := grpcserver.New(
		grpcserver.Config{
			SharedSecret:    cfg.agentSecret,
			TLSCertFile:     cfg.grpcTLSCert,
			TLSKeyFile:      cfg.grpcTLSKey,
			AutoCerts:       autoCerts,
			PendingDispatch: sched,
			Queue:           destQueue,
			NotifService:    notifService,
			Pinger:          hcPinger,
			Metrics:         m,
		},
		agentMgr,
		agentRepo,
		jobRepo,
		snapshotRepo,
		policyRepo,
		destinationRepo,
		wsHub,
		logger,
	)

	// A listener that fails (port taken, unreadable certificate) shuts the
	// server down and makes run return its error, so the process exits
	// non-zero and a supervisor (systemd Restart=on-failure, Kubernetes) sees a
	// failure rather than a clean stop. Buffered: each listener sends at most once.
	listenErr := make(chan error, 2)

	go func() {
		if err := grpcSrv.ListenAndServe(ctx, cfg.grpcAddr); err != nil {
			logger.Error("gRPC server error", zap.Error(err))
			listenErr <- err
			cancel()
		}
	}()

	// --- HTTP router ---
	router := api.NewRouter(api.RouterConfig{
		Metrics:            m,
		DB:                 sqlDB,
		AuthService:        authService,
		Scheduler:          sched,
		RetentionScheduler: retentionSched,
		CheckScheduler:     checkSched,
		AgentManager:       agentMgr,
		Logger:             logger,
		Hub:                wsHub,
		Users:              userRepo,
		Agents:             agentRepo,
		Destinations:       destinationRepo,
		Policies:           policyRepo,
		Jobs:               jobRepo,
		Snapshots:          snapshotRepo,
		Notifications:      notificationRepo,
		OIDCProviders:      oidcProviderRepo,
		Settings:           settingsRepo,
		LogRetention:       logRetentionSvc,
		JobReport:          jobReportSvc,
		SnapshotSync:       snapshotSyncSvc,
		Secure:             cfg.secureCookies,
		Dashboard:          dashboardRepo,
		Audit:              auditRepo,
		ResetTokens:        resetTokenRepo,
		RefreshTokens:      refreshTokenRepo,
		Challenges:         challengeRepo,
		PasswordChanges:    passwordChangeRepo,
		RecoveryCodes:      recoveryCodeRepo,
		APITokens:          apiTokenRepo,
		APITokenValidator:  auth.NewAPITokenValidator(apiTokenRepo, userRepo, logger),
		Mailer:             notifService,
		Pinger:             hcPinger,
		Queue:              destQueue,
		PublicBaseURL:      cfg.baseURL,
		TrustedProxies:     trustedProxies,
		MetricsToken:       cfg.metricsToken,
		AutoCerts:          autoCerts,
		AgentSecret:        cfg.agentSecret,
		ServerVersion:      version,
		UpdateCheck:        cfg.updateCheck,

		NotificationProviders: notificationProviderRepo,
	})
	api.MountGUI(router, guiFS())

	// --- HTTP server ---
	httpSrv := &http.Server{
		Addr:         cfg.httpAddr,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		logger.Info("http server listening", zap.String("addr", cfg.httpAddr))
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", zap.Error(err))
			listenErr <- fmt.Errorf("http server: %w", err)
			cancel()
		}
	}()

	// --- Telemetry ---
	if cfg.telemetry {
		stats := &telemetryStats{agentRepo: agentRepo, policyRepo: policyRepo}
		reporter, firstRun, err := telemetry.New(version, cfg.dataDir, stats, logger)
		if err != nil {
			logger.Warn("telemetry: failed to initialize, disabling", zap.Error(err))
		} else {
			if firstRun {
				logger.Info("Arkeep collects anonymous usage statistics to help prioritize development.\n" +
					"No personal data, backup contents, or credentials are ever transmitted.\n" +
					"To opt out: set ARKEEP_TELEMETRY=false or --telemetry=false\n" +
					"Public stats: https://telemetry.arkeep.io")
			}
			background.Go(func() { reporter.Start(ctx) })
		}
	}

	// --- Wait for shutdown signal ---
	<-ctx.Done()
	logger.Info("shutting down arkeep server")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("http server graceful shutdown error", zap.Error(err))
	}

	stopped := make(chan struct{})
	go func() {
		background.Wait()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-shutdownCtx.Done():
		logger.Warn("background services did not stop in time, closing the database anyway")
	}

	logger.Info("arkeep server stopped")
	select {
	case err := <-listenErr:
		return err
	default:
		return nil
	}
}

// telemetryStats adapts repositories to the telemetry.StatsProvider interface
// without importing them from the telemetry package.
type telemetryStats struct {
	agentRepo  repositories.AgentRepository
	policyRepo repositories.PolicyRepository
}

func (s *telemetryStats) TotalAgentsCount() int {
	return s.agentRepo.TotalCount(context.Background())
}
func (s *telemetryStats) ActivePoliciesCount() int {
	return s.policyRepo.ActivePoliciesCount(context.Background())
}

// buildJWTManager loads RSA keys from the data directory if an operator placed
// them there, and otherwise generates keys in memory, the default. In-memory
// keys are intended: a restart invalidates every access token, including those
// on the in-memory denylist, and the GUI renews them from its refresh cookie,
// which is stored in the database and survives the restart.
func buildJWTManager(dataDir string, logger *zap.Logger) (*auth.JWTManager, error) {
	privPath := filepath.Join(dataDir, "jwt_private.pem")
	pubPath := filepath.Join(dataDir, "jwt_public.pem")

	_, err := os.Stat(privPath)
	if err == nil {
		logger.Info("loading JWT keys from disk", zap.String("private", privPath))
		return auth.NewJWTManagerFromFiles(privPath, pubPath, "arkeep-server")
	}
	if !errors.Is(err, os.ErrNotExist) {
		// Stat failed for a reason other than "file not found" (e.g. permission
		// denied). Falling back to ephemeral keys here would silently discard
		// persistent tokens, so treat it as a hard error instead.
		return nil, fmt.Errorf("JWT key file inaccessible (%s): %w", privPath, err)
	}

	logger.Info("signing access tokens with in-memory keys: a restart ends them, sessions renew from their refresh token",
		zap.String("optional_key_file", privPath),
	)
	return auth.NewJWTManagerGenerated("arkeep-server")
}

// dbWaitTimeout bounds how long the server waits for PostgreSQL at startup. It
// stays below the Helm chart's liveness window (about 70 s), so Kubernetes
// does not kill the pod while it waits.
const (
	dbWaitTimeout   = 60 * time.Second
	dbRetryInterval = 2 * time.Second
)

// connectDB opens the database with open. PostgreSQL often starts alongside
// the server (the chart's bundled database, a machine booting), so a failure
// is retried every interval until timeout. SQLite is a local file: its errors
// do not go away by waiting, and it fails at once.
func connectDB(ctx context.Context, driver string, open func() (*gorm.DB, error), logger *zap.Logger, timeout, interval time.Duration) (*gorm.DB, error) {
	gdb, err := open()
	if err == nil || driver != "postgres" {
		return gdb, err
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		logger.Warn("waiting for the database", zap.Error(err))
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(interval):
		}
		if gdb, err = open(); err == nil {
			return gdb, nil
		}
	}
	return nil, fmt.Errorf("database still unreachable after %s: %w", timeout, err)
}

// gormLogLevel maps the application log level string to a GORM logger level.
func gormLogLevel(level string) gormlogger.LogLevel {
	switch level {
	case "debug":
		return gormlogger.Info
	case "info":
		return gormlogger.Warn
	default:
		return gormlogger.Error
	}
}

func buildLogger(level string) (*zap.Logger, error) {
	var cfg zap.Config

	switch level {
	case "debug":
		cfg = zap.NewDevelopmentConfig()
	default:
		cfg = zap.NewProductionConfig()
	}

	switch level {
	case "debug":
		cfg.Level = zap.NewAtomicLevelAt(zap.DebugLevel)
	case "info":
		cfg.Level = zap.NewAtomicLevelAt(zap.InfoLevel)
	case "warn":
		cfg.Level = zap.NewAtomicLevelAt(zap.WarnLevel)
	case "error":
		cfg.Level = zap.NewAtomicLevelAt(zap.ErrorLevel)
	default:
		cfg.Level = zap.NewAtomicLevelAt(zap.InfoLevel)
	}

	return cfg.Build()
}

func envOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}
