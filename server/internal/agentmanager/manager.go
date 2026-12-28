// Package agentmanager maintains the in-memory registry of connected agents.
//
// When an agent connects and opens a StreamJobs stream, the gRPC server
// registers it here. The scheduler uses this registry to dispatch jobs
// to the correct agent by pushing JobAssignment messages onto the open stream.
//
// All state is in-memory and intentionally non-persistent: if the server
// restarts, agents reconnect and re-register automatically via their
// reconnection loop. The persistent agent record (hostname, capabilities, etc.)
// lives in the database and is managed by AgentRepository.
package agentmanager

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"

	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// ErrAgentNotConnected is returned when an operation targets an agent that has
// no active gRPC connection.
var ErrAgentNotConnected = errors.New("agent not connected")

// ErrVolumeListTimeout is returned when the agent does not respond to a
// LIST_VOLUMES request within the deadline.
var ErrVolumeListTimeout = errors.New("volume list request timed out")

// ErrSnapshotBrowseTimeout is returned when the agent does not respond to a
// LIST_SNAPSHOT_FILES request within the deadline.
var ErrSnapshotBrowseTimeout = errors.New("snapshot browse request timed out")

// ErrSnapshotImportTimeout is returned when the agent does not respond to a
// IMPORT_SNAPSHOTS request within the deadline.
var ErrSnapshotImportTimeout = errors.New("snapshot import request timed out")

// ErrForgetPreviewTimeout is returned when the agent does not respond to a
// FORGET_PREVIEW request within the deadline.
var ErrForgetPreviewTimeout = errors.New("forget preview request timed out")

// volumeListTimeout is how long RequestVolumeList waits for the agent to reply.
const volumeListTimeout = 10 * time.Second

// snapshotBrowseTimeout is how long RequestSnapshotBrowse waits for the agent.
// Generous because the first directory expansion loads the repository index,
// which can take minutes on a large remote (e.g. rclone/pCloud) repository.
const snapshotBrowseTimeout = 5 * time.Minute

// snapshotImportTimeout is how long RequestSnapshotImport waits for the agent.
// Matches snapshotBrowseTimeout and the extended HTTP write deadline on the
// import handlers: listing snapshots on a cold remote repository (rclone to a
// cloud provider) plus `restic stats --mode raw-data` routinely takes minutes,
// and a shorter budget makes the request fail while the agent still succeeds —
// its report then arrives with no waiter left and is discarded.
const snapshotImportTimeout = 5 * time.Minute

// forgetPreviewTimeout is how long RequestForgetPreview waits for the agent.
// Matches snapshotImportTimeout: the dry run lists every snapshot of the
// repository, which takes minutes on a cold remote repository.
const forgetPreviewTimeout = 5 * time.Minute

// ConnectedAgent represents an agent that has an active gRPC connection
// and an open StreamJobs stream through which jobs can be dispatched.
type ConnectedAgent struct {
	// ID is the persistent UUIDv7 assigned to this agent by the server
	// on first registration and stored in the database.
	ID string

	// Hostname is stored here for logging and display purposes, avoiding
	// a database lookup every time we need to log agent activity.
	Hostname string

	// ConnectedAt is when this agent established the current connection.
	// Reset on every reconnect — not the same as the DB CreatedAt field.
	ConnectedAt time.Time

	// DockerAvailable mirrors the AgentCapabilities.docker field advertised
	// during Register. Stored here so the REST handler can check it without
	// a database lookup.
	DockerAvailable bool

	// stream is the open server-side StreamJobs stream for this agent.
	// Jobs are dispatched by calling stream.Send(). The stream is closed
	// when the agent disconnects or the context is cancelled.
	stream proto.AgentService_StreamJobsServer

	// sendMu serialises writes on stream: see send. A pointer so the copies
	// handed out by ConnectedAgents share it along with the stream.
	sendMu *sync.Mutex

	// session identifies this connection. See SessionToken.
	session SessionToken

	// closeStream ends the StreamJobs RPC that holds stream, nil for a stream
	// registered without one (tests). Called when the connection is replaced
	// or declared stale: the agent then sees its stream end and reconnects,
	// instead of keeping a stream the server no longer dispatches to.
	closeStream func()
}

