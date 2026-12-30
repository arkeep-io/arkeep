// Package grpc implements the gRPC server that agents connect to.
//
// The server listens on a dedicated port (default: 9090) separate from the
// REST API port (8080). It implements the AgentService defined in
// shared/proto/agent.proto and acts as the bridge between connected agents
// and the rest of the server: it delegates connection lifecycle to
// agentmanager and persistence to AgentRepository.
//
// TLS: when TLSCertFile and TLSKeyFile are set in Config, the gRPC listener
// is wrapped with TLS. In production always provide a certificate — either
// issued by a trusted CA (Let's Encrypt via Caddy/Nginx) or self-signed.
// Agents authenticate via a shared token in gRPC metadata (see authInterceptor),
// or with auto-PKI via their own client certificate, which each agent is bound
// to on registration (see identity.go).
package grpc

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/checkscheduler"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
	"github.com/arkeep-io/arkeep/server/internal/metrics"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/policyutil"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/arkeep-io/arkeep/server/internal/snapshotsync"
	"github.com/arkeep-io/arkeep/server/internal/websocket"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/google/uuid"
)

// PendingDispatcher is implemented by the scheduler to catch an agent up when it
// reconnects: flushing jobs queued while it was offline, and queueing a fresh run
// for backups its previous session left interrupted. Defined as an interface to
// avoid importing the scheduler package from the grpc package.
type PendingDispatcher interface {
	DispatchPending(ctx context.Context, agentID uuid.UUID)
	ResumeInterrupted(ctx context.Context, agentID uuid.UUID)
}

// QueueNotifier is implemented by the destination queue (package destqueue):
// it is told whenever a destination may have been freed, or an agent with
// queued jobs came back, so waiting jobs start without delay (issue #285).
type QueueNotifier interface {
	Notify()
}

// Server is the gRPC server that handles agent connections.
// It wraps the generated UnimplementedAgentServiceServer to ensure
// forward compatibility when new RPCs are added to the proto.
type Server struct {
	proto.UnimplementedAgentServiceServer

	agentManager    *agentmanager.Manager
	agentRepo       repositories.AgentRepository
	jobRepo         repositories.JobRepository
	snapshotRepo    repositories.SnapshotRepository
	policyRepo      repositories.PolicyRepository
	destRepo        repositories.DestinationRepository
	hub             *websocket.Hub
	pendingDispatch PendingDispatcher // may be nil in tests that don't need it
	queue           QueueNotifier     // may be nil in tests that don't need it
	notifSvc        notification.Service
	pinger          *healthcheck.Pinger // may be nil when not wired (tests)
	metrics         *metrics.Metrics    // may be nil when metrics are disabled
	logger          *zap.Logger
	sharedSecret    string // shared secret agents must present in gRPC metadata
	tlsCertFile     string
	tlsKeyFile      string
	autoCerts       *AutoCerts // non-nil when auto-PKI + mTLS is active

	// capabilitiesMu guards capabilitiesCache.
	capabilitiesMu sync.Mutex
	// capabilitiesCache stores the AgentCapabilities reported during Register,
	// keyed by agent ID string. StreamJobs reads docker availability from here
	// because StreamJobsRequest does not carry capability fields and the DB
	// model does not persist them.
	capabilitiesCache map[string]*proto.AgentCapabilities
}

// Config holds the configuration for the gRPC server.
type Config struct {
	// SharedSecret is the shared secret agents must send in the "agent-secret"
	// metadata key to authenticate. If empty, a warning is logged and
	// authentication is disabled (development mode only — always set in production).
	SharedSecret string
	// TLSCertFile is the path to the PEM-encoded TLS certificate file.
	// Both TLSCertFile and TLSKeyFile must be set to enable TLS.
	TLSCertFile string
	// TLSKeyFile is the path to the PEM-encoded TLS private key file.
	TLSKeyFile string
	// AutoCerts holds the auto-generated PKI. When set, the gRPC server enables
	// mTLS (RequireAndVerifyClientCert) and the shared-secret token check is
	// bypassed — the client certificate is the authentication proof.
	AutoCerts *AutoCerts
	// PendingDispatch is called once when an agent opens its StreamJobs stream
	// to flush any jobs that were created while the agent was offline. Optional
	// — if nil, pending jobs are not re-dispatched on reconnect (test default).
	PendingDispatch PendingDispatcher
	// Queue is notified when a destination may have been freed or an agent
	// reconnects, so jobs waiting for a busy destination start promptly.
	// Optional — if nil, only the queue's own fallback ticker drains it.
	Queue QueueNotifier
	// NotifService is used to send notifications when jobs complete or agents
	// go offline. Optional — if nil, notifications are silently skipped.
	NotifService notification.Service
	// Pinger sends Healthchecks.io pings for backup job status changes.
	// Optional — if nil, no pings are sent.
	Pinger *healthcheck.Pinger
	// Metrics is the Prometheus metrics collector. Optional — if nil, no
	// job metrics are recorded.
	Metrics *metrics.Metrics
}

// New creates a new Server instance with the given dependencies.
func New(
	cfg Config,
	agentManager *agentmanager.Manager,
	agentRepo repositories.AgentRepository,
	jobRepo repositories.JobRepository,
	snapshotRepo repositories.SnapshotRepository,
	policyRepo repositories.PolicyRepository,
	destRepo repositories.DestinationRepository,
	hub *websocket.Hub,
	logger *zap.Logger,
) *Server {
	return &Server{
		agentManager:      agentManager,
		agentRepo:         agentRepo,
		jobRepo:           jobRepo,
		snapshotRepo:      snapshotRepo,
		policyRepo:        policyRepo,
		destRepo:          destRepo,
		hub:               hub,
		pendingDispatch:   cfg.PendingDispatch,
		queue:             cfg.Queue,
		notifSvc:          cfg.NotifService,
		pinger:            cfg.Pinger,
		metrics:           cfg.Metrics,
		logger:            logger.Named("grpc"),
		sharedSecret:      cfg.SharedSecret,
		tlsCertFile:       cfg.TLSCertFile,
		tlsKeyFile:        cfg.TLSKeyFile,
		autoCerts:         cfg.AutoCerts,
		capabilitiesCache: make(map[string]*proto.AgentCapabilities),
	}
}

// notifyQueue tells the destination queue, when wired, that a destination may
// have been freed.
func (s *Server) notifyQueue() {
	if s.queue != nil {
		s.queue.Notify()
	}
}

// ListenAndServe starts the gRPC server and blocks until the context is
// cancelled or a fatal error occurs. It registers the AgentService and
// attaches the auth interceptor to all incoming RPCs.
//
// The caller is responsible for passing a context that is cancelled on
// shutdown (e.g. via signal handling in cmd/server/main.go).
func (s *Server) ListenAndServe(ctx context.Context, listenAddr string) error {
	lis, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("grpc: failed to listen on %s: %w", listenAddr, err)
	}
	return s.Serve(ctx, lis)
}

