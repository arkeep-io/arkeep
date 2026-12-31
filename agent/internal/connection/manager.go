// Package connection manages the persistent gRPC connection between the agent
// and the server. It handles:
//   - Initial registration (presenting hostname/version, storing the returned agent ID)
//   - Heartbeat loop (periodic liveness signals with system metrics)
//   - StreamJobs loop (receiving job assignments and forwarding to the executor)
//   - StreamLogs (streaming job log lines to the server in real time)
//   - ReportJobStatus (notifying the server of job lifecycle transitions)
//   - Automatic reconnection with exponential backoff + jitter on any failure
//
// The Manager implements executor.LogSink and executor.StatusReporter so the
// executor can call SendLog and ReportStatus without knowing about gRPC.
//
// State persistence: after the first successful registration the server returns
// a stable agent ID (UUIDv7). This ID is written to <state-dir>/agent-state.json
// and reused on every subsequent connection so the server matches the agent to
// the existing record instead of creating a duplicate.
package connection

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	// Aliased: this file uses "status" extensively as a job-status parameter name.
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/arkeep-io/arkeep/agent/internal/docker"
	"github.com/arkeep-io/arkeep/agent/internal/executor"
	"github.com/arkeep-io/arkeep/agent/internal/metrics"
	"github.com/arkeep-io/arkeep/agent/internal/restic"
	"github.com/arkeep-io/arkeep/agent/scripts"
	"github.com/arkeep-io/arkeep/shared/enrollproof"
	proto "github.com/arkeep-io/arkeep/shared/proto"
)

const (
	backoffInitial = 1 * time.Second
	backoffMax     = 60 * time.Second
	backoffFactor  = 2.0
	// jitterFraction adds up to ±20% random jitter to each backoff interval
	// to prevent thundering herd when many agents reconnect simultaneously.
	jitterFraction = 0.2

	// heartbeatInterval is how often the agent sends liveness signals.
	// The server marks an agent offline if no heartbeat arrives within 3x this interval.
	heartbeatInterval = 30 * time.Second
)

// ErrEnrollmentNotSupported is returned by Enroll when the server responds with
// 405 Method Not Allowed, indicating that the server runs without auto-PKI: it
// serves gRPC with its own certificate (--grpc-tls-cert) or without TLS
// (--grpc-insecure), and has no client certificates to issue.
var ErrEnrollmentNotSupported = errors.New("enrollment not supported by server")

// errUnprovenAnswer is returned by Enroll when the server's answer does not
// carry a valid proof of the agent secret (ADR 0023): it comes from someone
// on the network path, from a server with another secret, or from a server
// older than the agent.
var errUnprovenAnswer = errors.New("enroll: the answer does not prove that the server knows the agent secret " +
	"(another secret, someone between the agent and the server, or a server older than the agent: upgrade the server first)")

// maxEnrollResponseBytes caps the enrollment answer: two certificates fit in
// a few KiB.
const maxEnrollResponseBytes = 64 << 10

// agentState is persisted to disk after the first successful registration.
// It allows the agent to present its stable ID on reconnect so the server
// matches it to the existing record rather than creating a duplicate.
type agentState struct {
	AgentID string `json:"agent_id"`
}

func stateFilePath(stateDir string) string {
	return filepath.Join(stateDir, "agent-state.json")
}

// loadState reads the persisted agent state from disk.
// Returns an empty agentState (AgentID == "") if the file does not exist yet.
func loadState(stateDir string) (agentState, error) {
	data, err := os.ReadFile(stateFilePath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return agentState{}, nil
		}
		return agentState{}, fmt.Errorf("connection: failed to read state file: %w", err)
	}
	var s agentState
	if err := json.Unmarshal(data, &s); err != nil {
		return agentState{}, fmt.Errorf("connection: corrupted state file: %w", err)
	}
	return s, nil
}

