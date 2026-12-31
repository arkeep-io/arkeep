// Package executor manages the agent's job queue and dispatches backup jobs
// to the appropriate handlers. It sits between the connection manager (which
// receives job assignments from the server via gRPC) and the restic wrapper,
// docker discovery, and hooks runner (which do the actual work).
//
// The executor runs one job at a time (sequential execution) to avoid
// concurrent restic processes competing for I/O on the same machine.
// The server is aware of this constraint and does not dispatch a second job
// to an agent that already has one running.
//
// Interfaces:
//   - LogSink: implemented by the connection manager, receives log lines
//     produced during execution and forwards them to the server via StreamLogs.
//   - StatusReporter: implemented by the connection manager, receives job
//     lifecycle transitions and forwards them via ReportJobStatus.
package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/docker"
	"github.com/arkeep-io/arkeep/agent/internal/hooks"
	"github.com/arkeep-io/arkeep/agent/internal/mountcheck"
	"github.com/arkeep-io/arkeep/agent/internal/restic"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/repair"
	"github.com/arkeep-io/arkeep/shared/retention"
	"github.com/arkeep-io/arkeep/shared/validation"
)

// LogSink receives log lines produced during job execution and forwards them
// to the server. Implemented by the connection manager.
type LogSink interface {
	SendLog(jobID, level, message string)
}

// StatusReporter receives job lifecycle transitions and forwards them to the
// server. Implemented by the connection manager.
type StatusReporter interface {
	ReportStatus(jobID, status, message string)
	// ReportDestinationResult reports the outcome of a backup to a single
	// destination. Called once per destination after it completes or fails.
	// summary is the restic summary of the snapshot the backup created, nil
	// when it created none. repoSizeBytes is the real deduplicated repo size
	// from `restic stats` (0 when unavailable or on failure).
	ReportDestinationResult(jobID, destinationID, status, snapshotID string, startedAt time.Time, summary *restic.SnapshotSummary, repoSizeBytes int64, errMsg string)
	// ReportCommandSourceResult reports the outcome of one command source's
	// own restic invocation for one destination. Called once per
	// (destination, command source). No repo size: the destination's
	// post-prune repository size is still reported once, by
	// ReportSnapshotReconcile. summary is nil when no snapshot was created.
	ReportCommandSourceResult(jobID, destinationID, sourceName, status, snapshotID string, startedAt time.Time, summary *restic.SnapshotSummary, errMsg string)
	// ReportRetentionTagResult reports the outcome of one restic tag's own
	// forget --prune sweep within a standalone retention job (JOB_TYPE_FORGET,
	// issue #130). Called once per tag. No snapshot/size: a forget never
	// creates a snapshot.
	ReportRetentionTagResult(jobID, destinationID, tag, status string, startedAt time.Time, errMsg string)
	// ReportRestoreTestResult reports the outcome of a restore test
	// (JOB_TYPE_RESTORE_TEST) of one destination: a restoretest.Status, the
	// files and bytes that were restored and checked, and, for any status but
	// passed, the reason.
	ReportRestoreTestResult(jobID, destinationID, status string, startedAt time.Time, files, bytes int64, reason string)
	// ReportSnapshotReconcile sends the authoritative set of snapshot IDs still
	// present in a destination's repository so the server can evict cached
	// records for snapshots the backup engine has pruned. liveIDs must come from
	// an unfiltered listing and must be non-empty; listedAt must be captured
	// before the listing ran. repoSizeBytes is the post-prune repository size
	// from `restic stats` (0 when unavailable).
	// Returns the number of records the server evicted, or 0 on any failure —
	// this is best-effort and never affects the job outcome.
	ReportSnapshotReconcile(jobID, destinationID string, liveIDs []string, listedAt time.Time, repoSizeBytes int64) int64
}

// JobAssignment is the internal representation of a job received from the server.
// Payload is the raw JSON bytes from the proto message — the executor
// deserializes it according to the job type during execution.
type JobAssignment struct {
	JobID    string
	PolicyID string
	Type     proto.JobType
	Payload  []byte
}

// backupPayload mirrors the struct serialized by the server scheduler.
// All credentials arrive already decrypted — the server handles encryption
// at rest, the gRPC channel handles transport security.
type backupPayload struct {
	Sources         string                 `json:"sources"`
	RepoPassword    string                 `json:"repo_password"`
	Destinations    []destinationPayload   `json:"destinations"`
	HookPreBackup   string                 `json:"hook_pre_backup"`
	HookPostBackup  string                 `json:"hook_post_backup"`
	Tags            []string               `json:"tags"`
	ExcludePatterns []string               `json:"exclude_patterns"`
	CommandSources  []commandSourcePayload `json:"command_sources"`
	// ExcludeCaches, ExcludeIfPresent and OneFileSystem are passed to restic
	// as --exclude-caches, --exclude-if-present and --one-file-system.
	ExcludeCaches    bool     `json:"exclude_caches,omitempty"`
	ExcludeIfPresent []string `json:"exclude_if_present,omitempty"`
	OneFileSystem    bool     `json:"one_file_system,omitempty"`
	// LimitUploadKiB and LimitDownloadKiB are the policy's transfer rate
	// limits in KiB/s. Each replaces the agent's default limit for this
	// backup when set; 0 keeps the default.
	LimitUploadKiB   int `json:"limit_upload_kib,omitempty"`
	LimitDownloadKiB int `json:"limit_download_kib,omitempty"`
}

// retentionSweepPayload is the JSON payload for a standalone JOB_TYPE_FORGET
// job (issue #130): one destination, swept independently of any backup job.
// Tags is one entry per policy attached to the destination (its bare
// "policy:<id>" tag) plus one per that policy's command sources
// ("policy:<id>:command:<name>") — built server-side exactly like a backup
// job's Tags/CommandSources, so each pool is pruned with the same
// destination-level keep-* values but never mixed with another pool's
// snapshots (see wrapper.go's buildForgetArgs, unchanged).
type retentionSweepPayload struct {
	Destination  destinationPayload `json:"destination"`
	RepoPassword string             `json:"repo_password"`
	Retention    retentionPayload   `json:"retention"`
	Tags         []string           `json:"tags"`
	// Repository is the repository-wide pass of a destination whose
	// retention scope is the whole repository (issue #559), run after the
	// per-tag passes. nil for the default scope.
	Repository *retention.RepositorySweep `json:"repository,omitempty"`
}

// checkPayload is the JSON payload for a JOB_TYPE_VERIFY job (issue #307): a
// restic check of one destination. Must match server/internal/checkscheduler's
// identical type field-for-field.
type checkPayload struct {
	Destination   destinationPayload `json:"destination"`
	RepoPassword  string             `json:"repo_password"`
	Mode          string             `json:"mode"`
	SubsetPercent int                `json:"subset_percent"`
	// RollingPart of RollingParts is the part of the pack data a "rolling"
	// check reads.
	RollingPart  int `json:"rolling_part,omitempty"`
	RollingParts int `json:"rolling_parts,omitempty"`
}

// repairPayload mirrors the struct serialized by the server for a repair job
// (ADR 0026): one restic repair command against one destination.
type repairPayload struct {
	Destination  destinationPayload `json:"destination"`
	RepoPassword string             `json:"repo_password"`
	Repair       repair.Params      `json:"repair"`
}

// restorePayload mirrors the struct serialized by the server snapshot handler.
// All credentials arrive already decrypted.
type restorePayload struct {
	ResticSnapshotID string             `json:"restic_snapshot_id"`
	RepoPassword     string             `json:"repo_password"`
	TargetPath       string             `json:"target_path"`
	IncludePaths     []string           `json:"include_paths,omitempty"`
	Destination      destinationPayload `json:"destination"`
}

type destinationPayload struct {
	DestinationID string            `json:"destination_id"`
	Type          string            `json:"type"`
	RepoURL       string            `json:"repo_url"`
	Credentials   string            `json:"credentials"`
	Config        string            `json:"config"`
	Env           map[string]string `json:"env"`
	Priority      int               `json:"priority"`
	// RepoMustExist is set once the server knows the repository exists: the
	// backup must not create it again (restic.Destination.MustExist).
	RepoMustExist bool `json:"repo_must_exist"`
}

type retentionPayload struct {
	Last    int `json:"last"`
	Hourly  int `json:"hourly"`
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
	Yearly  int `json:"yearly"`
}

// commandSourcePayload mirrors the struct of the same name in the server
// scheduler: one command-type source, backed up via its own restic
// backup --stdin-from-command invocation.
type commandSourcePayload struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Tags    []string `json:"tags"`
}