// Serve starts the gRPC server on an existing listener and blocks until the
// context is cancelled or a fatal error occurs.
//
// This is the lower-level counterpart to ListenAndServe — it accepts a
// pre-created net.Listener so callers (e.g. integration tests) can control
// the bind address and retrieve the actual port before Serve is called.
func (s *Server) Serve(ctx context.Context, lis net.Listener) error {
	const maxMsgSize = 16 * 1024 * 1024 // 16 MB — matches agent client config

	opts := []grpc.ServerOption{
		grpc.UnaryInterceptor(s.authUnaryInterceptor),
		grpc.StreamInterceptor(s.authStreamInterceptor),
		grpc.MaxRecvMsgSize(maxMsgSize),
		grpc.MaxSendMsgSize(maxMsgSize),
	}

	switch {
	case s.autoCerts != nil:
		// Auto-PKI: use the generated CA + server cert with mTLS.
		// Client certificates are required and verified against the CA pool —
		// the shared-secret token check is bypassed (see validateToken).
		tlsCfg, err := s.autoCerts.TLSConfig()
		if err != nil {
			return fmt.Errorf("grpc: failed to build mTLS config: %w", err)
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
		s.logger.Info("gRPC mTLS enabled (auto-PKI)",
			zap.String("ca_cert", s.autoCerts.CACertFile),
			zap.String("addr", lis.Addr().String()),
		)

	case s.tlsCertFile != "" && s.tlsKeyFile != "":
		// Externally managed certificate (e.g. Let's Encrypt via Caddy).
		creds, err := credentials.NewServerTLSFromFile(s.tlsCertFile, s.tlsKeyFile)
		if err != nil {
			return fmt.Errorf("grpc: failed to load TLS credentials: %w", err)
		}
		opts = append(opts, grpc.Creds(creds))
		s.logger.Info("gRPC TLS enabled (external cert)",
			zap.String("cert", s.tlsCertFile),
			zap.String("addr", lis.Addr().String()),
		)
		s.logger.Warn("agents share one secret and have no client certificate: an agent's identity is not verified, any agent can act as another")

	default:
		s.logger.Warn("gRPC running without TLS (insecure mode) — do not use in production; agent identities are not verified",
			zap.String("addr", lis.Addr().String()),
		)
	}

	grpcServer := grpc.NewServer(opts...)

	proto.RegisterAgentServiceServer(grpcServer, s)

	// Shutdown goroutine: when the context is cancelled (server shutdown),
	// GracefulStop drains in-flight RPCs before closing connections.
	go func() {
		<-ctx.Done()
		s.logger.Info("grpc server shutting down gracefully")
		grpcServer.GracefulStop()
	}()

	s.logger.Info("grpc server listening", zap.String("addr", lis.Addr().String()))

	if err := grpcServer.Serve(lis); err != nil {
		return fmt.Errorf("grpc: server error: %w", err)
	}
	return nil
}

// ─── Auth interceptors ────────────────────────────────────────────────────────

// authUnaryInterceptor validates the agent token on every unary RPC.
func (s *Server) authUnaryInterceptor(
	ctx context.Context,
	req any,
	_ *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler,
) (any, error) {
	if err := s.validateToken(ctx); err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

// authStreamInterceptor validates the agent token on every streaming RPC.
func (s *Server) authStreamInterceptor(
	srv any,
	ss grpc.ServerStream,
	_ *grpc.StreamServerInfo,
	handler grpc.StreamHandler,
) error {
	if err := s.validateToken(ss.Context()); err != nil {
		return err
	}
	return handler(srv, ss)
}

// validateToken extracts the "agent-secret" key from gRPC metadata and
// compares it to the configured shared secret.
//
// Metadata in gRPC is the equivalent of HTTP headers — agents set it
// when creating the ClientConn (see agent/internal/connection/manager.go).
func (s *Server) validateToken(ctx context.Context) error {
	// With auto-PKI (mTLS), the client certificate has already been verified
	// by the TLS handshake before any RPC reaches this interceptor.
	// The shared-secret token is not needed — skip the metadata check.
	if s.autoCerts != nil {
		return nil
	}

	// The server refuses to start without a secret (cmd/server/main.go); an
	// empty one here fails closed rather than accepting every client.
	if s.sharedSecret == "" {
		return status.Error(codes.Unauthenticated, "agent authentication is not configured")
	}

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing metadata")
	}

	values := md.Get("agent-secret")
	if len(values) == 0 || subtle.ConstantTimeCompare([]byte(values[0]), []byte(s.sharedSecret)) != 1 {
		return status.Error(codes.Unauthenticated, "invalid agent secret")
	}

	return nil
}

// ─── AgentService implementation ─────────────────────────────────────────────

// Register handles the initial agent registration RPC.
// Upsert logic:
//   - If agent sends a persisted agent_id → look up by ID, update metadata.
//   - Otherwise (first-ever run, or DB wiped) → create a new record.
//
// hostname is stored as display/operational metadata only; it is never used
// as an identity key.
func (s *Server) Register(ctx context.Context, req *proto.RegisterRequest) (*proto.RegisterResponse, error) {
	logger := s.logger.With(zap.String("hostname", req.Hostname))

	// ── Reconnect: agent has a persisted agent_id ─────────────────────────────
	if req.AgentId != "" {
		agentID, err := uuid.Parse(req.AgentId)
		if err != nil {
			logger.Error("register: malformed agent_id",
				zap.String("agent_id", req.AgentId),
				zap.Error(err),
			)
			return nil, status.Error(codes.InvalidArgument, "invalid agent_id")
		}

		existing, err := s.agentRepo.GetByID(ctx, agentID)
		if err != nil && err != repositories.ErrNotFound {
			logger.Error("register: db lookup failed", zap.Error(err))
			return nil, status.Error(codes.Internal, "registration failed")
		}

		if existing != nil {
			if _, err := s.bindRegistration(ctx, logger, existing); err != nil {
				return nil, err
			}

			// The default name is the hostname at first registration. Dockerized
			// agents used to report their container ID, which changes on every
			// recreate (#284): keep the name in step with the hostname as long as
			// the user never renamed the agent. A custom name is never touched.
			if req.Hostname != "" && req.Hostname != existing.Hostname && existing.Name == existing.Hostname {
				logger.Info("register: agent name follows hostname change",
					zap.String("agent_id", existing.ID.String()),
					zap.String("old_name", existing.Name),
				)
				existing.Name = req.Hostname
			}
			existing.Hostname = req.Hostname
			existing.Version = req.Version
			existing.ResticVersion = req.ResticVersion
			existing.RcloneVersion = req.RcloneVersion
			existing.OS = req.Os
			existing.Arch = req.Arch
			existing.DockerAvailable = req.Capabilities != nil && req.Capabilities.Docker
			existing.RepairAvailable = req.Capabilities != nil && req.Capabilities.Repair
			existing.RepositoryRetentionAvailable = req.Capabilities != nil && req.Capabilities.RepositoryRetention

			if err := s.agentRepo.Update(ctx, existing); err != nil {
				logger.Error("register: failed to update agent record", zap.Error(err))
				return nil, status.Error(codes.Internal, "registration failed")
			}

			s.cacheCapabilities(existing.ID.String(), req.Capabilities)

			logger.Info("agent re-registered",
				zap.String("agent_id", existing.ID.String()),
			)
			return &proto.RegisterResponse{
				AgentId:   existing.ID.String(),
				AgentName: existing.Name,
			}, nil
		}

		// agent_id not found (DB was wiped) — fall through to create a new record.
		logger.Warn("register: agent_id not found in DB, creating new record",
			zap.String("agent_id", req.AgentId),
		)
	}

	// ── First-time registration ───────────────────────────────────────────────
	fingerprint, err := s.bindRegistration(ctx, logger, nil)
	if err != nil {
		return nil, err
	}

	// ID is a UUIDv7 generated in the BeforeCreate hook (see db/models.go).
	// Default display name is the hostname — the user can rename it in the GUI.
	agent := &db.Agent{
		Name:                         req.Hostname,
		Hostname:                     req.Hostname,
		Version:                      req.Version,
		ResticVersion:                req.ResticVersion,
		RcloneVersion:                req.RcloneVersion,
		OS:                           req.Os,
		Arch:                         req.Arch,
		Status:                       "offline", // transitions to "online" when StreamJobs opens
		DockerAvailable:              req.Capabilities != nil && req.Capabilities.Docker,
		RepairAvailable:              req.Capabilities != nil && req.Capabilities.Repair,
		RepositoryRetentionAvailable: req.Capabilities != nil && req.Capabilities.RepositoryRetention,
	}

	if err := s.agentRepo.Create(ctx, agent); err != nil {
		logger.Error("register: failed to create agent record", zap.Error(err))
		return nil, status.Error(codes.Internal, "registration failed")
	}
	if fingerprint != "" {
		if bound, err := s.agentRepo.BindCertFingerprint(ctx, agent.ID, fingerprint); err != nil || !bound {
			logger.Error("register: failed to bind the new agent to its certificate", zap.Error(err))
			return nil, status.Error(codes.Internal, "registration failed")
		}
	}

	s.cacheCapabilities(agent.ID.String(), req.Capabilities)

	logger.Info("agent registered for the first time",
		zap.String("agent_id", agent.ID.String()),
	)
	return &proto.RegisterResponse{
		AgentId:   agent.ID.String(),
		AgentName: agent.Name,
	}, nil
}

// Heartbeat handles periodic liveness signals from agents.
// It updates the agent's status to "online" and last_seen_at to now,
// then publishes the received system metrics to the WebSocket hub so the
// GUI can display live resource utilization on the agent detail page.
//
// Using UpdateStatus with "online" is intentional: if an agent is sending
// heartbeats it is by definition online, so we can skip a read of the
// current status and update both fields in a single query.
func (s *Server) Heartbeat(ctx context.Context, req *proto.HeartbeatRequest) (*proto.HeartbeatResponse, error) {
	agentID, err := s.authenticateAgent(ctx, req.AgentId)
	if err != nil {
		return nil, err
	}

	// Online means the server can dispatch to the agent, which takes its job
	// stream. A heartbeat without one (before StreamJobs opens, or from an
	// agent whose stream the server no longer holds) does not mark it online:
	// StreamJobs does when the stream opens.
	if !s.agentManager.IsConnected(req.AgentId) {
		return &proto.HeartbeatResponse{}, nil
	}

	if err := s.agentRepo.UpdateStatus(ctx, agentID, "online", time.Now().UTC()); err != nil {
		// Non-fatal: log the error but don't fail the heartbeat.
		// A missed update is better than breaking the agent's heartbeat loop.
		s.logger.Warn("failed to update agent status on heartbeat",
			zap.String("agent_id", req.AgentId),
			zap.Error(err),
		)
	}

	// Publish metrics to the WebSocket hub so the GUI detail page can
	// display live CPU, memory and disk utilization.
	// Metrics are optional — older agent versions may not send them.
	if req.Metrics != nil {
		s.hub.Publish("agent:"+req.AgentId, websocket.Message{
			Type: websocket.MsgAgentMetrics,
			Payload: map[string]any{
				"cpu_percent":  req.Metrics.CpuPercent,
				"mem_percent":  req.Metrics.MemPercent,
				"disk_percent": req.Metrics.DiskPercent,
			},
		})
	}

	// has_pending_jobs is always false for now — the scheduler (step 5) will
	// populate this once it is implemented.
	return &proto.HeartbeatResponse{}, nil
}

// StreamJobs opens the persistent job delivery stream for an agent.
// The agent calls this once after Register and keeps the stream open
// for its entire session. The method blocks until the stream closes
// (agent disconnects or context is cancelled), then cleans up.
func (s *Server) StreamJobs(req *proto.StreamJobsRequest, stream proto.AgentService_StreamJobsServer) error {
	ctx := stream.Context()

	agentID, err := s.authenticateAgent(ctx, req.AgentId)
	if err != nil {
		return err
	}

	// Look up the agent to get the hostname for logging and to verify the
	// agent is known before registering its stream in memory.
	agent, err := s.agentRepo.GetByID(ctx, agentID)
	if err != nil {
		s.logger.Error("StreamJobs: agent not found",
			zap.String("agent_id", req.AgentId),
			zap.Error(err),
		)
		return status.Error(codes.NotFound, "agent not found — call Register first")
	}

	// Mark the agent as online in the database.
	if err := s.agentRepo.UpdateStatus(ctx, agentID, "online", time.Now().UTC()); err != nil {
		s.logger.Warn("failed to mark agent online",
			zap.String("agent_id", req.AgentId),
			zap.Error(err),
		)
	}

	// Push the transition to any GUI clients watching this agent, so an
	// already-open Agents/AgentDetail page updates without a manual refresh.
	s.hub.Publish("agent:"+req.AgentId, websocket.Message{
		Type:    websocket.MsgAgentStatus,
		Payload: map[string]any{"status": "online"},
	})

	// Register the agent in the in-memory manager so the scheduler can
	// dispatch jobs to it by calling manager.Dispatch(agentID, job).
	// Docker availability is read from the capabilities cached during the
	// Register RPC — StreamJobsRequest does not carry capability fields.
	// streamCtx ends with the RPC, or earlier when the manager closes the
	// stream: replaced by a newer connection, or declared stale by the
	// watchdog. Returning then ends the RPC, and the agent reconnects.
	streamCtx, closeStream := context.WithCancel(ctx)
	defer closeStream()
	session := s.agentManager.RegisterStream(req.AgentId, agent.Hostname, s.dockerAvailable(req.AgentId), stream, closeStream)

	if s.notifSvc != nil {
		go func() {
			notifCtx, notifCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer notifCancel()
			if err := s.notifSvc.NotifyAgentOnline(notifCtx, agentID, agent.Hostname); err != nil {
				s.logger.Warn("failed to send agent-online notification", zap.Error(err))
			}
		}()
	}

	// Flush any jobs that were created while the agent was offline, then queue a
	// fresh run for anything that was interrupted mid-backup last time the agent
	// disappeared. Sequential in one goroutine so the ordering is deterministic:
	// pending work already queued goes out before new resume jobs are created.
	if s.pendingDispatch != nil {
		go func() {
			bgCtx := context.Background()
			s.pendingDispatch.DispatchPending(bgCtx, agentID)
			s.pendingDispatch.ResumeInterrupted(bgCtx, agentID)
		}()
	}
	// Jobs of this agent queued behind a busy destination were passed over
	// while it was away.
	s.notifyQueue()

	// Block until the client disconnects, the server shuts down, or the
	// manager closes the stream.
	<-streamCtx.Done()
	closedByServer := ctx.Err() == nil

	// Cleanup: remove from in-memory registry and mark offline in the DB.
	//
	// Deregister reports false when this stream was already superseded by a newer
	// connection from the same agent, which is the normal case after a laptop
	// wakes up: the agent reconnects within a second, and this context only
	// completes minutes later when TCP dead-peer detection fires. Touching the
	// agent or its jobs at that point would deregister a live agent and interrupt
	// the job it has just started, so the whole cleanup is skipped.
	if !s.agentManager.Deregister(req.AgentId, session) {
		s.logger.Info("StreamJobs stream closed for a superseded session, skipping cleanup",
			zap.String("agent_id", req.AgentId),
			zap.Bool("closed_by_server", closedByServer),
		)
		if closedByServer {
			return status.Error(codes.Unavailable, "connection replaced or declared stale: reconnect")
		}
		return nil
	}

	// Use a fresh context for cleanup since the stream context is already done.
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := s.agentRepo.UpdateStatus(cleanupCtx, agentID, "offline", time.Now().UTC()); err != nil {
		s.logger.Warn("failed to mark agent offline",
			zap.String("agent_id", req.AgentId),
			zap.Error(err),
		)
	}

	// Push the transition to any GUI clients watching this agent, so an
	// already-open Agents/AgentDetail page updates without a manual refresh.
	s.hub.Publish("agent:"+req.AgentId, websocket.Message{
		Type:    websocket.MsgAgentStatus,
		Payload: map[string]any{"status": "offline"},
	})

	// Orphan recovery: any job still "running" when the agent disconnects will
	// never receive a terminal status report. Mark them "interrupted" — not
	// "failed" — so they are distinguishable from a genuine backup error and can
	// be resumed when the agent comes back. A job the user cancelled is already
	// out of "running" and is left alone.
	if n, err := s.jobRepo.MarkRunningJobsInterruptedForAgent(cleanupCtx, agentID, "agent disconnected"); err != nil {
		s.logger.Warn("failed to recover orphaned jobs",
			zap.String("agent_id", req.AgentId),
			zap.Error(err),
		)
	} else {
		if n > 0 {
			s.logger.Info("recovered orphaned jobs",
				zap.String("agent_id", req.AgentId),
				zap.Int64("count", n),
			)
		}
		// Their busy gates were released with them, and so were those of the
		// agent's pending backups (issue #319), even when nothing was running.
		s.notifyQueue()
	}

	if s.notifSvc != nil {
		go func() {
			notifCtx, notifCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer notifCancel()
			if err := s.notifSvc.NotifyAgentOffline(notifCtx, agentID, agent.Hostname); err != nil {
				s.logger.Warn("failed to send agent-offline notification", zap.Error(err))
			}
		}()
	}

	s.logger.Info("StreamJobs stream closed", zap.String("agent_id", req.AgentId))
	return nil
}

// ReportJobStatus handles job lifecycle updates from agents.
// It persists the status change to the database so the GUI can display
// real-time job progress.
func (s *Server) ReportJobStatus(ctx context.Context, req *proto.JobStatusReport) (*proto.JobStatusResponse, error) {
	agentID, err := s.authenticateAgent(ctx, req.AgentId)
	if err != nil {
		return nil, err
	}
	jobID, err := uuid.Parse(req.JobId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid job_id")
	}
	if err := s.authorizeJob(ctx, agentID, jobID); err != nil {
		return nil, err
	}

	now := time.Now().UTC()

	// dbStatus is the string value stored in the database and expected by the
	// frontend. It is distinct from the proto enum's String() representation
	// (e.g. "succeeded" vs "JOB_STATUS_COMPLETED").
	var dbStatus string
	switch req.Status {
	case proto.JobStatus_JOB_STATUS_RUNNING:
		err = s.jobRepo.UpdateStatus(ctx, jobID, "running", &now, nil, "")
		dbStatus = "running"
	case proto.JobStatus_JOB_STATUS_COMPLETED:
		err = s.jobRepo.UpdateStatus(ctx, jobID, "succeeded", nil, &now, "")
		dbStatus = "succeeded"
	case proto.JobStatus_JOB_STATUS_FAILED:
		err = s.jobRepo.UpdateStatus(ctx, jobID, "failed", nil, &now, req.Message)
		dbStatus = "failed"
	case proto.JobStatus_JOB_STATUS_CANCELLED:
		err = s.jobRepo.UpdateStatus(ctx, jobID, "cancelled", nil, &now, req.Message)
		dbStatus = "cancelled"
	default:
		return nil, status.Error(codes.InvalidArgument, "unknown job status")
	}

	if errors.Is(err, repositories.ErrTerminalState) {
		// Expected: the connection dropped mid-job, the server recorded the job
		// as interrupted, and restic kept running on the agent — this is its
		// outcome arriving late. The recorded outcome wins, and the resume that
		// was already queued stands.
		s.logger.Info("ignoring status report for a job already in a terminal state",
			zap.String("job_id", req.JobId),
			zap.String("reported_status", dbStatus),
		)
		// A job that starts only now was closed while it sat in the agent's
		// queue, and the cancel did not reach the agent (it was offline, or
		// the cancel raced the assignment). The job no longer holds its
		// destinations, so tell the agent to abort it.
		if dbStatus == "running" {
			if err := s.agentManager.SendCancel(req.AgentId, req.JobId); err != nil {
				s.logger.Warn("could not cancel a job started after it was closed",
					zap.String("job_id", req.JobId),
					zap.String("agent_id", req.AgentId),
					zap.Error(err),
				)
			}
		}
		return &proto.JobStatusResponse{Ok: true}, nil
	}
	if err != nil {
		s.logger.Error("failed to update job status",
			zap.String("job_id", req.JobId),
			zap.Error(err),
		)
		return nil, status.Error(codes.Internal, "failed to update job status")
	}

	wsPayload := map[string]any{
		"job_id":  req.JobId,
		"status":  dbStatus,
		"message": req.Message,
	}
	// Include finished_at for terminal states so the GUI can update the
	// elapsed-time display without waiting for a full REST fetch.
	if dbStatus == "succeeded" || dbStatus == "failed" || dbStatus == "cancelled" {
		wsPayload["finished_at"] = now.Format(time.RFC3339)

		// Release any busy gate the job still holds (issue #283). Normally each
		// destination's result releases its own, but a job that ends before
		// reporting one (pre-backup hook failure, rejected assignment) would
		// otherwise keep its destinations locked out of every later run.
		if s.destRepo != nil {
			if err := s.destRepo.ReleaseBusyForJobs(ctx, []uuid.UUID{jobID}); err != nil {
				s.logger.Warn("ReportJobStatus: failed to release destination busy gate",
					zap.String("job_id", req.JobId),
					zap.Error(err),
				)
			}
		}
		s.notifyQueue()
	}
	s.hub.Publish("job:"+req.JobId, websocket.Message{
		Type:    websocket.MsgJobStatus,
		Payload: wsPayload,
	})

	// Fire notifications for terminal job states. Non-fatal: run in a
	// goroutine so a slow notification path never delays the gRPC response.
	if s.notifSvc != nil && (req.Status == proto.JobStatus_JOB_STATUS_COMPLETED || req.Status == proto.JobStatus_JOB_STATUS_FAILED) {
		go s.notifyJobTerminal(context.WithoutCancel(ctx), jobID, req.Status, req.Message)
	}

	// Record a finished integrity check on its destination (issue #307).
	// Non-fatal: goroutine, like the notifications above.
	if s.destRepo != nil && (dbStatus == "succeeded" || dbStatus == "failed") {
		go s.recordCheckOutcome(context.WithoutCancel(ctx), jobID, dbStatus, now)
	}

	// Ping the policy's Healthchecks check (start, success, fail). Non-fatal:
	// goroutine, like the notifications above.
	if s.pinger != nil {
		go s.pinger.ReportJob(context.WithoutCancel(ctx), jobID, dbStatus, req.Message)
	}

	// Record Prometheus metrics for terminal states. Non-fatal: goroutine.
	if s.metrics != nil && dbStatus != "running" {
		go s.recordJobMetrics(context.WithoutCancel(ctx), jobID, dbStatus)
	}

	s.logger.Info("job status updated",
		zap.String("job_id", req.JobId),
		zap.String("agent_id", req.AgentId),
		zap.String("status", req.Status.String()),
	)

	return &proto.JobStatusResponse{Ok: true}, nil
}

// notifyJobTerminal fetches the job details and fires the appropriate
// notification. Runs in a goroutine — errors are logged, never propagated.
func (s *Server) notifyJobTerminal(ctx context.Context, jobID uuid.UUID, st proto.JobStatus, errMsg string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	job, dests, _, _, _, err := s.jobRepo.GetByIDWithDetails(ctx, jobID)
	if err != nil {
		s.logger.Warn("notifyJobTerminal: could not fetch job details",
			zap.String("job_id", jobID.String()),
			zap.Error(err),
		)
		return
	}
	subject := notification.JobSubjectFrom(job, dests)

	switch st {
	case proto.JobStatus_JOB_STATUS_COMPLETED:
		if err := s.notifSvc.NotifyJobSucceeded(ctx, subject); err != nil {
			s.logger.Warn("failed to send job-succeeded notification", zap.Error(err))
		}
	case proto.JobStatus_JOB_STATUS_FAILED:
		if err := s.notifSvc.NotifyJobFailed(ctx, subject, errMsg); err != nil {
			s.logger.Warn("failed to send job-failed notification", zap.Error(err))
		}
	}
}

// recordCheckOutcome stores the outcome of an integrity check job on the
// destination it checked, so the GUI can show each destination's last check
// without scanning job history. Jobs of any other type are ignored. A
// cancelled or interrupted check says nothing about the repository and is
// never recorded. Runs in a goroutine — errors are logged, never propagated.
func (s *Server) recordCheckOutcome(ctx context.Context, jobID uuid.UUID, dbStatus string, at time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	job, err := s.jobRepo.GetByID(ctx, jobID)
	if err != nil {
		s.logger.Warn("recordCheckOutcome: could not fetch job",
			zap.String("job_id", jobID.String()),
			zap.Error(err),
		)
		return
	}
	if job.Type != "check" {
		return
	}
	dests, err := s.jobRepo.ListDestinationsByJob(ctx, jobID)
	if err != nil {
		s.logger.Warn("recordCheckOutcome: could not list job destinations",
			zap.String("job_id", jobID.String()),
			zap.Error(err),
		)
		return
	}
	for _, d := range dests {
		if err := s.destRepo.UpdateLastCheck(ctx, d.DestinationID, jobID, dbStatus, at); err != nil {
			s.logger.Warn("recordCheckOutcome: failed to update destination",
				zap.String("destination_id", d.DestinationID.String()),
				zap.Error(err),
			)
		}
		s.recordCheckCoverage(ctx, d.DestinationID, job.Params, dbStatus, at)
	}
}

// recordCheckCoverage records the pack data a successful check read: all of
// it (mode "full"), or one part of a rolling cycle, which moves the cycle on.
// A failed check moves nothing, so the next run reads the same part again.
func (s *Server) recordCheckCoverage(ctx context.Context, destinationID uuid.UUID, rawParams, dbStatus string, at time.Time) {
	params, ok := checkscheduler.ParseParams(rawParams)
	if dbStatus != "succeeded" || !ok {
		return
	}
	var part, parts int
	switch params.Mode {
	case checkscheduler.ModeFull:
	case checkscheduler.ModeRolling:
		part, parts = params.Part, params.Parts
	default:
		return
	}
	if err := s.destRepo.RecordCheckCoverage(ctx, destinationID, params.RepoEpoch, part, parts, at); err != nil {
		s.logger.Warn("recordCheckOutcome: failed to record data coverage",
			zap.String("destination_id", destinationID.String()),
			zap.Error(err),
		)
	}
}

// recordJobMetrics fetches the minimal job fields needed to record Prometheus
// metrics and calls Metrics.RecordJob. Runs in a goroutine — non-fatal.
func (s *Server) recordJobMetrics(ctx context.Context, jobID uuid.UUID, dbStatus string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	job, err := s.jobRepo.GetByID(ctx, jobID)
	if err != nil {
		s.logger.Warn("recordJobMetrics: could not fetch job",
			zap.String("job_id", jobID.String()),
			zap.Error(err),
		)
		return
	}

	var startedAt, endedAt time.Time
	if job.StartedAt != nil {
		startedAt = *job.StartedAt
	}
	if job.EndedAt != nil {
		endedAt = *job.EndedAt
	}
	s.metrics.RecordJob(dbStatus, job.Type, startedAt, endedAt)
}

// StreamLogs handles the client-streaming RPC for job log ingestion.
// The agent streams log entries in real-time during job execution.
// Entries are flushed to the database in batches of logFlushBatchSize so that
// the GUI can show partial logs for in-progress jobs on page reload.
// Any remaining entries are flushed when the stream closes.
//
// See server/internal/repository/job.go for the BulkCreateLogs implementation.
const logFlushBatchSize = 50

// isResticEvent reports whether a log message is a restic JSON telemetry event
// (message_type: status/summary/error). These are broadcast live for the GUI
// progress bar but never persisted to the DB.
func isResticEvent(msg string) bool {
	return len(msg) > 0 && msg[0] == '{' && strings.Contains(msg, `"message_type"`)
}

func (s *Server) StreamLogs(stream proto.AgentService_StreamLogsServer) error {
	var (
		entries  []*proto.LogEntry
		jobID    uuid.UUID
		jobIDSet bool
		flushed  int // index into entries up to which we have already persisted
	)

	// flushBatch persists entries[flushed:end] to the DB.
	// Non-fatal: log persistence failure is logged but does not abort the stream.
	flushBatch := func(end int) {
		batch := entries[flushed:end]
		if len(batch) == 0 || !jobIDSet {
			return
		}
		logs := make([]db.JobLog, len(batch))
		for i, e := range batch {
			logs[i] = db.JobLog{
				JobID:   jobID,
				Level:   protoLevelToString(e.Level),
				Message: e.Message,
			}
			if e.Timestamp != nil {
				logs[i].Timestamp = e.Timestamp.AsTime()
			}
		}
		if err := s.jobRepo.BulkCreateLogs(stream.Context(), logs); err != nil {
			s.logger.Error("StreamLogs: failed to persist log batch",
				zap.String("job_id", jobID.String()),
				zap.Int("batch_size", len(logs)),
				zap.Error(err),
			)
		}
		flushed = end
	}

	for {
		entry, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			s.logger.Warn("StreamLogs: recv error",
				zap.Error(err),
				zap.Int("buffered_entries", len(entries)),
			)
			return status.Errorf(codes.Internal, "recv error: %v", err)
		}

		// Parse the job ID from the first entry; all entries in a stream share
		// the same job ID so we only need to do this once.
		if !jobIDSet {
			parsed, parseErr := uuid.Parse(entry.JobId)
			if parseErr != nil {
				s.logger.Error("StreamLogs: invalid job_id in first log entry",
					zap.String("job_id", entry.JobId),
				)
				return status.Error(codes.InvalidArgument, "invalid job_id in log entries")
			}
			agentID, authErr := s.authenticateAgent(stream.Context(), entry.AgentId)
			if authErr != nil {
				return authErr
			}
			if authErr := s.authorizeJob(stream.Context(), agentID, parsed); authErr != nil {
				return authErr
			}
			jobID = parsed
			jobIDSet = true
		}

		// Publish each log line to WebSocket in real-time so the GUI can
		// display a live log tail without waiting for the job to complete.
		// timestamp is included so the frontend can display the correct time
		// even for live entries that have not yet been persisted to the DB.
		ts := time.Now().UTC()
		if entry.Timestamp != nil {
			ts = entry.Timestamp.AsTime().UTC()
		}
		s.hub.Publish("job:"+entry.JobId, websocket.Message{
			Type: websocket.MsgJobLog,
			Payload: map[string]any{
				"job_id":    entry.JobId,
				"level":     protoLevelToString(entry.Level),
				"message":   entry.Message,
				"timestamp": ts.Format(time.RFC3339),
			},
		})

		// Restic telemetry (progress/summary/error JSON) is broadcast live for
		// the GUI progress bar but never persisted — it is transient data already
		// captured structurally via ReportJobStatus and ReportDestinationStatus.
		if isResticEvent(entry.Message) {
			continue
		}

		entries = append(entries, entry)

		// Flush to DB every logFlushBatchSize entries so the GUI can show
		// partial logs on page reload without waiting for stream completion.
		if len(entries)-flushed >= logFlushBatchSize {
			flushBatch(len(entries))
		}
	}

	// Flush any remaining entries that did not fill a complete batch.
	flushBatch(len(entries))

	s.logger.Info("StreamLogs completed",
		zap.Int("entries_received", len(entries)),
	)

	return stream.SendAndClose(&proto.LogStreamResponse{
		EntriesReceived: clampUint32(len(entries)),
	})
}