// saveState writes the agent state to disk atomically via temp file + rename.
func saveState(stateDir string, s agentState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("connection: failed to marshal state: %w", err)
	}
	if err := os.MkdirAll(stateDir, 0750); err != nil {
		return fmt.Errorf("connection: failed to create state dir: %w", err)
	}
	tmp, err := os.CreateTemp(stateDir, "agent-state.*.tmp")
	if err != nil {
		return fmt.Errorf("connection: failed to create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpPath) // best-effort cleanup on failure
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("connection: failed to write state: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("connection: failed to close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, stateFilePath(stateDir)); err != nil {
		return fmt.Errorf("connection: failed to rename state file: %w", err)
	}
	ok = true
	return nil
}

// Config holds all parameters needed to connect to the server.
type Config struct {
	// ServerAddr is the gRPC server address (e.g. "arkeep.example.com:9090").
	ServerAddr string
	// SharedSecret is the shared secret sent in gRPC metadata for authentication.
	// Must match the ARKEEP_AGENT_SECRET configured on the server.
	// If empty, no authentication header is sent (server must also have it empty).
	SharedSecret string
	// StateDir is the directory where agent-state.json is persisted.
	StateDir string
	// Version is the agent binary version, sent during registration.
	Version string
	// Hostname is reported to the server at registration. Resolved once at
	// startup (see cmd/agent/hostname.go) so a Dockerized agent reports the
	// host's name rather than its container ID.
	Hostname        string
	DockerAvailable bool
	// TLSCAFile is the path to a PEM-encoded CA certificate used to verify the
	// server's TLS certificate. Required when the server uses a self-signed cert.
	// Leave empty to use the system certificate pool (e.g. Let's Encrypt certs).
	TLSCAFile string
	// ClientCertFile and ClientKeyFile are the PEM paths for the agent's client
	// certificate, issued by the server during enrollment. When both are set,
	// the connection uses mTLS (mutual TLS) instead of one-way TLS.
	ClientCertFile string
	ClientKeyFile  string
	// ServerHTTPAddr is the base URL of the server's HTTP API (e.g.
	// "http://arkeep.example.com:8080"). Used only for the enrollment request.
	// After enrollment the client certs are cached in StateDir and this address
	// is no longer needed.
	ServerHTTPAddr string
	// Insecure disables TLS entirely. For development only — never use in production.
	Insecure bool
}

// Manager maintains the persistent gRPC connection to the server.
// It implements executor.LogSink and executor.StatusReporter so the executor
// can forward log lines and status changes without knowing about gRPC.
type Manager struct {
	cfg     Config
	exec    *executor.Executor
	docker  *docker.Client  // may be nil if Docker is unavailable on this host
	wrapper *restic.Wrapper // may be nil if restic is unavailable on this host
	logger  *zap.Logger

	// mu protects client and logStreams — both are replaced on every reconnect.
	mu         sync.RWMutex
	client     proto.AgentServiceClient
	logStreams map[string]proto.AgentService_StreamLogsClient
	// agentID is the stable ID returned by the server after registration.
	// Stored here so SendLog and ReportStatus can include it in RPCs.
	agentID    string
	sessionCtx context.Context // authenticated context for out-of-band RPCs

	// enrollUnsupported is set once the server answers enrollment with 405
	// (no auto-PKI): retrying could never succeed. Only the Run goroutine uses it.
	enrollUnsupported bool
}

// New creates a Manager. Call Run to start the connection loop.
// dockerClient may be nil — if it is, LIST_VOLUMES requests are answered
// with an error instead of crashing.
// wrapper may be nil — if it is, LIST_SNAPSHOT_FILES and IMPORT_SNAPSHOTS
// requests are answered with an error instead of crashing.
func New(cfg Config, exec *executor.Executor, dockerClient *docker.Client, wrapper *restic.Wrapper, logger *zap.Logger) *Manager {
	return &Manager{
		cfg:        cfg,
		exec:       exec,
		docker:     dockerClient,
		wrapper:    wrapper,
		logger:     logger.Named("connection"),
		logStreams: make(map[string]proto.AgentService_StreamLogsClient),
	}
}

// Enroll calls the server's enrollment endpoint over HTTP with a CSR for a key
// it generates, obtains a CA certificate and the signed client certificate,
// and writes them and the key to StateDir.
// On success it updates m.cfg so subsequent calls to buildTransportCredentials
// use the new mTLS credentials.
//
// The agent secret never travels: the request carries a proof of it, and the
// answer, a certificate or a 405, is accepted only with the server's proof
// (ADR 0023). Plain HTTP is therefore safe for enrollment, and a server older
// than the agent is refused: upgrade the server first.
//
// Run calls Enroll (through ensureEnrolled) while ClientCertFile does not exist yet.
func (m *Manager) Enroll(ctx context.Context) error {
	if m.cfg.ServerHTTPAddr == "" {
		return fmt.Errorf("enrollment required but --server-http-addr is not set")
	}

	keyPEM, csrPEM, err := newEnrollmentKey()
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}
	csr := string(csrPEM)
	body, err := json.Marshal(map[string]string{"csr": csr, "proof": enrollproof.Request(m.cfg.SharedSecret, csr)})
	if err != nil {
		return fmt.Errorf("enroll: failed to marshal request: %w", err)
	}

	url := m.cfg.ServerHTTPAddr + "/api/v1/agents/enroll"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("enroll: failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("enroll: HTTP request failed: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	switch resp.StatusCode {
	case http.StatusOK, http.StatusMethodNotAllowed:
	case http.StatusForbidden:
		return errors.New("enroll: the server refused the agent secret")
	default:
		return fmt.Errorf("enroll: server returned %s", resp.Status)
	}

	var result struct {
		CACert     string `json:"ca_cert"`
		ClientCert string `json:"client_cert"`
		Proof      string `json:"proof"`
	}
	// A body that does not decode leaves the proof empty, which is refused.
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxEnrollResponseBytes)).Decode(&result)

	if resp.StatusCode == http.StatusMethodNotAllowed {
		if !enrollproof.Equal(enrollproof.Unsupported(m.cfg.SharedSecret, csr), result.Proof) {
			return errUnprovenAnswer
		}
		return ErrEnrollmentNotSupported
	}
	if !enrollproof.Equal(enrollproof.Response(m.cfg.SharedSecret, csr, result.CACert, result.ClientCert), result.Proof) {
		return errUnprovenAnswer
	}
	if _, err := tls.X509KeyPair([]byte(result.ClientCert), keyPEM); err != nil {
		return fmt.Errorf("enroll: the issued certificate does not match the key: %w", err)
	}

	if err := os.MkdirAll(m.cfg.StateDir, 0750); err != nil {
		return fmt.Errorf("enroll: failed to create state dir: %w", err)
	}

	caFile := filepath.Join(m.cfg.StateDir, "grpc-ca.crt")
	certFile := filepath.Join(m.cfg.StateDir, "grpc-client.crt")
	keyFile := filepath.Join(m.cfg.StateDir, "grpc-client.key")

	if err := os.WriteFile(caFile, []byte(result.CACert), 0600); err != nil {
		return fmt.Errorf("enroll: failed to write CA cert: %w", err)
	}
	if err := os.WriteFile(certFile, []byte(result.ClientCert), 0600); err != nil {
		return fmt.Errorf("enroll: failed to write client cert: %w", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0600); err != nil {
		return fmt.Errorf("enroll: failed to write client key: %w", err)
	}

	m.cfg.TLSCAFile = caFile
	m.cfg.ClientCertFile = certFile
	m.cfg.ClientKeyFile = keyFile

	m.logger.Info("enrollment successful — mTLS credentials stored",
		zap.String("ca_cert", caFile),
		zap.String("client_cert", certFile),
	)
	return nil
}

// Run starts the connection loop. It connects to the server, registers, and
// begins the heartbeat and job stream loops. On any error it reconnects with
// exponential backoff. Blocks until ctx is cancelled.
func (m *Manager) Run(ctx context.Context) {
	backoff := backoffInitial

	for {
		if ctx.Err() != nil {
			m.logger.Info("connection manager stopped")
			return
		}

		m.ensureEnrolled(ctx)

		m.logger.Info("connecting to server", zap.String("addr", m.cfg.ServerAddr))

		if err := m.connect(ctx); err != nil {
			m.logger.Warn("connection failed, retrying",
				zap.Error(err),
				zap.Duration("backoff", backoff),
			)
			select {
			case <-ctx.Done():
				return
			case <-time.After(jitter(backoff)):
			}
			backoff = nextBackoff(backoff)
			continue
		}

		// Successful session — reset backoff for the next reconnect.
		backoff = backoffInitial
	}
}