// send writes a message on the agent's StreamJobs stream. gRPC forbids
// concurrent SendMsg calls on one stream, while dispatches, cancels and the
// synthetic browse/download requests all send from their own goroutines.
func (a *ConnectedAgent) send(msg *proto.JobAssignment) error {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	return a.stream.Send(msg)
}

// SessionToken identifies a single StreamJobs session of an agent.
//
// It exists because a stream's context can expire long after the agent has
// already reconnected: a laptop coming out of sleep reconnects in about a
// second, while the previous connection is only noticed when TCP dead-peer
// detection fires, minutes later. Register hands out a fresh token per
// connection and the teardown path passes it back, so a late cleanup belonging
// to a superseded session cannot deregister the live agent, mark it offline, or
// interrupt the job it has just started.
type SessionToken uint64

// VolumeListResult carries the outcome of a JOB_TYPE_LIST_VOLUMES request.
type VolumeListResult struct {
	Volumes []*proto.VolumeInfo
	Err     string // non-empty when the agent reported an error
}

// SnapshotBrowseResult carries the outcome of a JOB_TYPE_LIST_SNAPSHOT_FILES request.
type SnapshotBrowseResult struct {
	Entries []*proto.SnapshotFileEntry
	Err     string // non-empty when the agent reported an error
}

// SnapshotImportResult carries the outcome of a JOB_TYPE_IMPORT_SNAPSHOTS request.
type SnapshotImportResult struct {
	Snapshots []*proto.ImportedSnapshotInfo
	// RepoSizeBytes is the real deduplicated repo size reported by the agent
	// (from `restic stats`). Zero when unavailable.
	RepoSizeBytes int64
	Err           string // non-empty when the agent reported an error
}

// ForgetPreviewResult carries the outcome of a JOB_TYPE_FORGET_PREVIEW request.
type ForgetPreviewResult struct {
	Groups    []*proto.ForgetPreviewGroup
	Truncated bool
	Err       string // non-empty when the agent reported an error
}

// Manager is the in-memory registry of currently connected agents.
// It is safe for concurrent use by multiple goroutines (gRPC server +
// scheduler run in separate goroutines).
//
// The zero value is not usable — create instances with New.
type Manager struct {
	mu     sync.RWMutex
	agents map[string]*ConnectedAgent // keyed by agent ID
	// nextSession hands out SessionTokens. Guarded by mu.
	nextSession SessionToken
	logger      *zap.Logger

	// pendingMu protects the pending maps.
	// When a REST handler calls RequestVolumeList / RequestSnapshotBrowse, it
	// registers a channel here. The matching Deliver* method sends on the channel
	// when the agent RPC arrives.
	pendingMu                sync.Mutex
	pendingVolumeLists       map[string]pendingCall[VolumeListResult]     // keyed by correlation ID
	pendingSnapshotBrowses   map[string]pendingCall[SnapshotBrowseResult] // keyed by correlation ID
	pendingSnapshotImports   map[string]pendingCall[SnapshotImportResult] // keyed by correlation ID
	pendingForgetPreviews    map[string]pendingCall[ForgetPreviewResult]  // keyed by correlation ID
	pendingSnapshotDownloads map[string]pendingDownload                   // keyed by correlation ID
}

// pendingCall is a request waiting for its agent's report: the agent it was
// sent to, and the one-slot channel its result is delivered on.
type pendingCall[T any] struct {
	agentID string
	ch      chan T
}

