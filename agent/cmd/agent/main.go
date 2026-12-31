// Package main is the entry point for the arkeep-agent binary.
// It wires all internal packages together and starts the connection loop.
//
// Startup sequence:
//  1. Parse CLI flags / environment variables
//  2. Build logger
//  3. Extract embedded restic and rclone binaries (idempotent)
//  4. Optionally connect to Docker (non-fatal if unavailable)
//  5. Build executor (job queue + restic wrapper + hooks runner)
//  6. Build connection manager (gRPC client)
//  7. Start executor worker and connection loop
//  8. Block until SIGINT/SIGTERM, then graceful shutdown
package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/connection"
	"github.com/arkeep-io/arkeep/agent/internal/docker"
	"github.com/arkeep-io/arkeep/agent/internal/executor"
	"github.com/arkeep-io/arkeep/agent/internal/hooks"
	"github.com/arkeep-io/arkeep/agent/internal/restic"
)

var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

type config struct {
	serverAddr     string
	serverHTTPAddr string
	sharedSecret   string
	stateDir       string
	dockerSocket   string
	logLevel       string
	grpcTLSCA      string
	grpcInsecure   bool
	dockerHostRoot string
	hostname       string
	limitUpload    string
	limitDownload  string

	allowEphemeralLocal bool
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
		Use:   "arkeep-agent",
		Short: "Arkeep agent — backup agent for the Arkeep system",
		Long: `Arkeep agent runs on each machine to be backed up.
It connects to the Arkeep server via a persistent gRPC stream,
receives backup jobs, and executes them using the embedded restic binary.`,
		// A runtime error is not a usage error: printing the help after it only
		// buries the error in the logs.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg.secretsFromEnv()
			return run(cmd.Context(), cfg)
		},
	}

	root.AddCommand(newVersionCmd())

	root.PersistentFlags().StringVar(&cfg.serverAddr, "server-addr", envOrDefault("ARKEEP_SERVER_ADDR", "localhost:9090"), "Arkeep server gRPC address (host:port)")
	root.PersistentFlags().StringVar(&cfg.sharedSecret, "agent-secret", "", "Shared secret for gRPC authentication, the same as the server's (or ARKEEP_AGENT_SECRET)")
	root.PersistentFlags().StringVar(&cfg.stateDir, "state-dir", envOrDefault("ARKEEP_STATE_DIR", defaultStateDir()), "Directory for agent state (agent-state.json, extracted binaries)")
	root.PersistentFlags().StringVar(&cfg.dockerSocket, "docker-socket", envOrDefault("ARKEEP_DOCKER_SOCKET", ""), "Docker socket path (empty = platform default)")
	root.PersistentFlags().StringVar(&cfg.logLevel, "log-level", envOrDefault("ARKEEP_LOG_LEVEL", "info"), "Log level (debug, info, warn, error)")
	root.PersistentFlags().StringVar(&cfg.grpcTLSCA, "grpc-tls-ca", envOrDefault("ARKEEP_GRPC_TLS_CA", ""), "Path to CA certificate for gRPC TLS (for self-signed server certs; leave empty for system pool)")
	root.PersistentFlags().BoolVar(&cfg.grpcInsecure, "grpc-insecure", envOrDefault("ARKEEP_GRPC_INSECURE", "false") == "true", "Disable TLS for gRPC transport (development only — never use in production)")
	root.PersistentFlags().StringVar(&cfg.serverHTTPAddr, "server-http-addr", envOrDefault("ARKEEP_SERVER_HTTP_ADDR", ""), "Base URL of the server HTTP API for enrollment (default: derived from --server-addr with port 8080)")
	root.PersistentFlags().StringVar(&cfg.dockerHostRoot, "docker-host-root", envOrDefault("ARKEEP_DOCKER_HOST_ROOT", ""), "Container path where the host filesystem is mounted (default: /hostfs when running inside Docker, empty otherwise). Override only if you mount the host filesystem at a custom path.")
	root.PersistentFlags().StringVar(&cfg.hostname, "hostname", envOrDefault("ARKEEP_AGENT_HOSTNAME", ""), "Hostname reported to the server and recorded on snapshots (default: the host's hostname, read from <docker-host-root>/etc/hostname inside Docker)")
	root.PersistentFlags().StringVar(&cfg.limitUpload, "limit-upload", envOrDefault("ARKEEP_LIMIT_UPLOAD", ""), "Default upload rate limit for restic, e.g. 512KiB or 10MiB (per second; a bare number is KiB/s, empty is no limit). Not applied to local destinations; a policy's own limit replaces it for its backups")
	root.PersistentFlags().StringVar(&cfg.limitDownload, "limit-download", envOrDefault("ARKEEP_LIMIT_DOWNLOAD", ""), "Default download rate limit for restic, e.g. 512KiB or 10MiB (per second; a bare number is KiB/s, empty is no limit). Not applied to local destinations; a policy's own limit replaces it for its backups")
	// ParseBool, not == "true": the Home Assistant Supervisor passes a boolean
	// option as "True".
	allowEphemeral, _ := strconv.ParseBool(os.Getenv("ARKEEP_ALLOW_EPHEMERAL_LOCAL_DESTINATION"))
	root.PersistentFlags().BoolVar(&cfg.allowEphemeralLocal, "allow-ephemeral-local-destination", allowEphemeral, "In a container, back up to a local destination even when it is not on a bind mount or a volume (the repository is lost when the container is recreated)")

	return root
}