// ensureEnrolled enrolls the agent when it has no client certificate yet and
// does not run in insecure mode. Run calls it before every connection attempt,
// so an enrollment that failed because the server was not reachable yet is
// retried with the reconnect backoff instead of leaving the agent without a
// certificate until it restarts. The enrollment request goes over HTTP and
// therefore does not require a pre-existing TLS certificate.
func (m *Manager) ensureEnrolled(ctx context.Context) {
	if m.cfg.Insecure || m.cfg.ClientCertFile != "" || m.enrollUnsupported {
		return
	}
	m.logger.Info("no client certificate found — attempting enrollment",
		zap.String("http_addr", m.cfg.ServerHTTPAddr),
	)
	err := m.Enroll(ctx)
	switch {
	case err == nil:
	case errors.Is(err, ErrEnrollmentNotSupported):
		// 405 means the server runs without auto-PKI (issue #344): it has its
		// own certificate or TLS disabled. Not a configuration error, and the
		// agent cannot tell the two apart, so the hint must not push it to
		// insecure, which would drop TLS against a server that serves it.
		m.enrollUnsupported = true
		m.logger.Info("server does not use auto-PKI — connecting without client certificate",
			zap.String("hint", "expected when the server uses its own TLS certificate or has TLS disabled; the agent authenticates with --agent-secret. Set ARKEEP_GRPC_INSECURE=true only if the server runs with --grpc-insecure"),
		)
	default:
		// Connect without mTLS anyway: the server may still accept the
		// connection in dev mode (agentSecret == ""). If mTLS is enforced the
		// handshake fails and the next attempt enrolls again.
		m.logger.Error("enrollment failed — check --server-http-addr and --agent-secret; retrying",
			zap.Error(err),
		)
	}
}

// grpcServerName is the fixed TLS ServerName used by the auto-generated PKI.
// It must match the SAN in the server certificate generated by EnsureCerts.
// Agents always set ServerName to this value so TLS verification succeeds
// regardless of the server's actual hostname or IP address.
const grpcServerName = "arkeep-grpc"

// buildTransportCredentials returns the appropriate gRPC transport credentials
// based on the agent configuration:
//   - Insecure=true                     → plaintext (dev/all-in-one only)
//   - ClientCertFile + ClientKeyFile set → mTLS with auto-PKI CA
//   - TLSCAFile set (no client cert)    → one-way TLS with custom CA
//   - default                           → TLS using the system cert pool
func (m *Manager) buildTransportCredentials() (credentials.TransportCredentials, error) {
	if m.cfg.Insecure {
		m.logger.Warn("gRPC transport is unencrypted (--grpc-insecure) — do not use in production")
		return insecure.NewCredentials(), nil
	}

	// mTLS: client certificate available → use it together with the CA cert.
	if m.cfg.ClientCertFile != "" && m.cfg.ClientKeyFile != "" {
		clientCert, err := tls.LoadX509KeyPair(m.cfg.ClientCertFile, m.cfg.ClientKeyFile)
		if err != nil {
			return nil, fmt.Errorf("failed to load client certificate: %w", err)
		}
		tlsCfg := &tls.Config{
			Certificates: []tls.Certificate{clientCert},
			ServerName:   grpcServerName,
			MinVersion:   tls.VersionTLS12,
		}
		if m.cfg.TLSCAFile != "" {
			caPEM, err := os.ReadFile(m.cfg.TLSCAFile)
			if err != nil {
				return nil, fmt.Errorf("failed to read CA certificate %q: %w", m.cfg.TLSCAFile, err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caPEM) {
				return nil, fmt.Errorf("failed to parse CA certificate %q", m.cfg.TLSCAFile)
			}
			tlsCfg.RootCAs = pool
		}
		return credentials.NewTLS(tlsCfg), nil
	}

	if m.cfg.TLSCAFile != "" {
		creds, err := credentials.NewClientTLSFromFile(m.cfg.TLSCAFile, "")
		if err != nil {
			return nil, fmt.Errorf("failed to load CA certificate %q: %w", m.cfg.TLSCAFile, err)
		}
		return creds, nil
	}

	// Default: system certificate pool. Works with Let's Encrypt and any
	// publicly trusted CA. ServerName is derived from the host in ServerAddr.
	return credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12}), nil
}

// connect establishes one gRPC session: dial → register → run loops.
// Returns when the session ends (error or context cancellation).
func (m *Manager) connect(ctx context.Context) error {
	transportCreds, err := m.buildTransportCredentials()
	if err != nil {
		return fmt.Errorf("failed to build transport credentials: %w", err)
	}

	const maxMsgSize = 16 * 1024 * 1024 // 16 MB — matches server config

	conn, err := grpc.NewClient(
		m.cfg.ServerAddr,
		grpc.WithTransportCredentials(transportCreds),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMsgSize),
			grpc.MaxCallSendMsgSize(maxMsgSize),
		),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return fmt.Errorf("dial failed: %w", err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			m.logger.Warn("failed to close gRPC connection", zap.Error(err))
		}
	}()

	// Attach the shared secret to every outgoing RPC via metadata.
	// This is equivalent to an HTTP Authorization header — the server's
	// auth interceptor validates it on every call.
	ctx = metadata.NewOutgoingContext(ctx, metadata.Pairs("agent-secret", m.cfg.SharedSecret))

	// Store the authenticated context so out-of-band RPCs (openLogStream,
	// ReportStatus) can include the metadata without receiving ctx as a parameter.
	m.mu.Lock()
	m.sessionCtx = ctx
	m.mu.Unlock()

	client := proto.NewAgentServiceClient(conn)
	m.mu.Lock()
	m.client = client
	m.mu.Unlock()

	// --- Register ---
	agentID, agentName, err := m.register(ctx, client)
	if err != nil {
		return fmt.Errorf("registration failed: %w", err)
	}

	m.mu.Lock()
	m.agentID = agentID
	m.mu.Unlock()

	m.logger.Info("registered with server",
		zap.String("agent_id", agentID),
		zap.String("agent_name", agentName),
	)

	// --- Run heartbeat + job stream concurrently ---
	// Both loops run until one fails, then the entire session is torn down
	// and the outer Run loop reconnects.
	errCh := make(chan error, 2)
	go func() { errCh <- m.heartbeatLoop(ctx, client, agentID) }()
	go func() { errCh <- m.jobStreamLoop(ctx, client, agentID) }()

	err = <-errCh
	if ctx.Err() != nil {
		// Context cancelled (graceful shutdown) — not a real error.
		return nil
	}
	return err
}