// deliver hands result to the call waiting on correlationID, and reports false
// when none is waiting for it from agentID. The entry is removed before the
// send, so a duplicate report finds nothing and the send to the one-slot
// channel can never block.
func deliver[T any](m *Manager, pending map[string]pendingCall[T], correlationID, agentID string, result T) bool {
	m.pendingMu.Lock()
	defer m.pendingMu.Unlock()

	p, ok := pending[correlationID]
	if !ok || p.agentID != agentID {
		return false
	}
	delete(pending, correlationID)
	p.ch <- result
	return true
}

// New creates a new Manager instance.
func New(logger *zap.Logger) *Manager {
	return &Manager{
		agents:                   make(map[string]*ConnectedAgent),
		pendingVolumeLists:       make(map[string]pendingCall[VolumeListResult]),
		pendingSnapshotBrowses:   make(map[string]pendingCall[SnapshotBrowseResult]),
		pendingSnapshotImports:   make(map[string]pendingCall[SnapshotImportResult]),
		pendingForgetPreviews:    make(map[string]pendingCall[ForgetPreviewResult]),
		pendingSnapshotDownloads: make(map[string]pendingDownload),
		logger:                   logger.Named("agentmanager"),
	}
}

// Register adds an agent to the in-memory registry with its open StreamJobs
// stream. If an agent with the same ID is already registered (e.g. duplicate
// connection before the previous one timed out), the old entry is replaced and
// a warning is logged.
//
// Returns the token identifying this session, which must be handed back to
// Deregister when the stream closes.
//
// Called by the gRPC server when an agent opens a StreamJobs stream.
func (m *Manager) Register(agentID, hostname string, dockerAvailable bool, stream proto.AgentService_StreamJobsServer) SessionToken {
	return m.RegisterStream(agentID, hostname, dockerAvailable, stream, nil)
}

// RegisterStream is Register for the gRPC server, which also hands over
// closeStream, the function that ends the StreamJobs RPC of stream. The
// manager calls it when the connection leaves the registry while its stream
// is still open: replaced by a newer connection, or declared stale by the
// heartbeat watchdog. Without it, such a stream stays open, the agent keeps
// heartbeating, and the server shows it online while it can dispatch it
// nothing.
func (m *Manager) RegisterStream(agentID, hostname string, dockerAvailable bool, stream proto.AgentService_StreamJobsServer, closeStream func()) SessionToken {
	m.mu.Lock()
	defer m.mu.Unlock()

	if old, exists := m.agents[agentID]; exists {
		m.logger.Warn("replacing existing agent connection",
			zap.String("agent_id", agentID),
			zap.String("hostname", hostname),
		)
		if old.closeStream != nil {
			old.closeStream()
		}
	}

	m.nextSession++
	session := m.nextSession

	m.agents[agentID] = &ConnectedAgent{
		ID:              agentID,
		Hostname:        hostname,
		ConnectedAt:     time.Now().UTC(),
		DockerAvailable: dockerAvailable,
		stream:          stream,
		sendMu:          &sync.Mutex{},
		session:         session,
		closeStream:     closeStream,
	}

	m.logger.Info("agent connected",
		zap.String("agent_id", agentID),
		zap.String("hostname", hostname),
		zap.Bool("docker", dockerAvailable),
		zap.Uint64("session", uint64(session)),
		zap.Int("total_connected", len(m.agents)),
	)

	return session
}

// Deregister removes an agent from the in-memory registry, but only if session
// is the one currently registered. It reports whether the removal happened.
//
// A false return means the stream that is tearing down was already superseded by
// a newer connection from the same agent — the caller must then leave the agent
// and its jobs alone. See SessionToken.
//
// Called by the gRPC server when the StreamJobs stream closes.
func (m *Manager) Deregister(agentID string, session SessionToken) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	agent, exists := m.agents[agentID]
	if !exists {
		return false
	}
	if agent.session != session {
		m.logger.Info("ignoring teardown of a superseded agent session",
			zap.String("agent_id", agentID),
			zap.Uint64("closing_session", uint64(session)),
			zap.Uint64("current_session", uint64(agent.session)),
		)
		return false
	}

	delete(m.agents, agentID)

	m.logger.Info("agent disconnected",
		zap.String("agent_id", agentID),
		zap.String("hostname", agent.Hostname),
		zap.Uint64("session", uint64(session)),
		zap.Duration("session_duration", time.Since(agent.ConnectedAt)),
		zap.Int("total_connected", len(m.agents)),
	)

	return true
}