// clampUint32 converts a count to uint32, saturating at the type bounds
// instead of wrapping.
func clampUint32(n int) uint32 {
	if n < 0 {
		return 0
	}
	if n > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(n)
}

// ReportDestinationStatus handles per-destination result reports from agents.
// Called once per destination after the backup to that destination completes
// or fails. Persists the restic snapshot ID, byte count, and final status so
// the GUI can show per-destination outcomes on the job detail page.
//
// On success, a Snapshot record is also created so the snapshot appears in
// the snapshots list without requiring a separate restic catalog scan.
func (s *Server) ReportDestinationStatus(ctx context.Context, req *proto.DestinationStatusReport) (*proto.DestinationStatusResponse, error) {
	agentID, err := s.authenticateAgent(ctx, req.AgentId)
	if err != nil {
		return nil, err
	}
	jobID, err := uuid.Parse(req.JobId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid job_id")
	}

	destID, err := uuid.Parse(req.DestinationId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid destination_id")
	}
	if err := s.authorizeJobDestination(ctx, agentID, jobID, destID); err != nil {
		return nil, err
	}

	now := time.Now().UTC()

	// started_at is sent by the agent as the moment restic was invoked for this
	// destination. Fall back to now if the field is absent (older agents).
	startedAt := now
	if req.StartedAt != nil {
		startedAt = req.StartedAt.AsTime().UTC()
	}

	// Anything that succeeded against the destination — a backup, a command
	// source, a retention sweep, a check — proves its repository exists, so
	// later backups must not create it again (db.Destination.RepoInitializedAt).
	// So does a snapshot ID on a failed backup: restic exits 3 when it created
	// the snapshot but could not read some files, and a destination that
	// always does must not lose this protection (R-16). Non-fatal.
	if (req.Status == "succeeded" || req.SnapshotId != "") && s.destRepo != nil {
		if err := s.destRepo.MarkRepoInitialized(ctx, destID, now); err != nil {
			s.logger.Warn("ReportDestinationStatus: failed to mark destination repository initialized",
				zap.String("destination_id", req.DestinationId),
				zap.Error(err),
			)
		}
	}

	// A non-empty command_source_name means this report is for one command
	// source's own restic invocation, not the destination's regular backup.
	// Those results live in job_destination_commands: job_destinations holds
	// exactly one row per (job, destination) and cannot represent several
	// snapshots.
	if req.CommandSourceName != "" {
		return s.reportCommandSourceStatus(ctx, req, jobID, destID, startedAt, now)
	}

	// A non-empty retention_tag means this report is for one restic tag's own
	// forget --prune sweep within a standalone retention job (issue #130),
	// not a backup. Those results live in job_retention_tags; the aggregate
	// destination result for the whole sweep still arrives separately via
	// this same RPC with retention_tag empty (see executor.executeRetention),
	// so it falls through to the regular path below like a backup would.
	if req.RetentionTag != "" {
		return s.reportRetentionTagStatus(ctx, req, jobID, destID, startedAt, now)
	}

	if err := s.jobRepo.UpdateDestinationStatus(ctx, jobID, destID, req.Status, &startedAt, &now, req.SnapshotId, req.SizeBytes, req.Error); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			s.logger.Error("ReportDestinationStatus: job_destinations row not found — was CreateDestination skipped?",
				zap.String("job_id", req.JobId),
				zap.String("destination_id", req.DestinationId),
			)
		} else {
			s.logger.Error("ReportDestinationStatus: db error updating destination status",
				zap.String("job_id", req.JobId),
				zap.String("destination_id", req.DestinationId),
				zap.Error(err),
			)
		}
		return nil, status.Error(codes.Internal, "failed to update destination status")
	}

	// If the agent reported a restic snapshot ID, persist a Snapshot record.
	// This is the primary way snapshots are created — there is no separate
	// catalog sync step. A failed backup can carry one too: restic exits 3
	// when the snapshot exists but some files could not be read (R-12), and
	// that snapshot is a restore point like any other.
	if req.SnapshotId != "" {
		s.createSnapshotRecord(ctx, jobID, destID, "", req.SnapshotId, req.SizeBytes, req.GetSummary(), now)
	}

	// Release the busy gate (issue #130): this destination's terminal result
	// has been recorded, so another backup or retention sweep may now be
	// dispatched against it. Covers both a backup's own destination result
	// and a retention job's aggregate destination result — both flow through
	// this same path (see the retention_tag branch above, which only
	// intercepts per-tag sub-results).
	if s.destRepo != nil {
		if err := s.destRepo.ReleaseBusy(ctx, destID, jobID); err != nil {
			s.logger.Warn("ReportDestinationStatus: failed to release destination busy gate",
				zap.String("destination_id", req.DestinationId),
				zap.Error(err),
			)
		}
		s.notifyQueue()
	}

	// Refresh the destination's cached real repository size (from restic stats)
	// so the dashboard can report accurate per-destination usage. Non-fatal.
	if req.RepoSizeBytes > 0 && s.destRepo != nil {
		if err := s.destRepo.UpdateRepoSize(ctx, destID, req.RepoSizeBytes, now); err != nil {
			s.logger.Warn("ReportDestinationStatus: failed to update destination repo size",
				zap.String("destination_id", req.DestinationId),
				zap.Error(err),
			)
		}
	}

	s.logger.Info("destination status updated",
		zap.String("job_id", req.JobId),
		zap.String("destination_id", req.DestinationId),
		zap.String("status", req.Status),
		zap.String("snapshot_id", req.SnapshotId),
		zap.Int64("size_bytes", req.SizeBytes),
		zap.Int64("repo_size_bytes", req.RepoSizeBytes),
	)

	return &proto.DestinationStatusResponse{Ok: true}, nil
}