// register calls the Register RPC, persists the returned agent ID, and
// returns the ID and display name.
func (m *Manager) register(ctx context.Context, client proto.AgentServiceClient) (string, string, error) {
	state, err := loadState(m.cfg.StateDir)
	if err != nil {
		m.logger.Warn("failed to load agent state, will re-register", zap.Error(err))
	}

	hostname := m.cfg.Hostname
	if hostname == "" {
		if hostname, err = os.Hostname(); err != nil {
			hostname = "unknown"
		}
	}

	// AgentCapabilities reflect what is available on this host. restic and
	// rclone are embedded in the agent, so only Docker varies. Repair tells
	// the server that this agent handles JOB_TYPE_REPAIR (ADR 0026): the
	// embedded restic, pinned at build time, has the repair commands.
	// RepositoryRetention tells it that this agent runs the repository-wide
	// retention pass and handles JOB_TYPE_FORGET_PREVIEW (issue #559).
	// RestoreTest tells it that this agent handles JOB_TYPE_RESTORE_TEST
	// (ADR 0033).
	caps := &proto.AgentCapabilities{
		Docker:              m.cfg.DockerAvailable,
		Repair:              true,
		RepositoryRetention: true,
		RestoreTest:         true,
	}

	resp, err := client.Register(ctx, &proto.RegisterRequest{
		Hostname:      hostname,
		Version:       m.cfg.Version,
		Os:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		Capabilities:  caps,
		AgentId:       state.AgentID, // empty on first run; server uses it as primary dedup key
		ResticVersion: scripts.ResticVersion,
		RcloneVersion: scripts.RcloneVersion,
	})
	if err != nil {
		return "", "", fmt.Errorf("register RPC failed: %w", err)
	}

	// Persist the agent ID returned by the server (only changes on first run).
	if resp.AgentId != state.AgentID {
		if err := saveState(m.cfg.StateDir, agentState{AgentID: resp.AgentId}); err != nil {
			// Non-fatal on this run, but the next restart will register as a
			// new agent (no persisted ID to send). Fix the state dir permissions
			// if this warning appears repeatedly.
			m.logger.Warn("failed to persist agent state", zap.Error(err))
		}
	}

	return resp.AgentId, resp.AgentName, nil
}

// heartbeatLoop sends periodic Heartbeat RPCs until ctx is cancelled or an
// error occurs. System metrics are collected on each tick and included in the
// request so the server can display resource utilization in the GUI.
func (m *Manager) heartbeatLoop(ctx context.Context, client proto.AgentServiceClient, agentID string) error {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_, err := client.Heartbeat(ctx, &proto.HeartbeatRequest{
				AgentId: agentID,
				Metrics: metrics.Collect(),
			})
			if err != nil {
				return fmt.Errorf("heartbeat failed: %w", err)
			}
			m.logger.Debug("heartbeat sent", zap.String("agent_id", agentID))
		}
	}
}

// jobStreamLoop opens the StreamJobs server-streaming RPC and processes
// incoming job assignments until the stream closes or ctx is cancelled.
func (m *Manager) jobStreamLoop(ctx context.Context, client proto.AgentServiceClient, agentID string) error {
	stream, err := client.StreamJobs(ctx, &proto.StreamJobsRequest{AgentId: agentID})
	if err != nil {
		return fmt.Errorf("StreamJobs open failed: %w", err)
	}

	m.logger.Info("job stream open", zap.String("agent_id", agentID))

	for {
		assignment, err := stream.Recv()
		if err != nil {
			return fmt.Errorf("StreamJobs recv: %w", err)
		}

		// LIST_VOLUMES is a synthetic request that does not go through the
		// executor — it is handled inline and the result is sent back immediately
		// via the ReportVolumeList RPC.
		if assignment.Type == proto.JobType_JOB_TYPE_LIST_VOLUMES {
			go m.handleVolumeListRequest(assignment.JobId, agentID)
			continue
		}

		// LIST_SNAPSHOT_FILES is a synthetic request that runs restic ls and
		// returns the file tree via ReportSnapshotBrowse, without creating a job.
		if assignment.Type == proto.JobType_JOB_TYPE_LIST_SNAPSHOT_FILES {
			go m.handleSnapshotBrowseRequest(assignment.JobId, agentID, assignment.Payload)
			continue
		}

		// DOWNLOAD_SNAPSHOT_FILE is a synthetic request that runs restic dump and
		// streams the output via UploadSnapshotDownload, without creating a job.
		if assignment.Type == proto.JobType_JOB_TYPE_DOWNLOAD_SNAPSHOT_FILE {
			go m.handleSnapshotDownloadRequest(assignment.JobId, agentID, assignment.Payload)
			continue
		}

		// IMPORT_SNAPSHOTS is a synthetic request that runs restic snapshots and
		// returns all snapshot metadata via ReportSnapshotImport, without creating a job.
		if assignment.Type == proto.JobType_JOB_TYPE_IMPORT_SNAPSHOTS {
			go m.handleSnapshotImportRequest(assignment.JobId, agentID, assignment.Payload)
			continue
		}

		// FORGET_PREVIEW is a synthetic request that runs restic forget
		// --dry-run and returns what the repository-wide retention pass would
		// remove via ReportForgetPreview, without creating a job.
		if assignment.Type == proto.JobType_JOB_TYPE_FORGET_PREVIEW {
			go m.handleForgetPreviewRequest(assignment.JobId, agentID, assignment.Payload)
			continue
		}

		// CANCEL tells the executor to abort the running or queued job.
		if assignment.Type == proto.JobType_JOB_TYPE_CANCEL {
			m.exec.Cancel(assignment.JobId)
			continue
		}

		job, err := m.protoToJob(assignment)
		if err != nil {
			m.logger.Error("failed to parse job assignment",
				zap.String("job_id", assignment.JobId),
				zap.Error(err),
			)
			// Close the job on the server: left pending, it would keep holding
			// its destinations' busy gate and block every later backup (#283).
			if assignment.JobId != "" {
				m.ReportStatus(assignment.JobId, "failed", err.Error())
			}
			continue
		}

		if err := m.exec.Enqueue(job); err != nil {
			m.logger.Error("failed to enqueue job",
				zap.String("job_id", assignment.JobId),
				zap.Error(err),
			)
			// Close the job on the server: left pending, it would hold its
			// destinations until the queue timeout and never run.
			m.ReportStatus(assignment.JobId, "failed", err.Error())
		}
	}
}