// secretsFromEnv reads ARKEEP_AGENT_SECRET when --agent-secret is not given.
// It is not the flag's default value, which the help prints.
func (c *config) secretsFromEnv() {
	if c.sharedSecret == "" {
		c.sharedSecret = os.Getenv("ARKEEP_AGENT_SECRET")
	}
}

// rateLimits reads --limit-upload and --limit-download.
func (c *config) rateLimits() (restic.Limits, error) {
	up, err := restic.ParseRate(c.limitUpload)
	if err != nil {
		return restic.Limits{}, fmt.Errorf("--limit-upload (ARKEEP_LIMIT_UPLOAD): %w", err)
	}
	down, err := restic.ParseRate(c.limitDownload)
	if err != nil {
		return restic.Limits{}, fmt.Errorf("--limit-download (ARKEEP_LIMIT_DOWNLOAD): %w", err)
	}
	return restic.Limits{UploadKiB: up, DownloadKiB: down}, nil
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Printf("arkeep-agent %s (commit: %s, built: %s)\n", version, commit, date)
		},
	}
}

func run(ctx context.Context, cfg *config) error {
	logger, err := buildLogger(cfg.logLevel)
	if err != nil {
		return fmt.Errorf("failed to build logger: %w", err)
	}
	defer logger.Sync() //nolint:errcheck

	if cfg.sharedSecret == "" {
		logger.Warn("agent-secret not configured — gRPC connection is unauthenticated (set ARKEEP_AGENT_SECRET in production)")
	}

	logger.Info("starting arkeep agent",
		zap.String("version", version),
		zap.String("server", cfg.serverAddr),
		zap.String("state_dir", cfg.stateDir),
	)

	// Auto-detect Docker: default docker-host-root to /hostfs when not set explicitly.
	if cfg.dockerHostRoot == "" && isRunningInDocker() {
		cfg.dockerHostRoot = "/hostfs"
		logger.Info("running inside Docker: defaulting docker-host-root to /hostfs " +
			"(override with --docker-host-root or ARKEEP_DOCKER_HOST_ROOT)")
	}

	// Resolve the hostname once: it is reported at registration and passed to
	// restic as --host so snapshots stay in one group across container recreates.
	hostname, hostnameSource := resolveHostname(cfg.hostname, cfg.dockerHostRoot)
	logger.Info("agent hostname resolved",
		zap.String("hostname", hostname),
		zap.String("source", hostnameSource),
	)

	// Read the rate limits before doing anything else: an agent that cannot
	// apply the limit it was given must not saturate the link instead.
	limits, err := cfg.rateLimits()
	if err != nil {
		return err
	}

	// --- Signal handling ---
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// --- Extract embedded binaries ---
	// Idempotent: skips extraction if the file already exists with the
	// correct size. Must run before NewWrapper.
	extractor := restic.NewExtractor(cfg.stateDir)
	wrapper, err := restic.NewWrapper(extractor, logger)
	if err != nil {
		return fmt.Errorf("failed to prepare restic/rclone binaries: %w", err)
	}
	logger.Info("restic and rclone binaries ready")
	wrapper.SetDefaultLimits(limits)
	if limits != (restic.Limits{}) {
		logger.Info("default transfer rate limits set (KiB/s, 0 = none; not applied to local destinations)",
			zap.Int("upload_kib", limits.UploadKiB),
			zap.Int("download_kib", limits.DownloadKiB),
		)
	}

	// --- Docker client (optional) ---
	// Docker is best-effort: if the socket is unavailable or the daemon is
	// not running, the agent starts normally but rejects jobs that require
	// Docker volume discovery. The connection manager advertises Docker
	// capability in the Register RPC only when the ping succeeds.
	var dockerClient *docker.Client
	dockerAvailable := false

	dc, err := docker.NewClient(cfg.dockerSocket)
	if err != nil {
		logger.Warn("failed to create Docker client, Docker volume backup unavailable",
			zap.Error(err),
		)
	} else {
		if pingErr := dc.Ping(ctx); pingErr != nil {
			logger.Warn("Docker daemon unreachable, Docker volume backup unavailable",
				zap.Error(pingErr),
			)
			if err := dc.Close(); err != nil {
				logger.Warn("failed to close Docker client", zap.Error(err))
			}
		} else {
			dockerClient = dc
			dockerAvailable = true
			defer func() {
				if err := dockerClient.Close(); err != nil {
					logger.Warn("failed to close Docker client", zap.Error(err))
				}
			}()
			logger.Info("Docker daemon reachable, Docker volume backup available")
		}
	}

	// --- Hooks runner ---
	hooksRunner := hooks.NewRunner(0) // 0 = use DefaultTimeout (5 minutes)

	// --- Executor ---
	exec := executor.New(wrapper, dockerClient, hooksRunner, logger, cfg.dockerHostRoot, hostname)
	if isRunningInContainer() {
		if cfg.allowEphemeralLocal {
			logger.Warn("ARKEEP_ALLOW_EPHEMERAL_LOCAL_DESTINATION is set: local destinations that are not on a bind mount " +
				"or a volume are backed up anyway, and lost when the container is recreated")
		} else {
			exec.CheckEphemeralLocalDestinations()
		}
	}

	exec.SetRestoreTestDir(filepath.Join(cfg.stateDir, "restore-tests"))

	// --- Load mTLS credentials from state-dir (written by enrollment) ---
	// If all three files are present the agent was enrolled previously and can
	// skip the enrollment step. cfg.grpcTLSCA is only overwritten when it was
	// not set explicitly on the command line, so a user-supplied CA always wins.
	clientCertFile := filepath.Join(cfg.stateDir, "grpc-client.crt")
	clientKeyFile := filepath.Join(cfg.stateDir, "grpc-client.key")
	stateCAFile := filepath.Join(cfg.stateDir, "grpc-ca.crt")
	if fileExists(clientCertFile) && fileExists(clientKeyFile) && fileExists(stateCAFile) {
		if cfg.grpcTLSCA == "" {
			cfg.grpcTLSCA = stateCAFile
		}
	} else {
		// Reset so the connection manager knows enrollment is needed.
		clientCertFile = ""
		clientKeyFile = ""
	}

	// --- Derive server HTTP address if not set explicitly ---
	serverHTTPAddr := cfg.serverHTTPAddr
	if serverHTTPAddr == "" {
		serverHTTPAddr = deriveHTTPAddr(cfg.serverAddr)
	}

	// --- Connection manager ---
	connCfg := connection.Config{
		ServerAddr:      cfg.serverAddr,
		ServerHTTPAddr:  serverHTTPAddr,
		SharedSecret:    cfg.sharedSecret,
		StateDir:        cfg.stateDir,
		Version:         version,
		Hostname:        hostname,
		DockerAvailable: dockerAvailable,
		TLSCAFile:       cfg.grpcTLSCA,
		ClientCertFile:  clientCertFile,
		ClientKeyFile:   clientKeyFile,
		Insecure:        cfg.grpcInsecure,
	}

	// Pass dockerClient and wrapper so the connection manager can handle
	// JOB_TYPE_LIST_VOLUMES, JOB_TYPE_LIST_SNAPSHOT_FILES, and
	// JOB_TYPE_IMPORT_SNAPSHOTS requests from the server. Either may be nil.
	mgr := connection.New(connCfg, exec, dockerClient, wrapper, logger)

	// --- Start ---
	// The executor worker and connection manager run concurrently.
	// Both respect ctx cancellation for graceful shutdown.
	//
	// Shutdown sequence:
	//  1. SIGINT/SIGTERM cancels ctx
	//  2. mgr.Run returns (gRPC loops exit via ctx.Done)
	//  3. We wait up to 30 s for the executor to finish its current job
	//     (restic/rclone subprocess is killed by exec.CommandContext when ctx
	//     is cancelled, so this is usually just a few seconds)
	//  4. If the executor doesn't finish in time we log a warning and exit
	//     anyway — the server-side orphan recovery will mark the job failed.
	execDone := make(chan struct{})
	go func() {
		exec.Run(ctx, mgr, mgr)
		close(execDone)
	}()

	// mgr.Run blocks until ctx is cancelled (SIGINT/SIGTERM).
	mgr.Run(ctx)

	logger.Info("shutdown signal received, waiting for executor to finish")

	const shutdownTimeout = 30 * time.Second
	shutdownTimer := time.NewTimer(shutdownTimeout)
	defer shutdownTimer.Stop()

	select {
	case <-execDone:
		logger.Info("arkeep agent stopped cleanly")
	case <-shutdownTimer.C:
		logger.Warn("executor did not finish within shutdown timeout — exiting anyway",
			zap.Duration("timeout", shutdownTimeout),
		)
	}

	return nil
}