// createSnapshotRecord persists the Snapshot row for a completed backup.
// Shared by the regular-destination and command-source report paths;
// non-fatal — the destination/command result has already been recorded by
// the caller before this runs.
//
// commandSource names the command source the snapshot holds, "" for the
// snapshot of the policy's paths.
//
// The job record is fetched to resolve PolicyID, which is not carried in the
// DestinationStatusReport proto message.
func (s *Server) createSnapshotRecord(ctx context.Context, jobID, destID uuid.UUID, commandSource, snapshotID string, sizeBytes int64, summary *proto.SnapshotSummary, at time.Time) {
	job, err := s.jobRepo.GetByID(ctx, jobID)
	if err != nil {
		s.logger.Warn("createSnapshotRecord: could not fetch job for snapshot creation",
			zap.String("job_id", jobID.String()),
			zap.Error(err),
		)
		return
	}

	// Populate Sources from the current policy so the snapshot record
	// reflects what was backed up: the policy's paths, or the one command
	// source. This uses the policy's current sources,
	// which is accurate for the vast majority of cases.
	snapshotSources := "[]"
	if job.PolicyID != nil {
		if policy, pErr := s.policyRepo.GetByID(ctx, *job.PolicyID); pErr == nil {
			snapshotSources = policyutil.SnapshotSources(policy.Sources, commandSource)
		}
	}

	snap := &db.Snapshot{
		PolicyID:      job.PolicyID,
		DestinationID: destID,
		JobID:         &jobID,
		SnapshotID:    snapshotID,
		SizeBytes:     sizeBytes,
		// Zero, like the summary, when the agent predates summaries; the
		// next snapshot sync fills both in.
		FileCount:       summary.GetTotalFilesProcessed(),
		Tags:            "[]",
		Sources:         snapshotSources,
		SnapshotAt:      at,
		SnapshotSummary: snapshotsync.SummaryFromProto(summary),
	}
	if err := s.snapshotRepo.Create(ctx, snap); err != nil {
		s.logger.Error("createSnapshotRecord: failed to create snapshot record",
			zap.String("job_id", jobID.String()),
			zap.String("snapshot_id", snapshotID),
			zap.Error(err),
		)
		return
	}
	s.logger.Info("snapshot record created",
		zap.String("job_id", jobID.String()),
		zap.String("destination_id", destID.String()),
		zap.String("snapshot_id", snapshotID),
	)
}