// DeregisterStale removes an agent from the in-memory registry, but only if
// its current connection was already established when the caller started
// deciding to remove it (before). It reports whether the removal happened.
//
// Used by the heartbeat watchdog, which — unlike the gRPC server's own
// StreamJobs teardown — has no session token to check: it decides an agent is
// stale purely from how long ago its last heartbeat arrived, then acts on
// that decision slightly later. Pass the time the watchdog captured at the
// start of that decision (not the heartbeat staleness cutoff, which can be
// minutes in the past and would reject every real stale connection): if the
// agent reconnects in between, its ConnectedAt moves to after that mark, and
// this call must leave the fresh connection and its jobs alone rather than
// ripping out a connection the watchdog never actually observed as stale.
func (m *Manager) DeregisterStale(agentID string, before time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	agent, exists := m.agents[agentID]
	if !exists {
		return false
	}
	if agent.ConnectedAt.After(before) {
		m.logger.Info("ignoring stale-agent deregister: a newer connection exists",
			zap.String("agent_id", agentID),
			zap.Time("connected_at", agent.ConnectedAt),
			zap.Time("before", before),
		)
		return false
	}

	delete(m.agents, agentID)
	// The agent may still hold its stream open (a stall rather than a lost
	// connection): end it, so the agent reconnects with a stream the server
	// dispatches to.
	if agent.closeStream != nil {
		agent.closeStream()
	}

	m.logger.Info("agent disconnected (heartbeat timeout)",
		zap.String("agent_id", agentID),
		zap.String("hostname", agent.Hostname),
		zap.Duration("session_duration", time.Since(agent.ConnectedAt)),
		zap.Int("total_connected", len(m.agents)),
	)

	return true
}

// Dispatch sends a JobAssignment to a specific agent via its open stream.
// Returns an error if the agent is not connected or if the send fails.
//
// Called by the scheduler when it decides a job should run on this agent.
func (m *Manager) Dispatch(agentID string, job *proto.JobAssignment) error {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return ErrAgentNotConnected
	}

	if err := agent.send(job); err != nil {
		return fmt.Errorf("failed to send job %s to agent %s: %w", job.JobId, agentID, err)
	}

	m.logger.Info("job dispatched to agent",
		zap.String("job_id", job.JobId),
		zap.String("agent_id", agentID),
		zap.String("hostname", agent.Hostname),
	)

	return nil
}

// SendCancel sends a JOB_TYPE_CANCEL message to the agent, instructing it to
// abort the job identified by jobID. Returns ErrAgentNotConnected if the agent
// is offline — in that case the caller should only update the DB status.
func (m *Manager) SendCancel(agentID, jobID string) error {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return ErrAgentNotConnected
	}

	if err := agent.send(&proto.JobAssignment{
		JobId: jobID,
		Type:  proto.JobType_JOB_TYPE_CANCEL,
	}); err != nil {
		return fmt.Errorf("failed to send cancel signal for job %s to agent %s: %w", jobID, agentID, err)
	}

	m.logger.Info("cancel signal sent to agent",
		zap.String("job_id", jobID),
		zap.String("agent_id", agentID),
	)
	return nil
}

// IsConnected reports whether an agent with the given ID currently has
// an active connection.
func (m *Manager) IsConnected(agentID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, exists := m.agents[agentID]
	return exists
}

// ConnectedAgentsCount returns the number of currently connected agents.
func (m *Manager) ConnectedAgentsCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.agents)
}