// defaultStateDir returns the platform-appropriate default state directory.
// On Linux/macOS: ~/.arkeep
// On Windows:     %APPDATA%\arkeep
func defaultStateDir() string {
	if dir, err := os.UserHomeDir(); err == nil {
		return dir + "/.arkeep"
	}
	return ".arkeep"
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

// isRunningInContainer reports whether the process runs in an application
// container of any runtime: Docker (isRunningInDocker), Podman
// (/run/.containerenv, "libpod" cgroups) or a Kubernetes pod ("kubepods"
// cgroups). It only decides whether local destinations are checked for
// storage lost on recreate; the /hostfs default keeps using
// isRunningInDocker, so Podman and Kubernetes agents see no other change.
// System containers (LXC, Proxmox CT), whose root filesystem persists, match
// none of these.
func isRunningInContainer() bool {
	if isRunningInDocker() {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	data, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && (bytes.Contains(data, []byte("libpod")) || bytes.Contains(data, []byte("kubepods")))
}

// isRunningInDocker reports whether the process is running inside a Docker
// container. Three checks in order:
//
//  1. /.dockerenv — created by the Docker runtime in most configurations.
//  2. /proc/self/cgroup contains "docker" or "containerd" — reliable on
//     cgroupv1 or when the container uses the host cgroup namespace.
//  3. cgroupv2 + private cgroup namespace (Docker 20.10+ default): the
//     container sees only "0::/" without any Docker markers. In this case
//     we distinguish container from host by reading /proc/1/comm: on the
//     host PID 1 is always an init system; inside a container it is the
//     container entry-point. This covers platforms like Unraid with the
//     btrfs storage driver where /.dockerenv may be absent and cgroup
//     paths carry no "docker" marker.
func isRunningInDocker() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return false
	}
	if bytes.Contains(data, []byte("docker")) || bytes.Contains(data, []byte("containerd")) {
		return true
	}
	// cgroupv2 with private cgroup namespace: single line "0::/" with no Docker marker.
	if bytes.Equal(bytes.TrimSpace(data), []byte("0::/")) {
		comm, err := os.ReadFile("/proc/1/comm")
		if err == nil {
			switch strings.TrimSpace(string(comm)) {
			case "systemd", "init", "openrc-init", "runit", "s6-svscan", "dinit":
				return false // host init process — not a container
			}
		}
		return true
	}
	return false
}

// fileExists returns true if path exists and is a regular file.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// deriveHTTPAddr constructs the HTTP base URL from a gRPC address by replacing
// the port with 8080 and prepending "http://". For example:
//
//	"arkeep.example.com:9090" → "http://arkeep.example.com:8080"
//	"localhost:9090"           → "http://localhost:8080"
func deriveHTTPAddr(grpcAddr string) string {
	host, _, err := net.SplitHostPort(grpcAddr)
	if err != nil {
		// grpcAddr has no port — use it as-is.
		return "http://" + grpcAddr + ":8080"
	}
	return "http://" + net.JoinHostPort(host, "8080")
}