// reportCommandSourceStatus handles a DestinationStatusReport for a
// command-type source (req.CommandSourceName != ""). Each command source is
// its own restic invocation with its own snapshot, so its result is upserted
// into job_destination_commands rather than overwriting the destination's
// regular job_destinations row. Unlike the regular path, repo size is not
// updated here — it is still reported once per destination via the existing
// ReportSnapshotReconcile flow.
func (s *Server) reportCommandSourceStatus(ctx context.Context, req *proto.DestinationStatusReport, jobID, destID uuid.UUID, startedAt, now time.Time) (*proto.DestinationStatusResponse, error) {
	if err := s.jobRepo.UpsertDestinationCommandResult(ctx, jobID, destID, req.CommandSourceName, req.Status, &startedAt, &now, req.SnapshotId, req.SizeBytes, req.Error); err != nil {
		s.logger.Error("reportCommandSourceStatus: db error upserting command source result",
			zap.String("job_id", req.JobId),
			zap.String("destination_id", req.DestinationId),
			zap.String("command_source_name", req.CommandSourceName),
			zap.Error(err),
		)
		return nil, status.Error(codes.Internal, "failed to update command source status")
	}

	if req.Status == "succeeded" && req.SnapshotId != "" {
		s.createSnapshotRecord(ctx, jobID, destID, req.CommandSourceName, req.SnapshotId, req.SizeBytes, req.GetSummary(), now)
	}

	s.logger.Info("destination command source status recorded",
		zap.String("job_id", req.JobId),
		zap.String("destination_id", req.DestinationId),
		zap.String("command_source_name", req.CommandSourceName),
		zap.String("status", req.Status),
		zap.String("snapshot_id", req.SnapshotId),
		zap.Int64("size_bytes", req.SizeBytes),
	)

	return &proto.DestinationStatusResponse{Ok: true}, nil
}