// handleVolumeListRequest executes a Docker volume listing and reports the
// result back to the server via the ReportVolumeList RPC. Runs in its own
// goroutine so it does not block the job stream loop.
func (m *Manager) handleVolumeListRequest(correlationID, agentID string) {
	m.mu.RLock()
	client := m.client
	ctx := m.sessionCtx
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("handleVolumeListRequest: no active client, cannot respond",
			zap.String("correlation_id", correlationID),
		)
		return
	}

	report := &proto.VolumeListReport{
		AgentId:       agentID,
		CorrelationId: correlationID,
	}

	if m.docker == nil {
		report.Error = "Docker is unavailable on this agent"
	} else {
		volumes, err := m.docker.ListVolumes(ctx, "")
		if err != nil {
			report.Error = err.Error()
		} else {
			report.Volumes = make([]*proto.VolumeInfo, len(volumes))
			for i, v := range volumes {
				report.Volumes[i] = &proto.VolumeInfo{
					Name:       v.Name,
					Mountpoint: v.Mountpoint,
					Driver:     v.Driver,
				}
			}
		}
	}

	if _, err := client.ReportVolumeList(ctx, report); err != nil {
		m.logger.Warn("handleVolumeListRequest: ReportVolumeList RPC failed",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
	}
}

// snapshotAccess is the part of the snapshot browse and download payloads
// that tells the agent how to open the repository holding the snapshot.
type snapshotAccess struct {
	ResticSnapshotID string `json:"restic_snapshot_id"`
	RepoPassword     string `json:"repo_password"`
	Destination      struct {
		Type    string            `json:"type"`
		RepoURL string            `json:"repo_url"`
		Env     map[string]string `json:"env"`
	} `json:"destination"`
}

// resticDestination builds the restic destination for a snapshot access,
// translating a local repository path to where the host filesystem is mounted.
func (m *Manager) resticDestination(a snapshotAccess) restic.Destination {
	repoURL := a.Destination.RepoURL
	if restic.DestinationType(a.Destination.Type) == restic.DestLocal {
		repoURL = m.exec.TranslateLocalPath(repoURL)
	}
	return restic.Destination{
		Type:     restic.DestinationType(a.Destination.Type),
		RepoURL:  repoURL,
		Password: a.RepoPassword,
		Env:      a.Destination.Env,
	}
}

// snapshotBrowsePayload is the JSON body sent by the server inside a
// JOB_TYPE_LIST_SNAPSHOT_FILES JobAssignment.
type snapshotBrowsePayload struct {
	snapshotAccess
	// Path is the directory whose direct children should be listed. Empty means
	// the snapshot root. The GUI sends one path per directory it expands.
	Path string `json:"path"`
}

// handleSnapshotBrowseRequest runs restic ls for the requested snapshot and
// reports the file entries back to the server via ReportSnapshotBrowse.
// Runs in its own goroutine so it does not block the job stream loop.
func (m *Manager) handleSnapshotBrowseRequest(correlationID, agentID string, payload []byte) {
	m.mu.RLock()
	client := m.client
	ctx := m.sessionCtx
	m.mu.RUnlock()

	report := &proto.SnapshotBrowseReport{
		AgentId:       agentID,
		CorrelationId: correlationID,
	}

	if client == nil {
		report.Error = "no active gRPC client"
		return
	}

	if m.wrapper == nil {
		report.Error = "restic is unavailable on this agent"
		if _, err := client.ReportSnapshotBrowse(ctx, report); err != nil {
			m.logger.Warn("handleSnapshotBrowseRequest: ReportSnapshotBrowse RPC failed",
				zap.String("correlation_id", correlationID),
				zap.Error(err),
			)
		}
		return
	}

	var p snapshotBrowsePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		report.Error = fmt.Sprintf("failed to parse browse payload: %v", err)
		_, _ = client.ReportSnapshotBrowse(ctx, report)
		return
	}

	entries, err := m.wrapper.Ls(ctx, m.resticDestination(p.snapshotAccess), p.ResticSnapshotID, p.Path)
	if err != nil {
		report.Error = err.Error()
	} else {
		report.Entries = make([]*proto.SnapshotFileEntry, len(entries))
		for i, e := range entries {
			report.Entries[i] = &proto.SnapshotFileEntry{
				Path:  e.Path,
				Type:  e.Type,
				Size:  e.Size,
				Mtime: e.Mtime,
			}
		}
	}

	if _, err := client.ReportSnapshotBrowse(ctx, report); err != nil {
		m.logger.Warn("handleSnapshotBrowseRequest: ReportSnapshotBrowse RPC failed",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
	}
}

// snapshotDownloadPayload is the JSON body sent by the server inside a
// JOB_TYPE_DOWNLOAD_SNAPSHOT_FILE JobAssignment.
type snapshotDownloadPayload struct {
	snapshotAccess
	// Path is the file or directory to download.
	Path string `json:"path"`
	// Archive is set for a directory, which is downloaded as a ZIP archive.
	Archive bool `json:"archive"`
}

// downloadChunkSize bounds each UploadSnapshotDownload message, far below the
// 16 MB gRPC message limit.
const downloadChunkSize = 256 * 1024

// handleSnapshotDownloadRequest runs restic dump for the requested path and
// streams its output to the server over UploadSnapshotDownload. Runs in its own
// goroutine so it does not block the job stream loop. When the server closes
// the stream (the browser went away) the next send fails, restic's stdout
// breaks, and the dump stops.
func (m *Manager) handleSnapshotDownloadRequest(correlationID, agentID string, payload []byte) {
	m.mu.RLock()
	client := m.client
	ctx := m.sessionCtx
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("handleSnapshotDownloadRequest: no active gRPC client",
			zap.String("correlation_id", correlationID))
		return
	}

	stream, err := client.UploadSnapshotDownload(ctx)
	if err == nil {
		err = stream.Send(&proto.SnapshotDownloadChunk{AgentId: agentID, CorrelationId: correlationID})
	}
	if err != nil {
		m.logger.Warn("handleSnapshotDownloadRequest: opening UploadSnapshotDownload failed",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
		return
	}

	if err := m.dumpSnapshot(ctx, payload, stream.Send); err != nil {
		if sendErr := stream.Send(&proto.SnapshotDownloadChunk{Error: err.Error()}); sendErr != nil {
			m.logger.Warn("handleSnapshotDownloadRequest: dump failed and could not be reported",
				zap.String("correlation_id", correlationID),
				zap.Error(err),
			)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		m.logger.Debug("handleSnapshotDownloadRequest: stream closed by server",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
	}
}

// dumpSnapshot runs the dump described by payload, sending its output as data
// chunks through send.
func (m *Manager) dumpSnapshot(ctx context.Context, payload []byte, send func(*proto.SnapshotDownloadChunk) error) error {
	if m.wrapper == nil {
		return errors.New("restic is unavailable on this agent")
	}
	var p snapshotDownloadPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("failed to parse download payload: %w", err)
	}

	out := bufio.NewWriterSize(chunkWriter(send), downloadChunkSize)
	if err := m.wrapper.Dump(ctx, m.resticDestination(p.snapshotAccess), p.ResticSnapshotID, p.Path, p.Archive, out); err != nil {
		return err
	}
	return out.Flush()
}

// chunkWriter sends everything written to it as SnapshotDownloadChunk data,
// at most downloadChunkSize bytes per message.
type chunkWriter func(*proto.SnapshotDownloadChunk) error

func (send chunkWriter) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), downloadChunkSize)
		if err := send(&proto.SnapshotDownloadChunk{Data: p[:n]}); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// snapshotImportPayload is the JSON body sent by the server inside a