// ConnectedAgents returns a snapshot of all currently connected agents.
// The returned slice is a copy — modifications do not affect the registry.
func (m *Manager) ConnectedAgents() []*ConnectedAgent {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make([]*ConnectedAgent, 0, len(m.agents))
	for _, a := range m.agents {
		cp := *a
		result = append(result, &cp)
	}
	return result
}

// RequestVolumeList sends a JOB_TYPE_LIST_VOLUMES assignment to the agent and
// blocks until the agent responds via ReportVolumeList or the request times out.
//
// correlationID must be unique per call — a UUID is recommended. The agent
// echoes it back in VolumeListReport.correlation_id so the response can be
// matched to this waiting goroutine.
//
// Returns ErrAgentNotConnected if the agent is offline, or ErrVolumeListTimeout
// if the agent does not respond within volumeListTimeout.
func (m *Manager) RequestVolumeList(ctx context.Context, agentID, correlationID string) (VolumeListResult, error) {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return VolumeListResult{}, ErrAgentNotConnected
	}

	// Register the response channel before sending the request to avoid a race
	// where the agent responds before we start listening.
	ch := make(chan VolumeListResult, 1)
	m.pendingMu.Lock()
	m.pendingVolumeLists[correlationID] = pendingCall[VolumeListResult]{agentID: agentID, ch: ch}
	m.pendingMu.Unlock()

	defer func() {
		m.pendingMu.Lock()
		delete(m.pendingVolumeLists, correlationID)
		m.pendingMu.Unlock()
	}()

	// Send the request via the existing StreamJobs stream. The job_id field
	// carries the correlation_id — the agent echoes it back in VolumeListReport.
	assignment := &proto.JobAssignment{
		JobId: correlationID,
		Type:  proto.JobType_JOB_TYPE_LIST_VOLUMES,
	}
	if err := agent.send(assignment); err != nil {
		return VolumeListResult{}, fmt.Errorf("failed to send volume list request to agent %s: %w", agentID, err)
	}

	m.logger.Debug("volume list request sent",
		zap.String("agent_id", agentID),
		zap.String("correlation_id", correlationID),
	)

	// Wait for the agent to respond or the deadline to expire.
	timeout := time.NewTimer(volumeListTimeout)
	defer timeout.Stop()

	select {
	case result := <-ch:
		return result, nil
	case <-timeout.C:
		return VolumeListResult{}, ErrVolumeListTimeout
	case <-ctx.Done():
		return VolumeListResult{}, ctx.Err()
	}
}

// DeliverVolumeList is called by the gRPC server when it receives a
// ReportVolumeList RPC from an agent. It matches the report to the waiting
// RequestVolumeList call via the correlation_id and delivers the result.
//
// A report with no waiter from this agent (the REST request already timed
// out, a duplicate, or another agent's report) is discarded.
func (m *Manager) DeliverVolumeList(report *proto.VolumeListReport) {
	result := VolumeListResult{
		Volumes: report.Volumes,
		Err:     report.Error,
	}
	if !deliver(m, m.pendingVolumeLists, report.CorrelationId, report.AgentId, result) {
		m.logger.Warn("DeliverVolumeList: no waiter for correlation_id from this agent, discarding",
			zap.String("correlation_id", report.CorrelationId),
			zap.String("agent_id", report.AgentId),
		)
	}
}