// reportRetentionTagStatus handles a DestinationStatusReport for one restic
// tag's own forget --prune sweep within a standalone retention job
// (req.RetentionTag != ""). Unlike command sources, every tag a retention job
// will sweep is known and its job_retention_tags row pre-created at job
// creation time (mirroring job_destinations for a backup), so this is a plain
// update — no upsert-on-first-report path needed. A forget never creates a
// snapshot, so there is no createSnapshotRecord call here.
func (s *Server) reportRetentionTagStatus(ctx context.Context, req *proto.DestinationStatusReport, jobID, destID uuid.UUID, startedAt, now time.Time) (*proto.DestinationStatusResponse, error) {
	if err := s.jobRepo.UpdateRetentionTagStatus(ctx, jobID, destID, req.RetentionTag, req.Status, &startedAt, &now, req.Error); err != nil {
		s.logger.Error("reportRetentionTagStatus: db error updating retention tag status",
			zap.String("job_id", req.JobId),
			zap.String("destination_id", req.DestinationId),
			zap.String("retention_tag", req.RetentionTag),
			zap.Error(err),
		)
		return nil, status.Error(codes.Internal, "failed to update retention tag status")
	}

	s.logger.Info("retention tag status recorded",
		zap.String("job_id", req.JobId),
		zap.String("destination_id", req.DestinationId),
		zap.String("retention_tag", req.RetentionTag),
		zap.String("status", req.Status),
	)

	return &proto.DestinationStatusResponse{Ok: true}, nil
}