// JOB_TYPE_IMPORT_SNAPSHOTS JobAssignment.
type snapshotImportPayload struct {
	Type         string            `json:"type"`
	RepoURL      string            `json:"repo_url"`
	RepoPassword string            `json:"repo_password"`
	Env          map[string]string `json:"env"`
}

// destination builds the restic destination the payload describes. The
// password comes from RepoPassword, never from Env: the wrapper drops every
// Env key that is not a backend variable on its allowlist, RESTIC_PASSWORD
// included.
func (p snapshotImportPayload) destination(repoURL string) restic.Destination {
	return restic.Destination{
		Type:     restic.DestinationType(p.Type),
		RepoURL:  repoURL,
		Password: p.RepoPassword,
		Env:      p.Env,
	}
}

// handleSnapshotImportRequest runs restic snapshots for the given destination
// and reports all snapshot metadata back to the server via ReportSnapshotImport.
// Runs in its own goroutine so it does not block the job stream loop.
func (m *Manager) handleSnapshotImportRequest(correlationID, agentID string, payload []byte) {
	m.mu.RLock()
	client := m.client
	ctx := m.sessionCtx
	m.mu.RUnlock()

	report := &proto.SnapshotImportReport{
		AgentId:       agentID,
		CorrelationId: correlationID,
	}

	if client == nil {
		report.Error = "no active gRPC client"
		return
	}

	if m.wrapper == nil {
		report.Error = "restic is unavailable on this agent"
		if _, err := client.ReportSnapshotImport(ctx, report); err != nil {
			m.logger.Warn("handleSnapshotImportRequest: ReportSnapshotImport RPC failed",
				zap.String("correlation_id", correlationID),
				zap.Error(err),
			)
		}
		return
	}

	var p snapshotImportPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		report.Error = fmt.Sprintf("failed to parse import payload: %v", err)
		_, _ = client.ReportSnapshotImport(ctx, report)
		return
	}

	repoURL := p.RepoURL
	if restic.DestinationType(p.Type) == restic.DestLocal {
		repoURL = m.exec.TranslateLocalPath(repoURL)
	}

	dest := p.destination(repoURL)

	// An admin is waiting on this answer and the server stops waiting after a
	// few minutes: fail at the first retried request (unreachable server,
	// refused connection) rather than let restic retry for many minutes.
	snapshots, err := m.wrapper.SnapshotsFailFast(ctx, dest)
	if err != nil {
		report.Error = err.Error()
	} else {
		report.Snapshots = make([]*proto.ImportedSnapshotInfo, len(snapshots))
		for i, s := range snapshots {
			report.Snapshots[i] = &proto.ImportedSnapshotInfo{
				ResticSnapshotId: s.ID,
				SnapshotTime:     s.Time,
				Paths:            s.Paths,
				Tags:             s.Tags,
				Hostname:         s.Hostname,
				SizeBytes:        s.Summary.DataAddedPacked,
				FileCount:        s.Summary.TotalFilesProcessed,
				Summary:          summaryProto(&s.Summary),
			}
		}
		// Capture the repo's real size so imported destinations show accurate
		// usage immediately. Non-fatal — a stats failure just leaves it at 0.
		if stats, statsErr := m.wrapper.Stats(ctx, dest); statsErr != nil {
			m.logger.Warn("handleSnapshotImportRequest: could not read repository size",
				zap.String("correlation_id", correlationID),
				zap.Error(statsErr),
			)
		} else {
			report.RepoSizeBytes = restic.ClampInt64(stats.TotalSize)
		}
	}

	if _, err := client.ReportSnapshotImport(ctx, report); err != nil {
		m.logger.Warn("handleSnapshotImportRequest: ReportSnapshotImport RPC failed",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
	}
}

// SendLog implements executor.LogSink. It writes a log entry to the open
// StreamLogs stream for the given job. If no stream is open the line is
// dropped with a warning — this should not happen in normal operation because
// ReportStatus("running") opens the stream before the executor calls SendLog.
func (m *Manager) SendLog(jobID, level, message string) {
	m.mu.RLock()
	stream, ok := m.logStreams[jobID]
	agentID := m.agentID
	m.mu.RUnlock()

	if !ok {
		m.logger.Warn("SendLog: no open log stream for job, dropping line",
			zap.String("job_id", jobID),
		)
		return
	}

	err := stream.Send(&proto.LogEntry{
		JobId:     jobID,
		AgentId:   agentID,
		Level:     levelToProto(level),
		Message:   message,
		Timestamp: timestamppb.Now(),
	})
	if err != nil {
		m.logger.Warn("SendLog: failed to send log entry",
			zap.String("job_id", jobID),
			zap.Error(err),
		)
	}
}

// openLogStream opens a StreamLogs client stream for the given job and
// registers it in logStreams. Called by ReportStatus when status == "running".
func (m *Manager) openLogStream(jobID string) {
	m.mu.RLock()
	client := m.client
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("openLogStream: no active client", zap.String("job_id", jobID))
		return
	}

	// Use a background context so the log stream is not tied to any per-job
	// deadline — it must stay open until we explicitly close it.
	stream, err := client.StreamLogs(m.sessionCtx)
	if err != nil {
		m.logger.Warn("openLogStream: failed to open stream",
			zap.String("job_id", jobID),
			zap.Error(err),
		)
		return
	}

	m.mu.Lock()
	m.logStreams[jobID] = stream
	m.mu.Unlock()
}