// RequestSnapshotBrowse sends a JOB_TYPE_LIST_SNAPSHOT_FILES assignment to the
// agent and blocks until the agent responds via ReportSnapshotBrowse or the
// request times out.
//
// payloadJSON is the JSON-encoded browse payload (restic_snapshot_id, repo_password,
// destination). correlationID must be a unique UUID per call.
//
// Returns ErrAgentNotConnected if the agent is offline, or
// ErrSnapshotBrowseTimeout if the agent does not respond within
// snapshotBrowseTimeout.
func (m *Manager) RequestSnapshotBrowse(ctx context.Context, agentID, correlationID string, payloadJSON []byte) (SnapshotBrowseResult, error) {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return SnapshotBrowseResult{}, ErrAgentNotConnected
	}

	ch := make(chan SnapshotBrowseResult, 1)
	m.pendingMu.Lock()
	m.pendingSnapshotBrowses[correlationID] = pendingCall[SnapshotBrowseResult]{agentID: agentID, ch: ch}
	m.pendingMu.Unlock()

	defer func() {
		m.pendingMu.Lock()
		delete(m.pendingSnapshotBrowses, correlationID)
		m.pendingMu.Unlock()
	}()

	assignment := &proto.JobAssignment{
		JobId:   correlationID,
		Type:    proto.JobType_JOB_TYPE_LIST_SNAPSHOT_FILES,
		Payload: payloadJSON,
	}
	if err := agent.send(assignment); err != nil {
		return SnapshotBrowseResult{}, fmt.Errorf("failed to send snapshot browse request to agent %s: %w", agentID, err)
	}

	m.logger.Debug("snapshot browse request sent",
		zap.String("agent_id", agentID),
		zap.String("correlation_id", correlationID),
	)

	timeout := time.NewTimer(snapshotBrowseTimeout)
	defer timeout.Stop()

	select {
	case result := <-ch:
		return result, nil
	case <-timeout.C:
		return SnapshotBrowseResult{}, ErrSnapshotBrowseTimeout
	case <-ctx.Done():
		return SnapshotBrowseResult{}, ctx.Err()
	}
}

// DeliverSnapshotBrowse is called by the gRPC server when it receives a
// ReportSnapshotBrowse RPC from an agent. It matches the report to the waiting
// RequestSnapshotBrowse call via the correlation_id and delivers the result.
func (m *Manager) DeliverSnapshotBrowse(report *proto.SnapshotBrowseReport) {
	result := SnapshotBrowseResult{
		Entries: report.Entries,
		Err:     report.Error,
	}
	if !deliver(m, m.pendingSnapshotBrowses, report.CorrelationId, report.AgentId, result) {
		m.logger.Warn("DeliverSnapshotBrowse: no waiter for correlation_id from this agent, discarding",
			zap.String("correlation_id", report.CorrelationId),
			zap.String("agent_id", report.AgentId),
		)
	}
}

// RequestSnapshotImport sends a JOB_TYPE_IMPORT_SNAPSHOTS assignment to the
// agent and blocks until the agent responds via ReportSnapshotImport or the
// request times out.
//
// payloadJSON is the JSON-encoded import payload (type, repo_url,
// repo_password, env). correlationID must be a unique UUID per call.
//
// Returns ErrAgentNotConnected if the agent is offline, or
// ErrSnapshotImportTimeout if the agent does not respond within
// snapshotImportTimeout.
func (m *Manager) RequestSnapshotImport(ctx context.Context, agentID, correlationID string, payloadJSON []byte) (SnapshotImportResult, error) {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return SnapshotImportResult{}, ErrAgentNotConnected
	}

	ch := make(chan SnapshotImportResult, 1)
	m.pendingMu.Lock()
	m.pendingSnapshotImports[correlationID] = pendingCall[SnapshotImportResult]{agentID: agentID, ch: ch}
	m.pendingMu.Unlock()

	defer func() {
		m.pendingMu.Lock()
		delete(m.pendingSnapshotImports, correlationID)
		m.pendingMu.Unlock()
	}()

	assignment := &proto.JobAssignment{
		JobId:   correlationID,
		Type:    proto.JobType_JOB_TYPE_IMPORT_SNAPSHOTS,
		Payload: payloadJSON,
	}
	if err := agent.send(assignment); err != nil {
		return SnapshotImportResult{}, fmt.Errorf("failed to send snapshot import request to agent %s: %w", agentID, err)
	}

	m.logger.Debug("snapshot import request sent",
		zap.String("agent_id", agentID),
		zap.String("correlation_id", correlationID),
	)

	timeout := time.NewTimer(snapshotImportTimeout)
	defer timeout.Stop()

	select {
	case result := <-ch:
		return result, nil
	case <-timeout.C:
		return SnapshotImportResult{}, ErrSnapshotImportTimeout
	case <-ctx.Done():
		return SnapshotImportResult{}, ctx.Err()
	}
}