// ReportVolumeList receives the Docker volume list from an agent in response
// to a JOB_TYPE_LIST_VOLUMES request sent via StreamJobs. It delivers the
// result to the waiting RequestVolumeList call via the agent manager.
func (s *Server) ReportVolumeList(ctx context.Context, req *proto.VolumeListReport) (*proto.VolumeListResponse, error) {
	if _, err := s.authenticateAgent(ctx, req.AgentId); err != nil {
		return nil, err
	}
	s.agentManager.DeliverVolumeList(req)
	return &proto.VolumeListResponse{Ok: true}, nil
}

// ReportSnapshotBrowse receives the snapshot file listing from an agent in
// response to a JOB_TYPE_LIST_SNAPSHOT_FILES request. It delivers the result
// to the waiting RequestSnapshotBrowse call via the agent manager.
func (s *Server) ReportSnapshotBrowse(ctx context.Context, req *proto.SnapshotBrowseReport) (*proto.SnapshotBrowseResponse, error) {
	if _, err := s.authenticateAgent(ctx, req.AgentId); err != nil {
		return nil, err
	}
	s.agentManager.DeliverSnapshotBrowse(req)
	return &proto.SnapshotBrowseResponse{Ok: true}, nil
}

// UploadSnapshotDownload receives the output of restic dump from an agent in
// response to a JOB_TYPE_DOWNLOAD_SNAPSHOT_FILE request and hands it to the
// HTTP download waiting for it. The handler stays parked while the download
// reads the stream; returning ends the stream, which is how a download the
// browser abandoned stops the dump on the agent.
func (s *Server) UploadSnapshotDownload(stream proto.AgentService_UploadSnapshotDownloadServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if _, err := s.authenticateAgent(stream.Context(), first.AgentId); err != nil {
		return err
	}

	dl := agentmanager.NewSnapshotDownload(first, stream.Recv)
	if !s.agentManager.DeliverSnapshotDownload(dl) {
		return status.Error(codes.NotFound, "no download is waiting for this correlation id")
	}

	select {
	case <-dl.Done():
		return stream.SendAndClose(&proto.SnapshotDownloadAck{})
	case <-stream.Context().Done():
		dl.Close()
		return stream.Context().Err()
	}
}