// closeLogStream closes and removes the StreamLogs stream for the given job.
// Called by ReportStatus when status == "success" or "failed".
func (m *Manager) closeLogStream(jobID string) {
	m.mu.Lock()
	stream, ok := m.logStreams[jobID]
	delete(m.logStreams, jobID)
	m.mu.Unlock()

	if !ok {
		return
	}

	if _, err := stream.CloseAndRecv(); err != nil {
		m.logger.Warn("closeLogStream: error closing stream",
			zap.String("job_id", jobID),
			zap.Error(err),
		)
	}
}

// ReportStatus implements executor.StatusReporter. It calls ReportJobStatus
// via gRPC and manages the log stream lifecycle:
//   - "running"          → opens the log stream before reporting
//   - "succeeded"/"failed" → reports status then closes the log stream
func (m *Manager) ReportStatus(jobID, status, message string) {
	if status == "running" {
		m.openLogStream(jobID)
	}

	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client != nil {
		_, err := client.ReportJobStatus(m.sessionCtx, &proto.JobStatusReport{
			JobId:     jobID,
			AgentId:   agentID,
			Status:    statusToProto(status),
			Message:   message,
			Timestamp: timestamppb.Now(),
		})
		if err != nil {
			m.logger.Warn("ReportStatus: RPC failed",
				zap.String("job_id", jobID),
				zap.String("status", status),
				zap.Error(err),
			)
		}
	} else {
		m.logger.Warn("ReportStatus: no active client, status lost",
			zap.String("job_id", jobID),
			zap.String("status", status),
		)
	}

	if status == "succeeded" || status == "failed" || status == "cancelled" {
		m.closeLogStream(jobID)
	}
}

// ReportDestinationResult implements executor.StatusReporter. It calls
// ReportDestinationStatus via gRPC to persist the per-destination outcome
// (snapshot ID, size, status, started_at) after each destination backup completes or fails.
func (m *Manager) ReportDestinationResult(jobID, destinationID, status, snapshotID string, startedAt time.Time, summary *restic.SnapshotSummary, repoSizeBytes int64, errMsg string) {
	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("ReportDestinationResult: no active client, result lost",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("status", status),
		)
		return
	}

	_, err := client.ReportDestinationStatus(m.sessionCtx, &proto.DestinationStatusReport{
		JobId:         jobID,
		AgentId:       agentID,
		DestinationId: destinationID,
		Status:        status,
		SnapshotId:    snapshotID,
		SizeBytes:     addedBytes(summary),
		RepoSizeBytes: repoSizeBytes,
		Error:         errMsg,
		StartedAt:     timestamppb.New(startedAt),
		Summary:       summaryProto(summary),
	})
	if err != nil {
		m.logger.Warn("ReportDestinationResult: RPC failed",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("status", status),
			zap.Error(err),
		)
	}
}

// ReportCommandSourceResult implements executor.StatusReporter. It reports
// the outcome of one command source's own restic invocation for one
// destination — the same RPC as ReportDestinationResult, distinguished by a
// non-empty CommandSourceName so the server routes it to
// job_destination_commands instead of overwriting the destination's regular
// job_destinations row. RepoSizeBytes is left at 0: the destination's
// post-prune repository size is still reported once, by
// ReportSnapshotReconcile.
func (m *Manager) ReportCommandSourceResult(jobID, destinationID, sourceName, status, snapshotID string, startedAt time.Time, summary *restic.SnapshotSummary, errMsg string) {
	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("ReportCommandSourceResult: no active client, result lost",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("command_source_name", sourceName),
			zap.String("status", status),
		)
		return
	}

	_, err := client.ReportDestinationStatus(m.sessionCtx, &proto.DestinationStatusReport{
		JobId:             jobID,
		AgentId:           agentID,
		DestinationId:     destinationID,
		Status:            status,
		SnapshotId:        snapshotID,
		SizeBytes:         addedBytes(summary),
		Error:             errMsg,
		StartedAt:         timestamppb.New(startedAt),
		CommandSourceName: sourceName,
		Summary:           summaryProto(summary),
	})
	if err != nil {
		m.logger.Warn("ReportCommandSourceResult: RPC failed",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("command_source_name", sourceName),
			zap.String("status", status),
			zap.Error(err),
		)
	}
}

// ReportRestoreTestResult implements executor.StatusReporter. It reports the
// outcome of a restore test through the same RPC as ReportDestinationResult,
// distinguished by RestoreTest.
func (m *Manager) ReportRestoreTestResult(jobID, destinationID, status string, startedAt time.Time, files, bytes int64, reason string) {
	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("ReportRestoreTestResult: no active client, result lost",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("status", status),
		)
		return
	}

	_, err := client.ReportDestinationStatus(m.sessionCtx, &proto.DestinationStatusReport{
		JobId:         jobID,
		AgentId:       agentID,
		DestinationId: destinationID,
		Status:        status,
		Error:         reason,
		StartedAt:     timestamppb.New(startedAt),
		RestoreTest:   &proto.RestoreTestResult{Files: files, Bytes: bytes},
	})
	if err != nil {
		m.logger.Warn("ReportRestoreTestResult: RPC failed",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("status", status),
			zap.Error(err),
		)
	}
}

// ReportRetentionTagResult implements executor.StatusReporter. It reports the
// outcome of one restic tag's own forget --prune sweep within a standalone
// retention job (JOB_TYPE_FORGET, issue #130) — the same RPC as
// ReportDestinationResult/ReportCommandSourceResult, distinguished by a
// non-empty RetentionTag so the server routes it to job_retention_tags.
// SnapshotId/SizeBytes are left zero: a forget never creates a snapshot.
func (m *Manager) ReportRetentionTagResult(jobID, destinationID, tag, status string, startedAt time.Time, errMsg string) {
	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("ReportRetentionTagResult: no active client, result lost",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("retention_tag", tag),
			zap.String("status", status),
		)
		return
	}

	_, err := client.ReportDestinationStatus(m.sessionCtx, &proto.DestinationStatusReport{
		JobId:         jobID,
		AgentId:       agentID,
		DestinationId: destinationID,
		Status:        status,
		Error:         errMsg,
		StartedAt:     timestamppb.New(startedAt),
		RetentionTag:  tag,
	})
	if err != nil {
		m.logger.Warn("ReportRetentionTagResult: RPC failed",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.String("retention_tag", tag),
			zap.String("status", status),
			zap.Error(err),
		)
	}
}