type hookPayload struct {
	Name        string   `json:"name"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	TimeoutSecs int      `json:"timeout_secs"`
}

// logLabel names the hook for the job log by its name only: job logs are
// readable by every user, and a hook's command line often carries
// credentials (a database password, for instance).
func (h *hookPayload) logLabel(kind string) string {
	if h.Name == "" {
		return kind + " hook"
	}
	return fmt.Sprintf("%s hook %q", kind, h.Name)
}

// queueSize is the maximum number of jobs that can be buffered in the channel
// while waiting to be executed. Jobs beyond this limit are rejected — the
// server will retry them on the next reconnect via DispatchPending.
const queueSize = 16

// dockerAPI is the part of the Docker client the executor uses. It is an
// interface so tests can substitute a fake.
type dockerAPI interface {
	InspectVolume(ctx context.Context, name string) (*docker.VolumeInfo, error)
	ListRunningContainerVolumes(ctx context.Context) ([]docker.RunningContainerVolumes, error)
	VolumesRoot(ctx context.Context) (string, error)
}

// Executor receives job assignments, queues them, and executes them one at a
// time using the restic wrapper, docker client, and hooks runner.
type Executor struct {
	wrapper        *restic.Wrapper
	docker         dockerAPI // nil if Docker is unavailable on this host
	dockerVolRoot  string    // where Docker keeps named volumes when the daemon cannot tell; defaultDockerVolRoot except in tests
	hooks          *hooks.Runner
	queue          chan JobAssignment
	logger         *zap.Logger
	dockerHostRoot string // resolved by main.go: /hostfs when inside Docker, empty for native deployments, or user-supplied override
	hostname       string // passed to restic as --host; resolved by main.go (host's name, not the container ID)

	// selfContainerID is the ID (or short-ID prefix) of the container the
	// agent runs in; "" for a native agent or when it cannot be told.
	selfContainerID string

	// checkEphemeral makes backups refuse a local destination that is not on
	// a bind mount or a volume (see CheckEphemeralLocalDestinations).
	// mountinfoPath is where the mounts are read, mountcheck.ProcMountInfo
	// except in tests.
	checkEphemeral bool
	mountinfoPath  string

	// restoreTestDir is the folder restore tests restore into (see
	// SetRestoreTestDir). freeSpace is diskFree except in tests.
	restoreTestDir string
	freeSpace      func(dir string) (uint64, error)

	// cancelledMu protects cancelled — jobs marked for cancellation before
	// they are dequeued. Populated by Cancel() when a job is still queued.
	cancelledMu sync.Mutex
	cancelled   map[string]bool

	// runningMu protects runningCancel — the cancel func for the job currently
	// being executed. Cancel() calls it directly when a job is in flight.
	runningMu     sync.Mutex
	runningCancel map[string]context.CancelCauseFunc

	// jobsMu protects jobs — the IDs of the jobs queued or running here. The
	// server sends its pending jobs again when the stream reconnects, and
	// those already queued here must not run twice.
	jobsMu sync.Mutex
	jobs   map[string]bool
}

// errCancelledByServer is the cause of a job context cancelled by Cancel, as
// opposed to the agent's own context ending when it shuts down.
var errCancelledByServer = errors.New("cancel requested by the server")

// cancelReason says why the job context ctx ended, for the job log and the
// status message: a cancel from the server (a user, or the queue timeout), or
// the agent shutting down.
func cancelReason(ctx context.Context) string {
	if errors.Is(context.Cause(ctx), errCancelledByServer) {
		return errCancelledByServer.Error()
	}
	return "agent shutting down"
}

// ErrQueueFull is returned by Enqueue when the job queue has no room left.
var ErrQueueFull = errors.New("the agent's job queue is full")

// New creates a new Executor. dockerClient may be nil — if it is, any job
// that requires Docker volume discovery will fail gracefully.
// dockerHostRoot is resolved by main.go (defaults to /hostfs inside Docker,
// empty for native deployments, or the user-supplied --docker-host-root value):
// when non-empty, local destination paths and restore targets entered by the
// user are automatically translated so they resolve inside the container.
// hostname is stamped on every backup snapshot (restic --host); empty leaves
// restic's own default.
func New(
	wrapper *restic.Wrapper,
	dockerClient *docker.Client,
	hooksRunner *hooks.Runner,
	logger *zap.Logger,
	dockerHostRoot string,
	hostname string,
) *Executor {
	e := &Executor{
		wrapper:        wrapper,
		dockerVolRoot:  defaultDockerVolRoot,
		hooks:          hooksRunner,
		queue:          make(chan JobAssignment, queueSize),
		logger:         logger.Named("executor"),
		dockerHostRoot: dockerHostRoot,
		hostname:       hostname,
		mountinfoPath:  mountcheck.ProcMountInfo,
		freeSpace:      diskFree,
		cancelled:      make(map[string]bool),
		runningCancel:  make(map[string]context.CancelCauseFunc),
		jobs:           make(map[string]bool),
	}
	// Assign only a non-nil client: a nil *docker.Client stored in the
	// interface would make every e.docker == nil check false.
	if dockerClient != nil {
		e.docker = dockerClient
	}
	// Inside Docker, the agent's own bind mounts are not a running
	// container's data to protect (see buildInPlaceExcludes).
	if dockerHostRoot != "" {
		e.selfContainerID = docker.SelfContainerID()
	}
	return e
}

// CheckEphemeralLocalDestinations makes backups refuse a local destination
// that is on the container's own writable layer or on a tmpfs: writing there
// succeeds, and the repository is lost when the container is recreated.
// main.go enables it when the agent runs in a container, unless
// ARKEEP_ALLOW_EPHEMERAL_LOCAL_DESTINATION is set.
func (e *Executor) CheckEphemeralLocalDestinations() {
	e.checkEphemeral = true
}

// ephemeralDestinationError returns why a backup to the local repository repo
// (translated from originalURL) must fail, or "" when it is on persistent
// storage or the check does not apply. When the mounts cannot be read it logs
// a warning and lets the backup run: the check must never be the reason a
// backup fails on a setup it cannot see.
func (e *Executor) ephemeralDestinationError(repo, originalURL string, log func(level, msg string)) string {
	if !e.checkEphemeral {
		return ""
	}
	kind, err := mountcheck.Ephemeral(e.mountinfoPath, repo)
	if err != nil {
		log("warn", fmt.Sprintf("could not tell whether local path %q is on a bind mount or a volume, backing up anyway: %v", repo, err))
		return ""
	}
	if kind == "" {
		return ""
	}
	path := fmt.Sprintf("%q", repo)
	if repo != originalURL {
		path = fmt.Sprintf("%q (translated from %q via ARKEEP_DOCKER_HOST_ROOT=%q)", repo, originalURL, e.dockerHostRoot)
	}
	msg := fmt.Sprintf(
		"local path %s is on %s, not on a bind mount or a volume: the repository would be lost when the container is recreated — "+
			"mount persistent storage at that path (e.g. -v /srv/arkeep-backups:%s, or a named volume); "+
			"in the Home Assistant app use a folder under /share or /media",
		path, kind, repo,
	)
	if _, err := os.Stat(filepath.Join(repo, "config")); err == nil {
		msg += ". The snapshots already in it can still be restored until the container is recreated: copy the repository to persistent storage now"
	}
	return msg + ". To back up there anyway, set ARKEEP_ALLOW_EPHEMERAL_LOCAL_DESTINATION=true"
}

// TranslateLocalPath applies the same host-path translation used for backup
// and restore local destinations (see translateLocalPath). Exported so
// connection.Manager can apply it to the detect/import and browse RPC paths,
// which build a restic.Destination directly from the server-supplied config
// instead of going through Execute — without this, those two paths check a
// different actual filesystem location than a real backup on the same
// destination would.
func (e *Executor) TranslateLocalPath(path string) string {
	return translateLocalPath(path, e.dockerHostRoot)
}

// translateLocalPath maps a user-provided filesystem path to the corresponding
// container-accessible path when dockerHostRoot is set.
//
// Examples (hostRoot = "/hostfs"):
//
//	/home/user/backups         → /hostfs/home/user/backups
//	C:/Users/Filippo/Downloads → /hostfs/c/Users/Filippo/Downloads
//	C:\Users\Filippo\Downloads → /hostfs/c/Users/Filippo/Downloads
//
// If hostRoot is empty the path is returned unchanged (non-Docker deployments).
func translateLocalPath(path, hostRoot string) string {
	if hostRoot == "" {
		return path
	}
	// Already under the host root — avoid double-translation.
	if strings.HasPrefix(filepath.ToSlash(path), filepath.ToSlash(hostRoot)+"/") {
		return path
	}
	// Windows-style path: C:\… or C:/…
	if len(path) >= 2 && path[1] == ':' {
		drive := strings.ToLower(string(path[0]))
		// Use strings.ReplaceAll instead of filepath.ToSlash: filepath.ToSlash is a
		// no-op on Linux (it only converts the OS-native separator), so Windows paths
		// with backslashes sent from the GUI would not be normalised when the agent
		// runs in a Linux container.
		rest := strings.ReplaceAll(path[2:], "\\", "/") // strip drive letter + colon, normalise separators
		if !strings.HasPrefix(rest, "/") {
			rest = "/" + rest
		}
		return filepath.Join(hostRoot, drive+rest)
	}
	// Unix absolute path.
	if strings.HasPrefix(path, "/") {
		return filepath.Join(hostRoot, path)
	}
	// Relative path — no translation.
	return path
}

// translateExcludePatterns maps the absolute restic --exclude patterns of a
// policy to the container-accessible paths, as resolveSources does for the
// sources. restic anchors a pattern starting with "/" to the absolute path of
// the file, so "/home/user/.cache" never matches "/hostfs/home/user/.cache".
// Relative patterns ("**/tmp", "*.log") match at any depth and are left as
// they are, and a leading "!" (restic's negation) is kept.
//
// Unix patterns are prefixed rather than passed through translateLocalPath:
// filepath.Join would clean the pattern and drop a trailing slash.
func translateExcludePatterns(patterns []string, hostRoot string) []string {
	if hostRoot == "" {
		return patterns
	}
	out := make([]string, len(patterns))
	for i, p := range patterns {
		neg := ""
		if strings.HasPrefix(p, "!") {
			neg, p = "!", p[1:]
		}
		if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, strings.TrimSuffix(hostRoot, "/")+"/") {
			p = strings.TrimSuffix(hostRoot, "/") + p
		} else {
			p = translateLocalPath(p, hostRoot)
		}
		out[i] = neg + p
	}
	return out
}

// liveSnapshotIDs extracts the full snapshot IDs from a repository listing.
// Entries with an empty ID are skipped: the server treats the returned set as
// authoritative and evicts everything outside it, so a malformed entry must
// never widen it.
func liveSnapshotIDs(snapshots []restic.SnapshotInfo) []string {
	ids := make([]string, 0, len(snapshots))
	for _, s := range snapshots {
		if s.ID != "" {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// ensureWritableDir ensures dir exists and is writable.
//
// Unlike os.MkdirAll alone, this function avoids false failures on setups
// where intermediate path components exist but are read-only (e.g. Unraid
// with -v /:/hostfs:ro plus -v /mnt/user:/hostfs/mnt/user:rw: /hostfs/mnt
// is read-only but /hostfs/mnt/user/Arkeep is writable). It only calls
// MkdirAll when the directory is absent, then probes writability with a
// temporary file on the leaf directory itself.
func ensureWritableDir(dir string) error {
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".arkeep-write-test-*")
	if err != nil {
		return err
	}
	_ = tmp.Close()
	_ = os.Remove(tmp.Name())
	return nil
}

// Run starts the worker loop. It blocks until ctx is cancelled, processing
// one job at a time from the queue.
// sink and reporter are provided here (not at construction) so they can be
// the connection manager itself, which is created after the executor.
func (e *Executor) Run(ctx context.Context, sink LogSink, reporter StatusReporter) {
	e.logger.Info("executor started")
	for {
		select {
		case <-ctx.Done():
			e.logger.Info("executor stopped")
			return
		case job := <-e.queue:
			e.run(ctx, job, sink, reporter)
		}
	}
}

// run handles one dequeued job, then forgets it, so the server can send it
// again later (a resumed backup keeps its job ID).
func (e *Executor) run(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	defer func() {
		e.jobsMu.Lock()
		delete(e.jobs, job.JobID)
		e.jobsMu.Unlock()
		// A cancel that arrived after the check below, but before the job
		// registered its context, would otherwise stay marked forever.
		e.cancelledMu.Lock()
		delete(e.cancelled, job.JobID)
		e.cancelledMu.Unlock()
	}()
	// If Cancel() was called while this job was still queued, skip execution
	// and immediately report cancelled.
	e.cancelledMu.Lock()
	if e.cancelled[job.JobID] {
		delete(e.cancelled, job.JobID)
		e.cancelledMu.Unlock()
		e.logger.Info("job cancelled before execution", zap.String("job_id", job.JobID))
		reporter.ReportStatus(job.JobID, "cancelled", "job cancelled before execution started")
		return
	}
	e.cancelledMu.Unlock()
	e.execute(ctx, job, sink, reporter)
}

// Enqueue adds a job to the queue. Returns an error if the queue is full.
// Non-blocking — the caller should log and discard rejected jobs; the server
// will retry via DispatchPending on the next reconnect.
func (e *Executor) Enqueue(job JobAssignment) error {
	e.jobsMu.Lock()
	defer e.jobsMu.Unlock()
	// A job already queued or running here was sent again after the stream
	// reconnected: running it twice would repeat its hooks and backups.
	if e.jobs[job.JobID] {
		e.logger.Info("job already queued or running, ignoring it", zap.String("job_id", job.JobID))
		return nil
	}
	select {
	case e.queue <- job:
		e.jobs[job.JobID] = true
		e.logger.Info("job enqueued",
			zap.String("job_id", job.JobID),
			zap.String("policy_id", job.PolicyID),
			zap.String("type", job.Type.String()),
		)
		return nil
	default:
		return fmt.Errorf("%w (%d jobs waiting): job not run", ErrQueueFull, queueSize)
	}
}

// execute routes a job to the appropriate handler based on its type.
// It creates a per-job context so the job can be cancelled independently
// of the executor's lifetime context.
func (e *Executor) execute(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	jobCtx, cancel := context.WithCancelCause(ctx)
	e.runningMu.Lock()
	e.runningCancel[job.JobID] = cancel
	e.runningMu.Unlock()
	defer func() {
		cancel(nil)
		e.runningMu.Lock()
		delete(e.runningCancel, job.JobID)
		e.runningMu.Unlock()
	}()

	switch job.Type {
	case proto.JobType_JOB_TYPE_RESTORE:
		e.executeRestore(jobCtx, job, sink, reporter)
	case proto.JobType_JOB_TYPE_FORGET:
		e.executeRetention(jobCtx, job, sink, reporter)
	case proto.JobType_JOB_TYPE_VERIFY:
		e.executeCheck(jobCtx, job, sink, reporter)
	case proto.JobType_JOB_TYPE_REPAIR:
		e.executeRepair(jobCtx, job, sink, reporter)
	case proto.JobType_JOB_TYPE_RESTORE_TEST:
		e.executeRestoreTest(jobCtx, job, sink, reporter)
	default:
		// JOB_TYPE_BACKUP and unspecified types all run the backup handler.
		e.executeBackup(jobCtx, job, sink, reporter)
	}
}

// Cancel aborts the job with the given ID. If the job is currently executing,
// its context is cancelled immediately. If the job is still queued, it is
// marked so the worker loop skips it and reports cancelled status.
func (e *Executor) Cancel(jobID string) {
	// Check if it is currently executing.
	e.runningMu.Lock()
	if cancel, ok := e.runningCancel[jobID]; ok {
		cancel(errCancelledByServer)
		e.runningMu.Unlock()
		e.logger.Info("cancel signal sent to running job", zap.String("job_id", jobID))
		return
	}
	e.runningMu.Unlock()

	// Otherwise mark it for pre-execution cancellation, if it is queued here.
	// The server also cancels pending jobs it may not have sent yet: marking
	// those would keep their IDs forever, since no run would clear them.
	e.jobsMu.Lock()
	queued := e.jobs[jobID]
	e.jobsMu.Unlock()
	if !queued {
		e.logger.Info("cancel for a job not queued here, ignoring it", zap.String("job_id", jobID))
		return
	}
	e.cancelledMu.Lock()
	e.cancelled[jobID] = true
	e.cancelledMu.Unlock()
	e.logger.Info("job marked for cancellation (queued)", zap.String("job_id", jobID))
}

// executeBackup runs a single backup job to completion.
//
// Execution sequence:
//  1. Deserialize payload
//  2. Report status "running"
//  3. Resolve docker-volume:// sources to host mountpoints
//  4. Run pre-backup hook (abort on failure)
//  5. For each destination: run restic backup, stream progress
//  6. Run post-backup hook (non-fatal, always runs)
//  7. Report status "succeeded" or "failed"
func (e *Executor) executeBackup(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	fail := func(msg string) {
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
	}

	// --- 1. Deserialize payload ---
	var payload backupPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		fail(fmt.Sprintf("failed to deserialize job payload: %v", err))
		return
	}

	// --- 2. Report running ---
	reporter.ReportStatus(job.JobID, "running", "starting backup")
	log("info", "backup started")

	// --- 3. Resolve sources ---
	sources, skipped, err := e.resolveSources(ctx, payload.Sources, log)
	if err != nil {
		fail(fmt.Sprintf("failed to resolve backup sources: %v", err))
		return
	}
	if len(sources) == 0 && len(payload.CommandSources) == 0 {
		fail("no accessible backup sources: all docker-volume mountpoints are unreachable on this host. " +
			"If running a native agent on Windows, Docker volume paths are not directly accessible. " +
			"Use the Docker-based agent deployment to back up Docker volumes.")
		return
	}
	log("info", fmt.Sprintf("resolved %d source(s), %d command source(s)", len(sources), len(payload.CommandSources)))

	// runPostHook runs the post-backup hook. Once the job reaches its hooks it
	// runs on every way out — a failing pre-backup hook, a failed backup, a
	// cancel, the agent shutting down — because a pre-backup hook that stops
	// a service (docker stop db) relies on it to start the service again. It
	// runs on a context detached from the job's, which is already cancelled
	// in the last two cases; the hook's own timeout still bounds it.
	runPostHook := func() {
		if payload.HookPostBackup == "" {
			return
		}
		hook, err := e.resolveHook(ctx, payload.HookPostBackup)
		if err != nil {
			log("warn", fmt.Sprintf("failed to resolve post-backup hook: %v", err))
			return
		}
		log("info", "running "+hook.logLabel("post-backup"))
		result, err := e.hooks.Run(context.WithoutCancel(ctx), hook.Command, hook.Args, time.Duration(hook.TimeoutSecs)*time.Second)
		if result.Output != "" {
			log("info", "post-backup hook output: "+result.Output)
		}
		if err != nil {
			log("warn", fmt.Sprintf("post-backup hook failed (exit %d): %v", result.ExitCode, err))
		}
	}

	// --- 4. Pre-backup hook ---
	if payload.HookPreBackup != "" {
		hook, err := e.resolveHook(ctx, payload.HookPreBackup)
		if err != nil {
			runPostHook()
			fail(fmt.Sprintf("failed to resolve pre-backup hook: %v", err))
			return
		}
		log("info", "running "+hook.logLabel("pre-backup"))

		result, err := e.hooks.Run(ctx, hook.Command, hook.Args, time.Duration(hook.TimeoutSecs)*time.Second)

		if result.Output != "" {
			log("info", "pre-backup hook output: "+result.Output)
		}
		if err != nil {
			runPostHook()
			fail(fmt.Sprintf("pre-backup hook failed (exit %d): %v", result.ExitCode, err))
			return
		}
	}

	// --- 5. Backup to each destination ---
	backupFailed := false
	for _, dest := range payload.Destinations {
		// Stop immediately if the job was cancelled or the agent is shutting down.
		if ctx.Err() != nil {
			break
		}

		if dest.RepoURL == "" {
			errMsg := fmt.Sprintf("destination %s has empty repo_url; check its configuration", dest.DestinationID)
			log("error", errMsg)
			reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", "", time.Now().UTC(), nil, 0, errMsg)
			backupFailed = true
			continue
		}

		log("info", fmt.Sprintf("backing up to destination %s (type: %s)", dest.DestinationID, dest.Type))

		// Record the start time before invoking restic so the server can persist
		// an accurate started_at on the JobDestination row.
		destStartedAt := time.Now().UTC()

		// For local destinations, translate the user-provided path to the
		// container-accessible path (when ARKEEP_DOCKER_HOST_ROOT is set), then
		// ensure the directory exists and is writable before handing off to
		// restic. This produces a clear, actionable error instead of the
		// cryptic "permission denied" from restic internals.
		if dest.Type == "local" {
			originalURL := dest.RepoURL
			dest.RepoURL = translateLocalPath(dest.RepoURL, e.dockerHostRoot)
			if dest.RepoURL != originalURL {
				log("debug", fmt.Sprintf("translated local path %q → %q (ARKEEP_DOCKER_HOST_ROOT=%q)", originalURL, dest.RepoURL, e.dockerHostRoot))
			}
			// A repository that must exist is never recreated, so neither is
			// its directory: ensureWritableDir would create a missing one.
			if _, statErr := os.Stat(dest.RepoURL); dest.RepoMustExist && os.IsNotExist(statErr) {
				errMsg := restic.RepositoryNotFoundError(dest.RepoURL).Error()
				log("error", fmt.Sprintf("backup to destination %s failed: %s", dest.DestinationID, errMsg))
				reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", "", destStartedAt, nil, 0, errMsg)
				backupFailed = true
				continue
			}
			// Before ensureWritableDir, which would create the directory on
			// the container's layer.
			if errMsg := e.ephemeralDestinationError(dest.RepoURL, originalURL, log); errMsg != "" {
				log("error", fmt.Sprintf("backup to destination %s failed: %s", dest.DestinationID, errMsg))
				reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", "", destStartedAt, nil, 0, errMsg)
				backupFailed = true
				continue
			}
			if err := ensureWritableDir(dest.RepoURL); err != nil {
				var errMsg string
				if e.dockerHostRoot == "" {
					errMsg = fmt.Sprintf(
						"local path %q is not writable: %v — "+
							"running without ARKEEP_DOCKER_HOST_ROOT: if this agent is inside Docker, "+
							"set ARKEEP_DOCKER_HOST_ROOT=/hostfs and mount the backup share "+
							"(e.g. -v /mnt/user:/hostfs/mnt/user:rw), or mount the full host root "+
							"(-v /:/hostfs:ro on Linux); or set PUID/PGID to match the directory owner",
						dest.RepoURL, err,
					)
				} else {
					errMsg = fmt.Sprintf(
						"local path %q is not writable (translated from %q via ARKEEP_DOCKER_HOST_ROOT=%q): %v — "+
							"verify the share is mounted at the expected container path and is writable, "+
							"or set PUID/PGID to match the directory owner",
						dest.RepoURL, originalURL, e.dockerHostRoot, err,
					)
				}
				log("error", fmt.Sprintf("backup to destination %s failed: %s", dest.DestinationID, errMsg))
				reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", "", destStartedAt, nil, 0, errMsg)
				backupFailed = true
				continue
			}
		}

		d := restic.Destination{
			Type:      restic.DestinationType(dest.Type),
			RepoURL:   dest.RepoURL,
			Password:  payload.RepoPassword,
			Env:       dest.Env,
			MustExist: dest.RepoMustExist,
			Limits:    restic.Limits{UploadKiB: payload.LimitUploadKiB, DownloadKiB: payload.LimitDownloadKiB},
		}

		onProgress := func(ev restic.ProgressEvent) error {
			if data, err := json.Marshal(ev); err == nil {
				sink.SendLog(job.JobID, "info", string(data))
			}
			return nil
		}

		// Set once any restic invocation for this destination succeeds; the
		// post-backup stats/snapshots calls below only make sense then.
		destSucceeded := false

		if len(sources) > 0 {
			opts := restic.BackupOptions{
				Sources:          sources,
				Tags:             payload.Tags,
				ExcludePatterns:  translateExcludePatterns(payload.ExcludePatterns, e.dockerHostRoot),
				ExcludeCaches:    payload.ExcludeCaches,
				ExcludeIfPresent: payload.ExcludeIfPresent,
				OneFileSystem:    payload.OneFileSystem,
				Host:             e.hostname,
			}

			result, err := e.wrapper.Backup(ctx, d, opts, onProgress)
			if errors.Is(err, restic.ErrIncompleteSnapshot) {
				// restic exited 3: the snapshot exists, but some files could not
				// be read. The destination stays failed so that someone looks at
				// it, but the snapshot ID and summary are reported, so the server
				// records the snapshot and knows the repository exists (R-12,
				// R-16): an unmounted disk later is not taken for a new repository.
				destSucceeded = true
				log("error", fmt.Sprintf("backup to destination %s incomplete: %v", dest.DestinationID, err))
				reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", result.SnapshotID,
					destStartedAt, &result.Summary, 0, err.Error())
				backupFailed = true
			} else if err != nil {
				errMsg := fmt.Sprintf("backup to destination %s failed: %v", dest.DestinationID, err)
				log("error", errMsg)
				reporter.ReportDestinationResult(job.JobID, dest.DestinationID, "failed", "", destStartedAt, nil, 0, err.Error())
				backupFailed = true
			} else {
				destSucceeded = true
				log("info", fmt.Sprintf("backup to destination %s completed (snapshot: %s, added: %d bytes)",
					dest.DestinationID, result.SnapshotID, result.Summary.AddedBytes()))

				// Repository size is left at 0 here and reported after the Stats
				// call at the end of this destination's processing instead (see
				// below), which reflects whatever the standalone retention
				// scheduler has pruned by the time it runs — retention is no
				// longer tied to this backup (issue #130).
				reporter.ReportDestinationResult(
					job.JobID,
					dest.DestinationID,
					"succeeded",
					result.SnapshotID,
					destStartedAt,
					&result.Summary,
					0,
					"",
				)
			}
		}

		// Each command source is its own restic invocation: restic executes
		// the command itself and streams its stdout straight into the
		// repository, so nothing is ever written to a temp file on this
		// host. One snapshot each, under its own tag (cs.Tags) — the
		// standalone retention scheduler sweeps it independently (issue #130).
		cmdFailed := false
		for _, cs := range payload.CommandSources {
			if ctx.Err() != nil {
				break
			}
			cmdStartedAt := time.Now().UTC()
			res, err := e.wrapper.BackupFromCommand(ctx, d, restic.StdinBackupOptions{
				Command:  cs.Command,
				Filename: cs.Name,
				Tags:     cs.Tags,
				Host:     e.hostname,
			}, onProgress)
			if err != nil {
				// A non-zero exit from the command cancels the backup — restic
				// never stores a partial dump.
				errMsg := fmt.Sprintf("command source %q to destination %s failed: %v", cs.Name, dest.DestinationID, err)
				log("error", errMsg)
				reporter.ReportCommandSourceResult(job.JobID, dest.DestinationID, cs.Name, "failed", "", cmdStartedAt, nil, err.Error())
				cmdFailed = true
				backupFailed = true
				continue
			}

			destSucceeded = true
			log("info", fmt.Sprintf("command source %q to destination %s completed (snapshot: %s, added: %d bytes)",
				cs.Name, dest.DestinationID, res.SnapshotID, res.Summary.AddedBytes()))
			reporter.ReportCommandSourceResult(job.JobID, dest.DestinationID, cs.Name, "succeeded", res.SnapshotID, cmdStartedAt, &res.Summary, "")
		}

		// With no regular sources, nothing above reports this destination, so
		// its job_destinations row would stay 'pending' forever. Report the
		// aggregate of its command sources here; the per-source detail lives
		// in job_destination_commands.
		if len(sources) == 0 {
			st, errMsg := "succeeded", ""
			if cmdFailed {
				st, errMsg = "failed", "one or more command sources failed"
			}
			reporter.ReportDestinationResult(job.JobID, dest.DestinationID, st, "", destStartedAt, nil, 0, errMsg)
		}

		// Nothing reached the repository, so it is most likely unreachable or
		// misconfigured: stats/snapshots against it would only sit in restic's
		// backend retry loop for minutes, keeping the job "running" long after
		// this destination was already reported as failed.
		if !destSucceeded {
			continue
		}

		// Capture the repository's real deduplicated size for per-destination
		// usage reporting. Non-fatal: the backup already succeeded, so a stats
		// failure just leaves the size unreported (0).
		var repoSizeBytes int64
		if stats, statsErr := e.wrapper.Stats(ctx, d); statsErr != nil {
			log("warn", fmt.Sprintf("could not read repository size for destination %s: %v", dest.DestinationID, statsErr))
		} else {
			repoSizeBytes = restic.ClampInt64(stats.TotalSize)
		}

		// Reconcile the server's cached snapshot list against the repository, so
		// records for snapshots pruned elsewhere stop being offered as restore
		// points — retention is no longer tied to this backup (issue #130), it
		// runs independently via the standalone retention scheduler; the
		// repository may also be pruned by hand.
		//
		// The listing MUST stay unfiltered — no --tag/--host/--path. The server
		// treats it as authoritative for EVERY snapshot in this repository, so a
		// filtered listing here would make it evict other policies' valid rows.
		//
		// Non-fatal: the backup already succeeded, so a listing failure just
		// leaves stale records for the next run to clear.
		listedAt := time.Now().UTC()
		if snaps, listErr := e.wrapper.Snapshots(ctx, d); listErr != nil {
			log("warn", fmt.Sprintf("could not list snapshots for destination %s: %v", dest.DestinationID, listErr))
		} else if liveIDs := liveSnapshotIDs(snaps); len(liveIDs) > 0 {
			removed := reporter.ReportSnapshotReconcile(job.JobID, dest.DestinationID, liveIDs, listedAt, repoSizeBytes)
			if removed > 0 {
				log("info", fmt.Sprintf("removed %d stale snapshot record(s) for destination %s "+
					"(no longer present in the repository)", removed, dest.DestinationID))
			}
		}
	}

	// If the context was cancelled (a cancel from the server, or the agent
	// shutting down), the job was interrupted.
	// Report it as cancelled so the UI shows the right state. The server-side
	// orphan recovery will also mark it failed if this report doesn't reach the
	// server (e.g. connection already closed).
	if ctx.Err() != nil {
		log("warn", "backup cancelled: "+cancelReason(ctx))
		runPostHook()
		reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
		return
	}

	// --- 6. Post-backup hook ---
	runPostHook()

	// --- 7. Final status ---
	if backupFailed {
		fail("one or more destinations failed")
		return
	}
	// The reachable sources were backed up, but the job did not do what the
	// policy asks: report it, so the failure notification goes out.
	if len(skipped) > 0 {
		fail(fmt.Sprintf("%d source(s) could not be reached and were not backed up: %s; the other sources were backed up",
			len(skipped), strings.Join(skipped, ", ")))
		return
	}

	log("info", "backup completed successfully")
	reporter.ReportStatus(job.JobID, "succeeded", "backup completed")
}

// executeRetention runs a standalone retention sweep for one destination
// (JOB_TYPE_FORGET, issue #130): one `restic forget --prune --tag <tag>` per
// tag in the payload, fully independent of any backup job. Dispatched by the
// server's retention scheduler on the destination's own schedule, never as a
// side effect of a backup completing.
//
// Execution sequence:
//  1. Deserialize payload
//  2. Report status "running"
//  3. For each tag: run restic forget --prune, report the per-tag result,
//     continuing past a single tag's failure rather than aborting the sweep
//  4. Report repo size and reconcile the snapshot list (same as a backup's
//     tail — this is exactly the operation that invalidates those cached
//     values)
//  5. Report one aggregate destination result, then the final job status
func (e *Executor) executeRetention(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	fail := func(msg string) {
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
	}

	var payload retentionSweepPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		fail(fmt.Sprintf("failed to deserialize retention job payload: %v", err))
		return
	}

	reporter.ReportStatus(job.JobID, "running", "starting retention sweep")
	log("info", fmt.Sprintf("retention sweep started for destination %s (%d tag(s))",
		payload.Destination.DestinationID, len(payload.Tags)))

	repoURL := payload.Destination.RepoURL
	if restic.DestinationType(payload.Destination.Type) == restic.DestLocal {
		repoURL = translateLocalPath(repoURL, e.dockerHostRoot)
	}
	d := restic.Destination{
		Type:     restic.DestinationType(payload.Destination.Type),
		RepoURL:  repoURL,
		Password: payload.RepoPassword,
		Env:      payload.Destination.Env,
	}
	keep := restic.RetentionPolicy{
		Last:    payload.Retention.Last,
		Hourly:  payload.Retention.Hourly,
		Daily:   payload.Retention.Daily,
		Weekly:  payload.Retention.Weekly,
		Monthly: payload.Retention.Monthly,
		Yearly:  payload.Retention.Yearly,
	}

	sweepFailed := false
	for _, tag := range payload.Tags {
		if ctx.Err() != nil {
			break
		}
		tagStartedAt := time.Now().UTC()
		if err := e.wrapper.Forget(ctx, d, keep, []string{tag}); err != nil {
			errMsg := fmt.Sprintf("retention sweep for tag %q on destination %s failed: %v", tag, payload.Destination.DestinationID, err)
			log("error", errMsg)
			reporter.ReportRetentionTagResult(job.JobID, payload.Destination.DestinationID, tag, "failed", tagStartedAt, err.Error())
			sweepFailed = true
			continue
		}
		log("info", fmt.Sprintf("retention sweep for tag %q on destination %s completed", tag, payload.Destination.DestinationID))
		reporter.ReportRetentionTagResult(job.JobID, payload.Destination.DestinationID, tag, "succeeded", tagStartedAt, "")
	}

	// The repository-wide pass runs last, after every policy's own pool was
	// swept with the same keep rules, and reports under its own label.
	if sweep := payload.Repository; sweep != nil && ctx.Err() == nil {
		label := sweep.Label()
		passStartedAt := time.Now().UTC()
		log("info", fmt.Sprintf("repository-wide retention pass started on destination %s (%s)", payload.Destination.DestinationID, sweep.Describe()))
		if err := e.wrapper.ForgetRepository(ctx, d, keep, *sweep); err != nil {
			log("error", fmt.Sprintf("repository-wide retention pass on destination %s failed: %v", payload.Destination.DestinationID, err))
			reporter.ReportRetentionTagResult(job.JobID, payload.Destination.DestinationID, label, "failed", passStartedAt, err.Error())
			sweepFailed = true
		} else {
			log("info", fmt.Sprintf("repository-wide retention pass on destination %s completed", payload.Destination.DestinationID))
			reporter.ReportRetentionTagResult(job.JobID, payload.Destination.DestinationID, label, "succeeded", passStartedAt, "")
		}
	}

	// Capture the repository's real deduplicated size now that this sweep has
	// freed whatever it was going to free. Non-fatal — a stats failure just
	// leaves the size unreported (0).
	var repoSizeBytes int64
	if stats, statsErr := e.wrapper.Stats(ctx, d); statsErr != nil {
		log("warn", fmt.Sprintf("could not read repository size for destination %s: %v", payload.Destination.DestinationID, statsErr))
	} else {
		repoSizeBytes = restic.ClampInt64(stats.TotalSize)
	}

	// Reconcile the server's cached snapshot list, same rationale as a
	// backup's tail: this sweep is precisely what invalidates it. The listing
	// MUST stay unfiltered — see executeBackup's identical comment.
	listedAt := time.Now().UTC()
	if snaps, listErr := e.wrapper.Snapshots(ctx, d); listErr != nil {
		log("warn", fmt.Sprintf("could not list snapshots for destination %s: %v", payload.Destination.DestinationID, listErr))
	} else if liveIDs := liveSnapshotIDs(snaps); len(liveIDs) > 0 {
		removed := reporter.ReportSnapshotReconcile(job.JobID, payload.Destination.DestinationID, liveIDs, listedAt, repoSizeBytes)
		if removed > 0 {
			log("info", fmt.Sprintf("removed %d stale snapshot record(s) for destination %s "+
				"(no longer present in the repository)", removed, payload.Destination.DestinationID))
		}
	}

	destStatus, destErrMsg := "succeeded", ""
	switch {
	case ctx.Err() != nil:
		// Interrupted between two tags: the sweep did not complete, so it
		// must not read as a successful one (R-12).
		destStatus, destErrMsg = "cancelled", "retention sweep cancelled: "+cancelReason(ctx)
	case sweepFailed:
		destStatus, destErrMsg = "failed", "one or more retention tags failed"
	}
	reporter.ReportDestinationResult(job.JobID, payload.Destination.DestinationID, destStatus, "", time.Now().UTC(), nil, repoSizeBytes, destErrMsg)

	if ctx.Err() != nil {
		log("warn", "retention sweep cancelled: "+cancelReason(ctx))
		reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
		return
	}

	if sweepFailed {
		fail("one or more retention tags failed")
		return
	}

	log("info", "retention sweep completed successfully")
	reporter.ReportStatus(job.JobID, "succeeded", "retention sweep completed")
}

// executeCheck runs a repository integrity check (restic check) of one
// destination (JOB_TYPE_VERIFY, issue #307).
//
// Execution sequence:
//  1. Deserialize payload, report status "running"
//  2. Run restic check in the requested mode, logging every message restic
//     reports (errors found, suggested repair commands)
//  3. Report the destination result (which releases the destination's busy
//     gate on the server), then the final job status
func (e *Executor) executeCheck(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	fail := func(msg string) {
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
	}

	var payload checkPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		fail(fmt.Sprintf("failed to deserialize check job payload: %v", err))
		return
	}
	destID := payload.Destination.DestinationID

	reporter.ReportStatus(job.JobID, "running", "starting integrity check")
	mode := payload.Mode
	if mode == restic.CheckModeSubset {
		mode = fmt.Sprintf("%s (%d%% of the data)", mode, payload.SubsetPercent)
	}
	if mode == restic.CheckModeRolling {
		mode = fmt.Sprintf("%s (part %d of %d of the data)", mode, payload.RollingPart, payload.RollingParts)
	}
	log("info", fmt.Sprintf("integrity check started for destination %s, mode %s", destID, mode))

	repoURL := payload.Destination.RepoURL
	if restic.DestinationType(payload.Destination.Type) == restic.DestLocal {
		repoURL = translateLocalPath(repoURL, e.dockerHostRoot)
	}
	d := restic.Destination{
		Type:     restic.DestinationType(payload.Destination.Type),
		RepoURL:  repoURL,
		Password: payload.RepoPassword,
		Env:      payload.Destination.Env,
	}

	// Progress goes to the log stream as JSON: the server relays it to the
	// GUI without storing it, like a backup's restic events.
	onProgress := func(p restic.CheckProgress) {
		if data, err := json.Marshal(p); err == nil {
			sink.SendLog(job.JobID, "info", string(data))
		}
	}

	startedAt := time.Now().UTC()
	result, err := e.wrapper.Check(ctx, d, restic.CheckOptions{
		Mode:          payload.Mode,
		SubsetPercent: payload.SubsetPercent,
		RollingPart:   payload.RollingPart,
		RollingParts:  payload.RollingParts,
	}, onProgress)

	if ctx.Err() != nil {
		reporter.ReportDestinationResult(job.JobID, destID, "failed", "", startedAt, nil, 0, "integrity check cancelled: "+cancelReason(ctx))
		log("warn", "integrity check cancelled: "+cancelReason(ctx))
		reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
		return
	}

	if err != nil {
		errMsg := err.Error()
		if result != nil {
			for _, m := range result.Messages {
				log("error", m)
			}
			switch {
			case result.Damaged:
				errMsg = fmt.Sprintf("repository contains errors: %d damaged pack file(s); see the job log for the repair commands restic suggests",
					len(result.BrokenPacks))
			case result.Fatal != "":
				// restic's fatal error, e.g. a wrong password or an
				// unreachable repository.
				errMsg = result.Fatal
			}
		}
		reporter.ReportDestinationResult(job.JobID, destID, "failed", "", startedAt, nil, 0, errMsg)
		// The job error stays the bare cause: it is shown next to the
		// destination's name in notifications and the GUI.
		log("error", fmt.Sprintf("integrity check of destination %s failed: %s", destID, errMsg))
		reporter.ReportStatus(job.JobID, "failed", errMsg)
		return
	}

	for _, m := range result.Messages {
		log("warn", m)
	}
	reporter.ReportDestinationResult(job.JobID, destID, "succeeded", "", startedAt, nil, 0, "")
	log("info", fmt.Sprintf("integrity check of destination %s passed: no errors found", destID))
	reporter.ReportStatus(job.JobID, "succeeded", "integrity check passed")
}

// executeRepair runs one repository repair command (ADR 0026) and streams
// restic's output to the job log as it runs. The server only sends it while
// the destination is in maintenance, so nothing else uses the repository.
func (e *Executor) executeRepair(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	var payload repairPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		msg := fmt.Sprintf("failed to deserialize repair job payload: %v", err)
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
		return
	}
	destID := payload.Destination.DestinationID
	params := payload.Repair
	startedAt := time.Now().UTC()
	fail := func(msg string) {
		log("error", msg)
		reporter.ReportDestinationResult(job.JobID, destID, "failed", "", startedAt, nil, 0, msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
	}

	// Validated by the server already: checked again so a payload that
	// bypassed it never reaches restic.
	args, err := restic.BuildRepairArgs(params)
	if err != nil {
		fail(fmt.Sprintf("invalid repair request: %v", err))
		return
	}

	reporter.ReportStatus(job.JobID, "running", "starting repair "+params.Action)
	log("info", fmt.Sprintf("repair of destination %s: running restic %s", destID, strings.Join(args, " ")))

	repoURL := payload.Destination.RepoURL
	if restic.DestinationType(payload.Destination.Type) == restic.DestLocal {
		repoURL = translateLocalPath(repoURL, e.dockerHostRoot)
	}
	d := restic.Destination{
		Type:     restic.DestinationType(payload.Destination.Type),
		RepoURL:  repoURL,
		Password: payload.RepoPassword,
		Env:      payload.Destination.Env,
	}

	// restic separates paragraphs with blank lines: they carry nothing in a
	// job log, which shows one entry per line.
	err = e.wrapper.Repair(ctx, d, params, func(line string) {
		if strings.TrimSpace(line) != "" {
			log("info", line)
		}
	})

	if ctx.Err() != nil {
		reporter.ReportDestinationResult(job.JobID, destID, "cancelled", "", startedAt, nil, 0, "repair cancelled: "+cancelReason(ctx))
		log("warn", "repair cancelled: "+cancelReason(ctx))
		reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
		return
	}
	if err != nil {
		fail(repairFailure(params, restic.ExitCode(err)))
		return
	}

	log("info", fmt.Sprintf("repair %s of destination %s finished: restic exited with code 0", params.Action, destID))
	reporter.ReportDestinationResult(job.JobID, destID, "succeeded", "", startedAt, nil, 0, "")
	reporter.ReportStatus(job.JobID, "succeeded", params.Action+" finished")
}

// repairFailure explains a failed repair command from restic's exit code.
// The output above it in the job log has restic's own message.
func repairFailure(p repair.Params, code int) string {
	if code < 0 {
		return fmt.Sprintf("repair %s did not complete: restic did not exit normally", p.Action)
	}
	msg := fmt.Sprintf("repair %s failed: restic exited with code %d", p.Action, code)
	switch code {
	case 10:
		return msg + ": the repository does not exist"
	case 11:
		return msg + ": the repository is locked by another operation; once it has ended, a stale lock can be removed with the unlock action"
	case 12:
		return msg + ": wrong repository password"
	case 1:
		if p.Action == repair.Check {
			return msg + ": the repository has errors, listed in the job log"
		}
	}
	return msg
}

// executeRestore runs a single restore job to completion.
//
// Execution sequence:
//  1. Deserialize payload
//  2. Report status "running"
//  3. Run restic restore, streaming output as log lines
//  4. Report status "succeeded" or "failed"
func (e *Executor) executeRestore(ctx context.Context, job JobAssignment, sink LogSink, reporter StatusReporter) {
	log := func(level, msg string) {
		sink.SendLog(job.JobID, level, msg)
		switch level {
		case "error":
			e.logger.Error(msg, zap.String("job_id", job.JobID))
		case "warn":
			e.logger.Warn(msg, zap.String("job_id", job.JobID))
		default:
			e.logger.Info(msg, zap.String("job_id", job.JobID))
		}
	}

	fail := func(msg string) {
		log("error", msg)
		reporter.ReportStatus(job.JobID, "failed", msg)
	}

	// --- 1. Deserialize payload ---
	var payload restorePayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		fail(fmt.Sprintf("failed to deserialize restore payload: %v", err))
		return
	}

	if payload.ResticSnapshotID == "" {
		fail("restore payload missing restic_snapshot_id")
		return
	}
	if payload.TargetPath == "" {
		fail("restore payload missing target_path")
		return
	}
	if payload.Destination.RepoURL == "" {
		fail("restore payload missing destination repo_url")
		return
	}

	// --- 2. Report running ---
	reporter.ReportStatus(job.JobID, "running", "starting restore")

	// Translate the restore target path when ARKEEP_DOCKER_HOST_ROOT is set.
	// Exception: "/" is the in-place sentinel — the GUI sends it to mean "restore
	// to original location". Since the backup was already written under hostRoot
	// (e.g. /hostfs/c/Users/…), restoring to "/" lets restic reconstruct the
	// original paths exactly. Translating "/" → hostRoot would produce double
	// nesting (e.g. /hostfs/hostfs/c/…).
	targetPath := payload.TargetPath
	if payload.TargetPath != "/" {
		targetPath = translateLocalPath(payload.TargetPath, e.dockerHostRoot)
	}
	if msg, nested := nestedRestoreTarget(payload.TargetPath, targetPath, payload.IncludePaths); nested {
		fail(msg)
		return
	}
	log("info", fmt.Sprintf("restore started: snapshot %s → %s", payload.ResticSnapshotID, targetPath))

	// --- 3. Build exclude list for in-place restore ---
	// When restoring in-place (target "/"), Docker volume paths may be
	// read-only, and paths used by running containers (volumes, writable bind
	// mounts) must not be overwritten under them. We build an --exclude list
	// before calling restic so the restore degrades gracefully instead of failing.
	//
	// restic rejects --include together with --exclude (still true in 0.19.1),
	// so a targeted restore (IncludePaths set) never passes excludes: selected
	// paths that fall inside an excluded path are dropped instead. Only the
	// warnings of excludes that touch a selected path are logged.
	includePaths := payload.IncludePaths
	var excludePaths []string
	if payload.TargetPath == "/" {
		excludes := e.buildInPlaceExcludes(ctx)
		var all []string
		for _, ex := range excludes {
			if len(includePaths) == 0 || slices.ContainsFunc(ex.paths, func(p string) bool { return anyPathOverlaps(includePaths, p) }) {
				log("warn", ex.warning)
			}
			all = append(all, ex.paths...)
		}
		if len(includePaths) == 0 {
			excludePaths = all
		} else {
			kept, skipped, err := reconcileRestoreFilters(includePaths, all)
			if err != nil {
				fail(err.Error())
				return
			}
			for _, p := range skipped {
				log("warn", fmt.Sprintf("skipping %q for in-place restore: it is inside a path excluded from in-place restore", p))
			}
			includePaths = kept
		}
	}

	// --- 4. Run restore ---
	// Translate the repository path for local destinations, the same way
	// backup destination paths are translated in executeBackup.
	repoURL := payload.Destination.RepoURL
	if payload.Destination.Type == "local" {
		repoURL = translateLocalPath(repoURL, e.dockerHostRoot)
	}

	d := restic.Destination{
		Type:     restic.DestinationType(payload.Destination.Type),
		RepoURL:  repoURL,
		Password: payload.RepoPassword,
		Env:      payload.Destination.Env,
	}

	// A restore to a chosen folder writes there as the agent, often root: the
	// folder must be one no other local user controls (P-03). Restoring in
	// place ("/") writes to the original locations instead.
	if payload.TargetPath != "/" {
		if err := secureRestoreTarget(targetPath); err != nil {
			fail(err.Error())
			return
		}
	}

	if err := e.wrapper.Restore(ctx, d, payload.ResticSnapshotID, targetPath, includePaths, excludePaths, e.dockerHostRoot); err != nil {
		if ctx.Err() != nil {
			log("warn", "restore cancelled: "+cancelReason(ctx))
			reporter.ReportStatus(job.JobID, "cancelled", cancelReason(ctx))
			return
		}
		if strings.Contains(err.Error(), "Access is denied") {
			// On Windows, restic cannot set timestamps or file attributes on
			// system-protected directories reconstructed under the target path.
			// Files are restored correctly — log as warning and continue.
			// The message lists only the first few per-file errors (see
			// restic.errorMessage), so this sees only those.
			log("warn", "restore completed with warnings: some file metadata could not be set (Windows permission restriction)")
			log("warn", "files were restored successfully — check the target path to verify")
		} else {
			fail(fmt.Sprintf("restore failed: %v", err))
			return
		}
	}

	// --- 5. Final status ---
	log("info", fmt.Sprintf("restore completed successfully: files written to %s", targetPath))
	reporter.ReportStatus(job.JobID, "succeeded", "restore completed")
}

// nestedRestoreTarget reports whether a folder restore to target would nest
// the selected paths inside their own original location. restic recreates
// each path's full absolute path below the target, so restoring
// /data/app/_data to /data/app writes /data/app/data/app/_data and leaves the
// original files as they were. Snapshot paths of a Docker agent carry the host
// root (/hostfs/data/app), so each one is compared with both the target as
// sent and translatedTarget. The in-place sentinel "/" is never nested; the
// server refuses whole-snapshot restores to a source folder, since only it
// knows the sources. Windows targets (drive paths) are not checked here: the
// server's check covers them.
func nestedRestoreTarget(target, translatedTarget string, includePaths []string) (msg string, nested bool) {
	if target == "/" {
		return "", false
	}
	for _, p := range includePaths {
		if !strings.HasPrefix(p, "/") {
			continue
		}
		for _, t := range []string{target, translatedTarget} {
			if !strings.HasPrefix(t, "/") || !pathWithin(p, t) {
				continue
			}
			return fmt.Sprintf(
				"refusing to restore %q to %q: the target is its original location or a folder above it, so the files would be written to %q "+
					"and the originals left unchanged — restore to the original location to put them back, or choose a folder outside %q",
				p, target, path.Join(t, p), target), true
		}
	}
	return "", false
}

// defaultDockerVolRoot is where Docker keeps named volumes on the host.
const defaultDockerVolRoot = "/var/lib/docker/volumes"

// withHostAlias returns p, a host path, and, in a Docker deployment, the same
// path under the host root (e.g. /hostfs/var/lib/docker/volumes), which is
// where a backup of / or one of its ancestors stores it.
func (e *Executor) withHostAlias(p string) []string {
	paths := []string{p}
	if alias := translateLocalPath(p, e.dockerHostRoot); alias != p {
		paths = append(paths, alias)
	}
	return paths
}

// pathWithin reports whether p is root itself or a path below it.
func pathWithin(p, root string) bool {
	p, root = path.Clean(p), path.Clean(root)
	return p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/")
}

// anyPathOverlaps reports whether any of paths is inside root or an ancestor of it.
func anyPathOverlaps(paths []string, root string) bool {
	for _, p := range paths {
		if pathWithin(p, root) || pathWithin(root, p) {
			return true
		}
	}
	return false
}

// reconcileRestoreFilters folds excludes into includes, because restic
// rejects --include and --exclude in the same restore. Includes inside an
// excluded path are dropped and returned as skipped. An include that is an
// ancestor of an excluded path cannot be expressed with includes alone, so it
// is an error, as is dropping every include (restic would then restore the
// whole snapshot).
func reconcileRestoreFilters(includes, excludes []string) (kept, skipped []string, err error) {
	if len(excludes) == 0 {
		return includes, nil, nil
	}
	for _, inc := range includes {
		excluded := false
		for _, ex := range excludes {
			if pathWithin(inc, ex) {
				excluded = true
				break
			}
			if pathWithin(ex, inc) {
				return nil, nil, fmt.Errorf(
					"cannot restore %q in place: it contains %q, which must be excluded from in-place restore — "+
						"select more specific paths or restore to a custom target path", inc, ex)
			}
		}
		if excluded {
			skipped = append(skipped, inc)
		} else {
			kept = append(kept, inc)
		}
	}
	if len(kept) == 0 {
		return nil, nil, fmt.Errorf(
			"nothing to restore in place: all selected paths are inside paths excluded from in-place restore (%s)",
			strings.Join(excludes, ", "))
	}
	return kept, skipped, nil
}

// inPlaceExclude is a set of paths left out of an in-place restore, and the
// warning that explains why.
type inPlaceExclude struct {
	paths   []string
	warning string
}

// buildInPlaceExcludes returns what an in-place restore must leave out.
//
// The Docker volumes root (as reported by the daemon, else dockerVolRoot),
// at its own path and under the host root, may be:
//   - not writable (mounted :ro, or read-only under systemd) → exclude the whole root
//   - writable, but the running containers cannot be listed  → exclude the whole root (fail closed)
//
// When the running containers can be listed, the volumes and writable bind
// mounts they use are excluded too, whether or not a volumes root is visible
// to the agent: excluding a path that does not exist is harmless.
func (e *Executor) buildInPlaceExcludes(ctx context.Context) []inPlaceExclude {
	volRoot := e.dockerVolRoot
	var running []docker.RunningContainerVolumes
	var uncheckedReason string
	if e.docker == nil {
		// main.go leaves the client nil when the daemon did not answer at startup.
		uncheckedReason = "Docker was not reachable when the agent started"
	} else {
		if root, err := e.docker.VolumesRoot(ctx); err == nil {
			volRoot = root
		} else {
			e.logger.Debug("could not get the Docker volumes root, using the default",
				zap.String("default", volRoot), zap.Error(err))
		}
		var err error
		if running, err = e.docker.ListRunningContainerVolumes(ctx); err != nil {
			uncheckedReason = fmt.Sprintf("listing them failed: %v", err)
		}
	}

	var excludes []inPlaceExclude
	var unchecked []string
	for _, root := range e.withHostAlias(volRoot) {
		// If the root is not accessible at all (native agent, no volume
		// mount, Docker not in use) there is nothing to exclude under it.
		if _, err := os.Stat(root); err != nil {
			continue
		}

		// Check writability by attempting to create a temporary file.
		// A read-only bind-mount (:ro) makes this fail with EROFS. For the
		// alias under the host root, a writable host-root mount means this
		// creates (and removes) the file in the host's Docker volumes dir.
		tmp, err := os.CreateTemp(root, ".arkeep-write-test-*")
		if err != nil {
			// Not writable — exclude the entire Docker volumes root.
			warning := "docker volume paths excluded from in-place restore: " +
				root + " (the host's Docker volumes directory under the host-root mount " + e.dockerHostRoot +
				") is not writable by the agent. Restoring Docker volumes in place through it " +
				"requires the host-root mount to be writable and the containers using those volumes stopped."
			if root == volRoot {
				warning = "docker volume paths excluded from in-place restore: " +
					root + " is not writable by the agent (read-only mount or insufficient permissions). " +
					"To enable in-place restore of Docker volumes (stop affected containers first): " +
					"in a Docker deployment change :ro to :rw in the docker-compose volume entry; " +
					"for a native systemd agent, ProtectSystem=strict makes it read-only — add " +
					"ReadWritePaths=" + root + " to the unit."
			}
			excludes = append(excludes, inPlaceExclude{paths: []string{root}, warning: warning})
			continue
		}
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		if uncheckedReason != "" {
			unchecked = append(unchecked, root)
		}
	}

	// A writable root whose containers cannot be checked is left out whole.
	if len(unchecked) > 0 {
		excludes = append(excludes, inPlaceExclude{paths: unchecked, warning: fmt.Sprintf(
			"cannot check which containers are running (%s), so Docker volumes under %s were skipped by the in-place restore. "+
				"To restore them, mount the Docker socket into the agent, or stop the containers that use them, "+
				"restore to a separate folder and copy the files back.",
			uncheckedReason, strings.Join(unchecked, ", "))})
	}

	// Docker reports host paths; exclude them under the host root too.
	for _, c := range running {
		for _, p := range c.VolumePaths {
			excludes = append(excludes, inPlaceExclude{paths: e.withHostAlias(p), warning: fmt.Sprintf(
				"skipping volume %q for in-place restore: container %q is running. Stop it first to restore this volume.",
				p, c.ContainerName)})
		}
		if e.isSelf(c) {
			continue // the agent's own bind mounts; its volumes are kept above
		}
		for _, p := range c.BindPaths {
			p = desktopHostPath(p)
			if isFilesystemRoot(p) || e.isSocket(p) {
				continue
			}
			if clean := path.Clean(p); clean == path.Clean(volRoot) || clean == path.Dir(path.Clean(volRoot)) {
				// A bind of the volumes root or of Docker's data root (e.g. a
				// Portainer agent) would block every volume; running
				// containers' volumes are excluded one by one instead.
				continue
			}
			excludes = append(excludes, inPlaceExclude{paths: e.withHostAlias(p), warning: fmt.Sprintf(
				"skipping bind mount %q for in-place restore: container %q is running. Stop it first to restore this path.",
				p, c.ContainerName)})
		}
	}
	return excludes
}

// isSelf reports whether c is the container the agent runs in: its ID
// matches selfContainerID and it mounts something at or under the host root.
// The mount check matters with network_mode container:X, where the agent's
// /etc/hostname (and so selfContainerID) comes from X.
func (e *Executor) isSelf(c docker.RunningContainerVolumes) bool {
	if e.selfContainerID == "" || e.dockerHostRoot == "" || !strings.HasPrefix(c.ContainerID, e.selfContainerID) {
		return false
	}
	return slices.ContainsFunc(c.MountDestinations, func(d string) bool { return pathWithin(d, e.dockerHostRoot) })
}

// isSocket reports whether host path p is a unix socket (e.g. docker.sock
// bind-mounted into Watchtower or Portainer), looked up under the host root
// first. A path that cannot be checked is not a socket.
func (e *Executor) isSocket(p string) bool {
	paths := e.withHostAlias(p)
	slices.Reverse(paths)
	for _, q := range paths {
		if fi, err := os.Stat(q); err == nil {
			return fi.Mode()&os.ModeSocket != 0
		}
	}
	return false
}

// desktopHostPath maps a Docker Desktop bind source on a Windows drive
// (/run/desktop/mnt/host/c/… or /host_mnt/c/…, as the daemon reports it) to
// its Windows form c:/…, which translateLocalPath turns into /hostfs/c/….
// Other paths are returned unchanged.
func desktopHostPath(p string) string {
	for _, prefix := range []string{"/run/desktop/mnt/host/", "/host_mnt/"} {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || rest == "" {
			continue
		}
		drive, tail, _ := strings.Cut(rest, "/")
		if len(drive) != 1 {
			continue
		}
		return drive + ":/" + tail
	}
	return p
}

// isFilesystemRoot reports whether p is "/" or a Windows drive root (C:, C:/, C:\).
func isFilesystemRoot(p string) bool {
	if p == "/" {
		return true
	}
	return len(p) >= 2 && len(p) <= 3 && p[1] == ':' && (len(p) == 2 || p[2] == '/' || p[2] == '\\')
}

// resolveSources parses the JSON sources array and resolves any
// docker-volume:// entries to their host mountpoints.
// Returns the final list of filesystem paths ready for restic, and the
// sources it had to leave out because they are not reachable on this host.
func (e *Executor) resolveSources(ctx context.Context, sourcesJSON string, log func(level, msg string)) (resolved, skipped []string, err error) {
	var raw []string
	if err := json.Unmarshal([]byte(sourcesJSON), &raw); err != nil {
		return nil, nil, fmt.Errorf("invalid sources JSON: %w", err)
	}

	resolved = make([]string, 0, len(raw))
	for _, src := range raw {
		if !strings.HasPrefix(src, "docker-volume://") {
			// Translate host paths to container-accessible paths when
			// ARKEEP_DOCKER_HOST_ROOT is set (Docker deployments). This ensures
			// that paths entered in the UI as native host paths (e.g.
			// C:\Users\...) are resolved to their container equivalents
			// (e.g. /hostfs/c/Users/...) before being passed to restic.
			resolved = append(resolved, translateLocalPath(src, e.dockerHostRoot))
			continue
		}

		// Docker volume source: docker-volume://<volume-name>
		volumeName := strings.TrimPrefix(src, "docker-volume://")

		if e.docker == nil {
			return nil, nil, fmt.Errorf("source %q requires Docker but Docker is unavailable on this host", src)
		}

		info, err := e.docker.InspectVolume(ctx, volumeName)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to inspect Docker volume %q: %w", volumeName, err)
		}

		log("info", fmt.Sprintf("resolved docker-volume://%s → %s", volumeName, info.Mountpoint))

		// Skip the volume if its mountpoint is not accessible from this host.
		// On a native Windows agent, Docker Desktop returns Linux-style paths
		// (e.g. /var/lib/docker/volumes/…/_data) that live inside the WSL2 VM
		// and are not reachable from the Windows filesystem. In a Docker-based
		// deployment the host volume root must be bind-mounted into the agent
		// container (e.g. - /var/lib/docker/volumes:/var/lib/docker/volumes:ro).
		if _, statErr := os.Stat(info.Mountpoint); statErr != nil {
			log("error", fmt.Sprintf(
				"docker-volume://%s resolved to %q but that path is not accessible on this host — "+
					"skipping source. If running in Docker, add a read-only bind mount: "+
					"- %s:%s:ro",
				volumeName, info.Mountpoint, info.Mountpoint, info.Mountpoint,
			))
			skipped = append(skipped, src)
			continue
		}

		resolved = append(resolved, info.Mountpoint)
	}

	// Defense in depth against argument injection: the server validates
	// sources at save time, but this also guards policies stored before that
	// validation existed, and any path this function itself resolves to a
	// flag-like string (e.g. a maliciously named Docker volume mountpoint).
	for _, path := range resolved {
		if err := validation.ValidateSourceEntry(path); err != nil {
			return nil, nil, err
		}
	}

	return resolved, skipped, nil
}

func (e *Executor) resolveHook(ctx context.Context, hookJSON string) (*hookPayload, error) {
	var hook hookPayload
	if err := json.Unmarshal([]byte(hookJSON), &hook); err != nil {
		return nil, fmt.Errorf("invalid hook JSON: %w", err)
	}

	return &hook, nil
}