// ReportSnapshotImport receives the snapshot list from an agent in response to
// a JOB_TYPE_IMPORT_SNAPSHOTS request. It delivers the result to the waiting
// RequestSnapshotImport call via the agent manager.
func (s *Server) ReportSnapshotImport(ctx context.Context, req *proto.SnapshotImportReport) (*proto.SnapshotImportResponse, error) {
	if _, err := s.authenticateAgent(ctx, req.AgentId); err != nil {
		return nil, err
	}
	s.agentManager.DeliverSnapshotImport(req)
	return &proto.SnapshotImportResponse{Ok: true}, nil
}

// ReportForgetPreview receives the result of a JOB_TYPE_FORGET_PREVIEW
// request: what the repository-wide retention pass of a destination would
// keep and remove. It delivers the result to the waiting RequestForgetPreview
// call via the agent manager.
func (s *Server) ReportForgetPreview(ctx context.Context, req *proto.ForgetPreviewReport) (*proto.ForgetPreviewResponse, error) {
	if _, err := s.authenticateAgent(ctx, req.AgentId); err != nil {
		return nil, err
	}
	s.agentManager.DeliverForgetPreview(req)
	return &proto.ForgetPreviewResponse{Ok: true}, nil
}

// ReportSnapshotReconcile receives the authoritative list of snapshot IDs still
// present in a destination's repository, sent by the agent right after the
// retention policy ran. Cached snapshot records for that destination that are
// absent from the list are evicted: this is how the database learns about
// snapshots the backup engine pruned, and it also clears records that
// accumulated before this RPC existed.
//
// The listing is authoritative because a destination maps 1:1 to a repository
// (the repo URL is derived purely from the destination record), so it covers
// every snapshot stored there regardless of which policy or agent produced it.
func (s *Server) ReportSnapshotReconcile(ctx context.Context, req *proto.SnapshotReconcileReport) (*proto.SnapshotReconcileResponse, error) {
	agentID, err := s.authenticateAgent(ctx, req.AgentId)
	if err != nil {
		return nil, err
	}
	destID, err := uuid.Parse(req.DestinationId)
	if err != nil {
		s.logger.Warn("ReportSnapshotReconcile: invalid destination_id",
			zap.String("destination_id", req.DestinationId),
			zap.Error(err),
		)
		return nil, status.Error(codes.InvalidArgument, "invalid destination_id")
	}
	// The reconcile evicts snapshot records, so it must come from the agent
	// that ran a job on this very destination.
	jobID, err := uuid.Parse(req.JobId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid job_id")
	}
	if err := s.authorizeJobDestination(ctx, agentID, jobID, destID); err != nil {
		return nil, err
	}

	// Never treat an empty list as "the repository holds no snapshots". The
	// agent only reports a successful listing, and the backup that triggered it
	// just created a snapshot, so an empty list means something went wrong
	// upstream. Acting on it would wipe every record for this destination.
	if len(req.LiveSnapshotIds) == 0 {
		s.logger.Warn("ReportSnapshotReconcile: empty snapshot list, skipping reconcile",
			zap.String("job_id", req.JobId),
			zap.String("destination_id", req.DestinationId),
		)
		return &proto.SnapshotReconcileResponse{}, nil
	}

	// Take the earlier of the agent's pre-listing timestamp and the server's
	// receive time. An agent clock running ahead would otherwise push the cutoff
	// into the future and evict records for snapshots created after the listing
	// was taken. A clock running behind is harmless: the reconcile is merely
	// more conservative about recent records, and stale ones still match.
	cutoff := time.Now().UTC()
	if req.ListedAt != nil {
		if listedAt := req.ListedAt.AsTime().UTC(); listedAt.Before(cutoff) {
			cutoff = listedAt
		}
	}

	deleted, err := s.snapshotRepo.DeleteStaleByDestination(ctx, destID, req.LiveSnapshotIds, cutoff)
	if err != nil {
		s.logger.Error("ReportSnapshotReconcile: failed to evict stale snapshots",
			zap.String("job_id", req.JobId),
			zap.String("destination_id", req.DestinationId),
			zap.Error(err),
		)
		return nil, status.Error(codes.Internal, "failed to reconcile snapshots")
	}

	if deleted > 0 {
		s.logger.Info("stale snapshot records evicted",
			zap.String("job_id", req.JobId),
			zap.String("destination_id", req.DestinationId),
			zap.Int64("deleted", deleted),
			zap.Int("live", len(req.LiveSnapshotIds)),
		)
	} else {
		s.logger.Debug("snapshot reconcile: no stale records",
			zap.String("destination_id", req.DestinationId),
			zap.Int("live", len(req.LiveSnapshotIds)),
		)
	}

	// The repository size is measured after the prune, so this is the first
	// accurate figure for this run — the destination report sent before
	// retention carries none. Non-fatal.
	if req.RepoSizeBytes > 0 && s.destRepo != nil {
		if err := s.destRepo.UpdateRepoSize(ctx, destID, req.RepoSizeBytes, time.Now().UTC()); err != nil {
			s.logger.Warn("ReportSnapshotReconcile: failed to update destination repo size",
				zap.String("destination_id", req.DestinationId),
				zap.Error(err),
			)
		}
	}

	return &proto.SnapshotReconcileResponse{Deleted: deleted}, nil
}

// ─── Helpers ─────────────────────────────────────────────────────────────────

// parseAgentID parses a string UUID sent by the agent over gRPC into the
// uuid.UUID type used by the repository layer.
func parseAgentID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("invalid agent ID %q: %w", raw, err)
	}
	return id, nil
}

// protoLevelToString converts a proto LogLevel enum to the string values
// accepted by the job_logs_level_check constraint ("info", "warn", "error").
// DEBUG is collapsed to "info" since the DB constraint does not include it.
func protoLevelToString(l proto.LogLevel) string {
	switch l {
	case proto.LogLevel_LOG_LEVEL_WARN:
		return "warn"
	case proto.LogLevel_LOG_LEVEL_ERROR:
		return "error"
	default:
		return "info"
	}
}

// cacheCapabilities stores the agent capabilities reported during Register.
// A nil capabilities pointer is stored as an empty struct so the cache always
// has an entry after a successful registration.
func (s *Server) cacheCapabilities(agentID string, caps *proto.AgentCapabilities) {
	s.capabilitiesMu.Lock()
	defer s.capabilitiesMu.Unlock()
	if caps == nil {
		caps = &proto.AgentCapabilities{}
	}
	s.capabilitiesCache[agentID] = caps
}

// dockerAvailable returns true if the agent advertised Docker support during
// its most recent Register call. Returns false if the agent has not registered
// yet or sent a nil capabilities struct.
func (s *Server) dockerAvailable(agentID string) bool {
	s.capabilitiesMu.Lock()
	defer s.capabilitiesMu.Unlock()
	caps, ok := s.capabilitiesCache[agentID]
	return ok && caps.Docker
}