// ReportSnapshotReconcile implements executor.StatusReporter. It calls
// ReportSnapshotReconcile via gRPC so the server can evict cached snapshot
// records for snapshots the retention policy pruned from the repository, and
// refresh the destination's repository size with the post-prune figure.
//
// Best-effort: every failure is logged and reported as 0 evicted records, never
// propagated to the job result. The backup has already succeeded at this point.
func (m *Manager) ReportSnapshotReconcile(jobID, destinationID string, liveIDs []string, listedAt time.Time, repoSizeBytes int64) int64 {
	if len(liveIDs) == 0 {
		return 0
	}

	m.mu.RLock()
	client := m.client
	agentID := m.agentID
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("ReportSnapshotReconcile: no active client, result lost",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.Int("live", len(liveIDs)),
		)
		return 0
	}

	resp, err := client.ReportSnapshotReconcile(m.sessionCtx, &proto.SnapshotReconcileReport{
		AgentId:         agentID,
		JobId:           jobID,
		DestinationId:   destinationID,
		LiveSnapshotIds: liveIDs,
		ListedAt:        timestamppb.New(listedAt),
		RepoSizeBytes:   repoSizeBytes,
	})
	if err != nil {
		// An older server does not implement this RPC. That is expected during a
		// rolling upgrade and must not warn on every backup.
		if grpcstatus.Code(err) == codes.Unimplemented {
			m.logger.Debug("ReportSnapshotReconcile: not supported by server",
				zap.String("job_id", jobID),
			)
			return 0
		}
		m.logger.Warn("ReportSnapshotReconcile: RPC failed",
			zap.String("job_id", jobID),
			zap.String("destination_id", destinationID),
			zap.Error(err),
		)
		return 0
	}
	return resp.Deleted
}

// protoToJob converts a proto.JobAssignment to an executor.JobAssignment.
// The payload bytes are passed through as-is — the executor deserializes them
// according to the job type. LIST_VOLUMES assignments never reach this function
// because they are intercepted earlier in jobStreamLoop.
func (m *Manager) protoToJob(p *proto.JobAssignment) (executor.JobAssignment, error) {
	if p.JobId == "" {
		return executor.JobAssignment{}, errors.New("job assignment missing job_id")
	}

	switch p.Type {
	case proto.JobType_JOB_TYPE_BACKUP, proto.JobType_JOB_TYPE_RESTORE, proto.JobType_JOB_TYPE_FORGET, proto.JobType_JOB_TYPE_VERIFY, proto.JobType_JOB_TYPE_REPAIR,
		proto.JobType_JOB_TYPE_RESTORE_TEST:
		// Handled by the executor — payload is passed through as-is.
	default:
		return executor.JobAssignment{}, fmt.Errorf("unsupported job type: %v", p.Type)
	}

	return executor.JobAssignment{
		JobID:    p.JobId,
		PolicyID: p.PolicyId,
		Type:     p.Type,
		Payload:  p.Payload,
	}, nil
}

// levelToProto converts an internal level string to the proto LogLevel enum.
func levelToProto(level string) proto.LogLevel {
	switch level {
	case "debug":
		return proto.LogLevel_LOG_LEVEL_DEBUG
	case "warn":
		return proto.LogLevel_LOG_LEVEL_WARN
	case "error":
		return proto.LogLevel_LOG_LEVEL_ERROR
	default:
		return proto.LogLevel_LOG_LEVEL_INFO
	}
}

// statusToProto converts an internal status string to the proto JobStatus enum.
func statusToProto(status string) proto.JobStatus {
	switch status {
	case "running":
		return proto.JobStatus_JOB_STATUS_RUNNING
	case "succeeded":
		return proto.JobStatus_JOB_STATUS_COMPLETED
	case "failed":
		return proto.JobStatus_JOB_STATUS_FAILED
	case "cancelled":
		return proto.JobStatus_JOB_STATUS_CANCELLED
	default:
		return proto.JobStatus_JOB_STATUS_UNSPECIFIED
	}
}

// nextBackoff returns the next backoff duration, capped at backoffMax.
func nextBackoff(current time.Duration) time.Duration {
	next := time.Duration(float64(current) * backoffFactor)
	if next > backoffMax {
		return backoffMax
	}
	return next
}

// jitter adds a random ±jitterFraction perturbation to d to avoid
// thundering herd on reconnect.
func jitter(d time.Duration) time.Duration {
	delta := float64(d) * jitterFraction
	offset := (randFloat64()*2 - 1) * delta
	return time.Duration(float64(d) + offset)
}

// randFloat64 returns a uniformly distributed float64 in [0, 1) drawn from
// crypto/rand, using the top 53 bits of a random uint64 as the mantissa.
func randFloat64() float64 {
	var b [8]byte
	// crypto/rand.Read never returns an error since Go 1.24.
	_, _ = rand.Read(b[:])
	return float64(binary.BigEndian.Uint64(b[:])>>11) / (1 << 53)
}

// addedBytes is the size of the snapshot summary describes, 0 when summary is
// nil.
func addedBytes(summary *restic.SnapshotSummary) int64 {
	if summary == nil {
		return 0
	}
	return summary.AddedBytes()
}

// summaryProto converts a restic snapshot summary for the server. It returns
// nil when there is no summary: summary is nil, or restic recorded none (a
// snapshot made by restic < 0.17 has no backup_end).
func summaryProto(summary *restic.SnapshotSummary) *proto.SnapshotSummary {
	if summary == nil || summary.BackupEnd.IsZero() {
		return nil
	}
	return &proto.SnapshotSummary{
		BackupStart:         timestamppb.New(summary.BackupStart),
		BackupEnd:           timestamppb.New(summary.BackupEnd),
		FilesNew:            summary.FilesNew,
		FilesChanged:        summary.FilesChanged,
		FilesUnmodified:     summary.FilesUnmodified,
		TotalFilesProcessed: summary.TotalFilesProcessed,
		TotalBytesProcessed: summary.TotalBytesProcessed,
		DataAdded:           summary.DataAdded,
		DataAddedPacked:     summary.DataAddedPacked,
	}
}