// DeliverSnapshotImport is called by the gRPC server when it receives a
// ReportSnapshotImport RPC from an agent. It matches the report to the waiting
// RequestSnapshotImport call via the correlation_id and delivers the result.
func (m *Manager) DeliverSnapshotImport(report *proto.SnapshotImportReport) {
	result := SnapshotImportResult{
		Snapshots:     report.Snapshots,
		RepoSizeBytes: report.RepoSizeBytes,
		Err:           report.Error,
	}
	if !deliver(m, m.pendingSnapshotImports, report.CorrelationId, report.AgentId, result) {
		m.logger.Warn("DeliverSnapshotImport: no waiter for correlation_id from this agent, discarding",
			zap.String("correlation_id", report.CorrelationId),
			zap.String("agent_id", report.AgentId),
		)
	}
}

// RequestForgetPreview sends a JOB_TYPE_FORGET_PREVIEW assignment to the agent
// and blocks until the agent responds via ReportForgetPreview or the request
// times out.
//
// payloadJSON is the JSON-encoded preview payload (destination, repo_password,
// retention, repository). correlationID must be a unique UUID per call.
//
// Returns ErrAgentNotConnected if the agent is offline, or
// ErrForgetPreviewTimeout if the agent does not respond within
// forgetPreviewTimeout.
func (m *Manager) RequestForgetPreview(ctx context.Context, agentID, correlationID string, payloadJSON []byte) (ForgetPreviewResult, error) {
	m.mu.RLock()
	agent, exists := m.agents[agentID]
	m.mu.RUnlock()

	if !exists {
		return ForgetPreviewResult{}, ErrAgentNotConnected
	}

	ch := make(chan ForgetPreviewResult, 1)
	m.pendingMu.Lock()
	m.pendingForgetPreviews[correlationID] = pendingCall[ForgetPreviewResult]{agentID: agentID, ch: ch}
	m.pendingMu.Unlock()

	defer func() {
		m.pendingMu.Lock()
		delete(m.pendingForgetPreviews, correlationID)
		m.pendingMu.Unlock()
	}()

	assignment := &proto.JobAssignment{
		JobId:   correlationID,
		Type:    proto.JobType_JOB_TYPE_FORGET_PREVIEW,
		Payload: payloadJSON,
	}
	if err := agent.send(assignment); err != nil {
		return ForgetPreviewResult{}, fmt.Errorf("failed to send forget preview request to agent %s: %w", agentID, err)
	}

	m.logger.Debug("forget preview request sent",
		zap.String("agent_id", agentID),
		zap.String("correlation_id", correlationID),
	)

	timeout := time.NewTimer(forgetPreviewTimeout)
	defer timeout.Stop()

	select {
	case result := <-ch:
		return result, nil
	case <-timeout.C:
		return ForgetPreviewResult{}, ErrForgetPreviewTimeout
	case <-ctx.Done():
		return ForgetPreviewResult{}, ctx.Err()
	}
}

// DeliverForgetPreview is called by the gRPC server when it receives a
// ReportForgetPreview RPC from an agent. It matches the report to the waiting
// RequestForgetPreview call via the correlation_id and delivers the result.
func (m *Manager) DeliverForgetPreview(report *proto.ForgetPreviewReport) {
	result := ForgetPreviewResult{
		Groups:    report.Groups,
		Truncated: report.Truncated,
		Err:       report.Error,
	}
	if !deliver(m, m.pendingForgetPreviews, report.CorrelationId, report.AgentId, result) {
		m.logger.Warn("DeliverForgetPreview: no waiter for correlation_id from this agent, discarding",
			zap.String("correlation_id", report.CorrelationId),
			zap.String("agent_id", report.AgentId),
		)
	}
}
