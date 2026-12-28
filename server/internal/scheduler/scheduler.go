// Package scheduler manages the lifecycle of backup jobs triggered by policy
// schedules. It wraps gocron and integrates with PolicyRepository (to load and
// update policies), JobRepository (to persist job records), DestinationRepository
// (to load credentials for dispatch), and AgentManager (to dispatch jobs to
// connected agents via the open gRPC stream).
//
// Each policy maps to exactly one gocron job, identified by the policy UUID.
// Jobs run in singleton mode: if a policy's previous job is still running when
// the next tick fires, the new execution is skipped to avoid overlapping backups.
//
// Dispatch flow:
//  1. Tick fires → create Job + JobDestination records in DB (status: pending)
//  2. Build a JobAssignment proto with the full backup payload (sources,
//     destinations with decrypted credentials, retention, hooks)
//  3. Attempt immediate dispatch via AgentManager if agent is connected
//  4. If agent is offline, the job stays pending; DispatchPending retries
//     when the agent reconnects (called from the gRPC server on StreamJobs open)
//  5. If a destination is busy with another backup or retention sweep, the
//     job waits in status "waiting" and the destination queue (package
//     destqueue) dispatches it once all its destinations are free. So does a
//     job whose destinations could not be claimed because of a database error
package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-co-op/gocron/v2"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destqueue"
	"github.com/arkeep-io/arkeep/server/internal/destutil"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/policyutil"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// backupPayload is the JSON-encoded payload embedded in a JobAssignment
// for JOB_TYPE_BACKUP jobs. The agent deserializes this to get everything
// it needs to execute the backup without additional server calls.
//
// Credentials are included in plaintext — they are decrypted by the server
// before dispatch. The gRPC channel provides transport security.
// The agent must never log or expose these values.
type backupPayload struct {
	Sources         string                 `json:"sources"`
	RepoPassword    string                 `json:"repo_password"`
	Destinations    []destinationPayload   `json:"destinations"`
	HookPreBackup   string                 `json:"hook_pre_backup"`
	HookPostBackup  string                 `json:"hook_post_backup"`
	Tags            []string               `json:"tags"`
	ExcludePatterns []string               `json:"exclude_patterns"`
	CommandSources  []commandSourcePayload `json:"command_sources"`
	// ExcludeCaches, ExcludeIfPresent and OneFileSystem are the policy's
	// restic --exclude-caches, --exclude-if-present and --one-file-system.
	// Omitted when unset, so the payload of a policy without them is
	// unchanged.
	ExcludeCaches    bool     `json:"exclude_caches,omitempty"`
	ExcludeIfPresent []string `json:"exclude_if_present,omitempty"`
	OneFileSystem    bool     `json:"one_file_system,omitempty"`
	// LimitUploadKiB and LimitDownloadKiB are the policy's transfer rate
	// limits in KiB/s, which replace the agent's default for this backup.
	// Omitted when 0, so the agent keeps its default.
	LimitUploadKiB   int `json:"limit_upload_kib,omitempty"`
	LimitDownloadKiB int `json:"limit_download_kib,omitempty"`
}

// destinationPayload carries the resolved details of a single backup target.
// RepoURL is pre-built by the server so the agent does not need to construct
// restic URLs from raw config fields.
type destinationPayload struct {
	DestinationID string            `json:"destination_id"`
	Type          string            `json:"type"`
	RepoURL       string            `json:"repo_url"`
	Credentials   string            `json:"credentials"`
	Config        string            `json:"config"`
	Env           map[string]string `json:"env"`
	Priority      int               `json:"priority"`
	// RepoMustExist tells the agent the repository already exists
	// (db.Destination.RepoInitializedAt), so it must not run `restic init`:
	// a missing repository fails the backup instead of being recreated empty.
	RepoMustExist bool `json:"repo_must_exist,omitempty"`
}

// commandSourcePayload is one command-type source: the agent runs it as its
// own restic backup --stdin-from-command invocation, producing its own
// snapshot.
type commandSourcePayload struct {
	Name    string `json:"name"`
	Command string `json:"command"`
	// Tags is this source's own retention pool. It deliberately does NOT
	// include the bare policy:<id> tag: restic's forget --tag filter matches
	// snapshots *containing* the tag, so a shared tag would let the regular
	// pool's forget sweep this source's snapshots (and vice versa).
	Tags []string `json:"tags"`
}

// ErrPolicyDisabled is returned by TriggerNow when the target policy is disabled.
var ErrPolicyDisabled = errors.New("policy is disabled")

// ErrJobAlreadyQueued is returned by TriggerNow when the policy already has a
// backup that has not started yet: pending for an offline agent, or waiting
// for a busy destination. That backup will run; a second one would only
// repeat it.
var ErrJobAlreadyQueued = errors.New("a backup for this policy is already queued")

// errAllDestinationsDisabled is the error of a backup whose destinations are
// all disabled: it fails rather than running hooks and backing up to nothing.
const errAllDestinationsDisabled = "all destinations disabled: backup not run"

// errClaimFailed is returned by startBackup when the database failed, or ran out
// of time, before the job's destinations were claimed. Nothing was sent.
var errClaimFailed = errors.New("failed to claim destinations")

// Scheduler wraps gocron and coordinates job creation and dispatch.
// The zero value is not usable — create instances with New.
type Scheduler struct {
	cron gocron.Scheduler
	// location is where gocron evaluates schedules that carry no CRON_TZ
	// prefix; next_run_at is computed in the same place (issue #321).
	location *time.Location
	policies repositories.PolicyRepository
	jobs     repositories.JobRepository
	dests    repositories.DestinationRepository
	agentMgr *agentmanager.Manager
	logger   *zap.Logger
	running  atomic.Bool

	// notifSvc may be nil. Set via SetNotificationService after construction,
	// because the notification service is built after the scheduler (it needs the
	// WebSocket hub). Only used to report that automatic resume gave up.
	notifSvc notification.Service
	// pinger may be nil. Set via SetPinger; used to ping a policy's
	// Healthchecks check when a backup fails before reaching the agent.
	pinger *healthcheck.Pinger
	// queue holds jobs whose destinations are busy (issue #285). Required
	// before the first dispatch; set via SetQueue.
	queue *destqueue.Dispatcher
}

// SetQueue attaches the destination queue. Must be called before Start: every
// dispatch goes through it to claim its destinations or wait for them.
func (s *Scheduler) SetQueue(q *destqueue.Dispatcher) {
	s.queue = q
}

// SetNotificationService attaches the notification service. Safe to skip: the
// scheduler only uses it to tell the user that a repeatedly interrupted backup
// will no longer be resumed automatically.
func (s *Scheduler) SetNotificationService(svc notification.Service) {
	s.notifSvc = svc
}

// SetPinger attaches the Healthchecks pinger. Safe to skip: without it, backups
// that fail in the scheduler itself (no destination available, resume given
// up) send no /fail ping.
func (s *Scheduler) SetPinger(p *healthcheck.Pinger) {
	s.pinger = p
}

// New creates and configures a new Scheduler. Call Start to begin processing.
func New(
	policies repositories.PolicyRepository,
	jobs repositories.JobRepository,
	dests repositories.DestinationRepository,
	agentMgr *agentmanager.Manager,
	logger *zap.Logger,
) (*Scheduler, error) {
	location := time.Local
	s, err := gocron.NewScheduler(gocron.WithLocation(location))
	if err != nil {
		return nil, fmt.Errorf("failed to create gocron scheduler: %w", err)
	}

	return &Scheduler{
		cron:     s,
		location: location,
		policies: policies,
		jobs:     jobs,
		dests:    dests,
		agentMgr: agentMgr,
		logger:   logger.Named("scheduler"),
	}, nil
}

// Start loads all enabled policies from the database, schedules them, and
// starts the underlying gocron scheduler. It should be called once at server
// startup, after the database connection is established.
func (s *Scheduler) Start(ctx context.Context) error {
	enabled, err := s.policies.ListEnabled(ctx)
	if err != nil {
		return fmt.Errorf("failed to load enabled policies: %w", err)
	}

	for i := range enabled {
		if err := s.addJob(&enabled[i]); err != nil {
			s.logger.Error("failed to schedule policy",
				zap.String("policy_id", enabled[i].ID.String()),
				zap.String("policy_name", enabled[i].Name),
				zap.Error(err),
			)
			continue
		}
		// The server may have been down past the stored next run.
		s.refreshNextRun(ctx, &enabled[i])
	}

	s.logger.Info("scheduler started", zap.Int("policies_scheduled", len(enabled)))
	s.cron.Start()
	s.running.Store(true)
	return nil
}

// Stop gracefully shuts down the underlying gocron scheduler, waiting for any
// currently running job functions to complete before returning.
func (s *Scheduler) Stop() error {
	if err := s.cron.Shutdown(); err != nil {
		return fmt.Errorf("scheduler shutdown error: %w", err)
	}
	s.running.Store(false)
	s.logger.Info("scheduler stopped")
	return nil
}

// IsRunning reports whether the scheduler has been started and not yet stopped.
// Used by the /health/ready endpoint.
func (s *Scheduler) IsRunning() bool {
	return s.running.Load()
}

// AddPolicy schedules a newly created or re-enabled policy. Safe to call while
// the scheduler is running. Called by the REST handler after policy creation.
func (s *Scheduler) AddPolicy(policy *db.Policy) error {
	if err := s.addJob(policy); err != nil {
		return fmt.Errorf("failed to add policy %s to scheduler: %w", policy.ID, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.refreshNextRun(ctx, policy)
	s.logger.Info("policy added to scheduler",
		zap.String("policy_id", policy.ID.String()),
		zap.String("policy_name", policy.Name),
		zap.String("schedule", policy.Schedule),
	)
	return nil
}

// RemovePolicy removes a policy from the scheduler. Safe to call while the
// scheduler is running. Called by the REST handler after policy deletion or
// when a policy is disabled.
func (s *Scheduler) RemovePolicy(policyID uuid.UUID) error {
	s.cron.RemoveByTags(policyID.String())
	s.logger.Info("policy removed from scheduler", zap.String("policy_id", policyID.String()))
	return nil
}

// UpdatePolicy reschedules a policy after its cron expression or enabled state
// has changed. Removes the existing gocron job and adds a new one.
func (s *Scheduler) UpdatePolicy(policy *db.Policy) error {
	s.cron.RemoveByTags(policy.ID.String())

	if !policy.Enabled {
		s.logger.Info("policy disabled, removed from scheduler",
			zap.String("policy_id", policy.ID.String()),
		)
		return nil
	}

	return s.AddPolicy(policy)
}

// TriggerNow manually triggers an immediate job run for a policy, bypassing
// the cron schedule. Used by the REST handler for on-demand backups.
// It returns the created Job so the caller can surface its ID to the client.
func (s *Scheduler) TriggerNow(ctx context.Context, policyID uuid.UUID) (*db.Job, error) {
	policy, destinations, err := s.policies.GetByIDWithDestinations(ctx, policyID)
	if err != nil {
		return nil, fmt.Errorf("policy not found: %w", err)
	}
	s.logger.Info("manual trigger requested",
		zap.String("policy_id", policyID.String()),
		zap.String("policy_name", policy.Name),
	)
	job, err := s.runJob(policy, destinations)
	if job == nil && err == nil {
		return nil, ErrJobAlreadyQueued
	}
	return job, err
}

// DispatchPending looks up all pending jobs for a given agent and attempts to
// dispatch them via AgentManager. Called by the gRPC server when an agent
// reconnects, ensuring jobs created while the agent was offline are not lost.
func (s *Scheduler) DispatchPending(ctx context.Context, agentID uuid.UUID) {
	opts := repositories.ListOptions{Limit: 100, Offset: 0}
	pendingJobs, err := s.jobs.ListByAgentAndStatus(ctx, agentID, "pending", opts)
	if err != nil {
		s.logger.Error("failed to fetch pending jobs for agent",
			zap.String("agent_id", agentID.String()),
			zap.Error(err),
		)
		return
	}

	for i := range pendingJobs {
		j := &pendingJobs[i]

		// Only backups can be rebuilt from the database. Restores and retention
		// sweeps are never queued for an offline agent (their callers require
		// it online), so a pending one is left over from a dispatch that failed
		// or from an older release that queued restores: close it out instead of
		// re-sending it — rebuilding it here would run a backup in its place.
		if j.Type != "backup" {
			s.failUndispatchedJob(ctx, &j.Job)
			continue
		}

		// Load policy and destinations to rebuild the full payload.
		// This is necessary because the job record alone does not carry
		// source paths, credentials, or retention settings.
		policy, destinations, err := s.policies.GetByIDWithDestinations(ctx, *j.PolicyID)
		if err != nil {
			s.logger.Warn("failed to load policy for pending job dispatch",
				zap.String("job_id", j.ID.String()),
				zap.String("policy_id", j.PolicyID.String()),
				zap.Error(err),
			)
			continue
		}

		if err := s.dispatch(&j.Job, policy, destinations); err != nil {
			s.logger.Warn("failed to dispatch pending job to reconnected agent",
				zap.String("job_id", j.ID.String()),
				zap.String("agent_id", agentID.String()),
				zap.Error(err),
			)
		}
	}
}

// failUndispatchedJob marks a pending non-backup job as failed: it never
// reached its agent and cannot be rebuilt, so it must not stay pending forever.
func (s *Scheduler) failUndispatchedJob(ctx context.Context, j *db.Job) {
	now := time.Now()
	errMsg := fmt.Sprintf("the agent was offline when this %s job was requested, so it never ran — start it again", j.Type)
	if err := s.jobs.UpdateStatus(ctx, j.ID, "failed", nil, &now, errMsg); err != nil {
		s.logger.Warn("failed to close out an undispatched job",
			zap.String("job_id", j.ID.String()),
			zap.String("type", j.Type),
			zap.Error(err),
		)
		return
	}
	s.logger.Info("closed out an undispatched job left pending",
		zap.String("job_id", j.ID.String()),
		zap.String("type", j.Type),
	)
}

// maxResumeAttempts caps how many times in a row a backup is resumed after being
// interrupted. Without a cap, a machine that always dies at the same point would
// be retried on every reconnection forever; with it, the user is told once that
// automatic resume gave up.
const maxResumeAttempts = 3

// ResumeInterrupted queues a fresh run for each backup of this agent that was
// interrupted by a disconnection. Called by the gRPC server when an agent
// reconnects, right after DispatchPending.
//
// The interrupted job keeps its own record; a new job is created that points back
// to it. Resuming is cheap: restic keeps the packs already uploaded, so the new
// run only transfers what is missing.
//
// Skips are logged with a reason — a resume that silently does not happen is
// indistinguishable from a bug.
func (s *Scheduler) ResumeInterrupted(ctx context.Context, agentID uuid.UUID) {
	opts := repositories.ListOptions{Limit: 100, Offset: 0}
	interrupted, err := s.jobs.ListByAgentAndStatus(ctx, agentID, "interrupted", opts)
	if err != nil {
		s.logger.Error("failed to fetch interrupted jobs for agent",
			zap.String("agent_id", agentID.String()),
			zap.Error(err),
		)
		return
	}

	for i := range interrupted {
		j := &interrupted[i]
		jobField := zap.String("job_id", j.ID.String())

		// Restores are user-initiated and write to a chosen target path; silently
		// re-running one on reconnect would be surprising.
		if j.Type != "backup" {
			continue
		}

		policy, destinations, err := s.policies.GetByIDWithDestinations(ctx, *j.PolicyID)
		if err != nil {
			s.logger.Info("not resuming interrupted job: policy unavailable",
				jobField,
				zap.String("policy_id", j.PolicyID.String()),
				zap.Error(err),
			)
			continue
		}
		if !policy.Enabled {
			s.logger.Info("not resuming interrupted job: policy is disabled", jobField)
			continue
		}
		if !policy.ResumeInterrupted {
			s.logger.Info("not resuming interrupted job: resume disabled on the policy", jobField)
			continue
		}

		// A later run of the same policy already covers this data, so resuming
		// would be duplicate work. This is also what stops an already-resumed job
		// from being picked up again on every subsequent reconnection.
		superseded, err := s.jobs.HasJobForPolicyAfter(ctx, *j.PolicyID, j.CreatedAt)
		if err != nil {
			s.logger.Warn("could not check for a newer run of the policy, not resuming",
				jobField,
				zap.Error(err),
			)
			continue
		}
		if superseded {
			s.logger.Info("not resuming interrupted job: a newer run of the policy exists", jobField)
			continue
		}

		if j.ResumeAttempt >= maxResumeAttempts {
			s.giveUpOnResume(ctx, j, policy)
			continue
		}

		if _, err := s.createAndDispatch(policy, destinations, &j.Job); err != nil {
			s.logger.Warn("failed to resume interrupted job",
				jobField,
				zap.Error(err),
			)
		}
	}
}

// giveUpOnResume closes out an interrupted job that has exhausted its resume
// attempts: it becomes "failed" with an explanatory message, which also takes it
// out of the set ResumeInterrupted scans, and the user is notified once.
func (s *Scheduler) giveUpOnResume(ctx context.Context, j *repositories.JobWithNames, policy *db.Policy) {
	errMsg := fmt.Sprintf("backup interrupted %d times in a row; automatic resume gave up", j.ResumeAttempt+1)

	if err := s.jobs.MarkResumeExhausted(ctx, j.ID, errMsg); err != nil {
		// Another reconnection got there first; the notification was sent then.
		if errors.Is(err, repositories.ErrNotFound) {
			return
		}
		s.logger.Warn("failed to close out a job whose resume attempts are exhausted",
			zap.String("job_id", j.ID.String()),
			zap.Error(err),
		)
		return
	}

	s.logger.Warn("giving up on resuming a repeatedly interrupted backup",
		zap.String("job_id", j.ID.String()),
		zap.String("policy_id", policy.ID.String()),
		zap.Int("attempts", j.ResumeAttempt+1),
	)

	// Async: a slow ping endpoint must not hold up resume processing.
	go s.pinger.ReportJob(context.WithoutCancel(ctx), j.ID, "failed", errMsg)

	if s.notifSvc == nil {
		return
	}
	if err := s.notifSvc.NotifyJobFailed(ctx, notification.JobSubject{JobID: j.ID, Type: j.Type, PolicyID: policy.ID, PolicyName: policy.Name}, errMsg); err != nil {
		s.logger.Warn("failed to send resume-exhausted notification",
			zap.String("job_id", j.ID.String()),
			zap.Error(err),
		)
	}
}

// addJob registers a single policy as a gocron job with singleton mode.
// The policy UUID is used as the gocron tag for later identification.
func (s *Scheduler) addJob(policy *db.Policy) error {
	_, err := s.cron.NewJob(
		gocron.CronJob(policy.Schedule, false),
		gocron.NewTask(func(p db.Policy) {
			// Re-fetch destinations at tick time to pick up any changes made
			// since the job was scheduled. The policy snapshot passed in via
			// closure may be stale if destinations were added or removed.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			_, destinations, err := s.policies.GetByIDWithDestinations(ctx, p.ID)
			if err != nil {
				s.logger.Error("failed to load destinations at tick time",
					zap.String("policy_id", p.ID.String()),
					zap.Error(err),
				)
				return
			}

			if _, err := s.runJob(&p, destinations); err != nil && !errors.Is(err, ErrPolicyDisabled) {
				s.logger.Error("job run failed",
					zap.String("policy_id", p.ID.String()),
					zap.String("policy_name", p.Name),
					zap.Error(err),
				)
			}
		}, *policy),
		gocron.WithTags(policy.ID.String()),
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("gocron.NewJob failed for policy %s (schedule: %q): %w",
			policy.ID, policy.Schedule, err)
	}
	return nil
}

// runJob is the core execution unit called by gocron on each tick (or manually
// via TriggerNow). It creates the Job and JobDestination DB records, updates
// policy timestamps, and dispatches the assignment to the agent.
// It returns the created Job so callers can surface its ID.
func (s *Scheduler) runJob(policy *db.Policy, destinations []repositories.PolicyDestinationWithName) (*db.Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// If a pending job already exists for this policy, skip creating another one.
	// The existing pending job will be dispatched when the agent reconnects.
	// Only guards scheduled/manual runs: a resume (see createAndDispatch) must
	// not be skipped just because an unrelated pending job exists for the policy.
	hasPending, err := s.jobs.HasPendingJob(ctx, policy.ID)
	if err != nil {
		s.logger.Error("failed to check pending jobs for policy",
			zap.String("policy_id", policy.ID.String()),
			zap.Error(err),
		)
		return nil, fmt.Errorf("failed to check pending jobs for policy %s: %w", policy.ID, err)
	}
	if hasPending {
		s.logger.Debug("skipping scheduled backup: pending job already exists for policy",
			zap.String("policy_id", policy.ID.String()),
			zap.String("policy_name", policy.Name),
		)
		// No run happened, but this firing has passed: point at the next one.
		s.refreshNextRun(ctx, policy)
		return nil, nil
	}

	return s.createAndDispatch(policy, destinations, nil)
}

// createAndDispatch is the body of runJob. resumeOf, when non-nil, is the
// interrupted job this run continues: the new job records the provenance and the
// attempt counter, and the policy's schedule timestamps are left alone, because a
// resume is not a scheduled execution and must not move the next run.
func (s *Scheduler) createAndDispatch(policy *db.Policy, destinations []repositories.PolicyDestinationWithName, resumeOf *db.Job) (*db.Job, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if !policy.Enabled {
		s.logger.Info("skipping job for disabled policy",
			zap.String("policy_id", policy.ID.String()),
		)
		return nil, ErrPolicyDisabled
	}

	// --- Create Job record ---
	job := &db.Job{
		PolicyID: &policy.ID,
		AgentID:  policy.AgentID,
		Status:   "pending",
	}
	if resumeOf != nil {
		job.ResumeOfJobID = &resumeOf.ID
		job.ResumeAttempt = resumeOf.ResumeAttempt + 1
	}
	if err := s.jobs.Create(ctx, job); err != nil {
		return nil, fmt.Errorf("failed to create job record for policy %s: %w", policy.ID, err)
	}

	fields := []zap.Field{
		zap.String("job_id", job.ID.String()),
		zap.String("policy_id", policy.ID.String()),
		zap.String("policy_name", policy.Name),
		zap.String("agent_id", policy.AgentID.String()),
	}
	if resumeOf != nil {
		fields = append(fields,
			zap.String("resume_of_job_id", resumeOf.ID.String()),
			zap.Int("resume_attempt", job.ResumeAttempt),
		)
	}
	s.logger.Info("job created", fields...)

	// --- Create JobDestination records ---
	// A disabled destination takes no part in the run, so it gets no record;
	// startBackup skips it again when it loads the destinations.
	for _, pd := range destinations {
		if !pd.DestinationEnabled {
			continue
		}
		jd := &db.JobDestination{
			JobID:         job.ID,
			DestinationID: pd.DestinationID,
			Status:        "pending",
		}
		if err := s.jobs.CreateDestination(ctx, jd); err != nil {
			// Log but continue — we still want to attempt other destinations.
			s.logger.Error("failed to create job destination record",
				zap.String("job_id", job.ID.String()),
				zap.String("destination_id", pd.DestinationID.String()),
				zap.Error(err),
			)
		}
	}

	// --- Update policy schedule timestamps ---
	// Skipped for a resume: it is a continuation of an earlier scheduled run, so
	// it must not shift the policy's last/next run.
	if resumeOf == nil {
		now := time.Now().UTC()
		if err := s.policies.UpdateSchedule(ctx, policy.ID, now, nextScheduledRunAt(policy.Schedule, now, s.location)); err != nil {
			// Non-fatal — the job was already created, just log the failure.
			s.logger.Warn("failed to update policy schedule timestamps",
				zap.String("policy_id", policy.ID.String()),
				zap.Error(err),
			)
		}
	}

	// --- Dispatch to agent ---
	if err := s.dispatch(job, policy, destinations); err != nil {
		// Non-fatal: the job is persisted as pending. DispatchPending will
		// retry when the agent reconnects.
		s.logger.Warn("dispatch failed, job remains pending",
			zap.String("job_id", job.ID.String()),
			zap.String("agent_id", policy.AgentID.String()),
			zap.Error(err),
		)
	}

	return job, nil
}

// nextScheduledRunAt returns, in UTC, the next time a cron schedule fires
// strictly after now, using the same standard 5-field syntax gocron is
// configured with (gocron.CronJob(schedule, false)). It lets a run record a
// sensible next_run_at instead of echoing its own timestamp back as the next
// run (issue #321). An unparseable schedule falls back to now so the value is
// never reported as earlier than the run that just happened.
//
// location must be the gocron scheduler's: gocron evaluates a schedule without
// a CRON_TZ= prefix there, while robfig/cron evaluates it in the location of
// the time it is given — passing now in UTC would put a "0 2 * * *" policy at
// 02:00 UTC on a server running in another time zone. A schedule with an
// explicit CRON_TZ= carries its own location either way.
func nextScheduledRunAt(schedule string, now time.Time, location *time.Location) time.Time {
	parsed, err := cron.ParseStandard(schedule)
	if err != nil {
		return now
	}
	return parsed.Next(now.In(location)).UTC()
}

// refreshNextRun stores the policy's next firing as its next_run_at and sets it
// on policy, so a caller responding with the same record shows it at once. Run
// whenever the schedule is (re)registered or a firing passes without a run;
// non-fatal, like the timestamps written after a run.
func (s *Scheduler) refreshNextRun(ctx context.Context, policy *db.Policy) {
	next := nextScheduledRunAt(policy.Schedule, time.Now().UTC(), s.location)
	if err := s.policies.UpdateNextRunAt(ctx, policy.ID, next); err != nil {
		s.logger.Warn("failed to update policy next run",
			zap.String("policy_id", policy.ID.String()),
			zap.Error(err),
		)
		return
	}
	policy.NextRunAt = &next
}

// dispatch sends a job that is not in the destination queue: a fresh run, or a
// pending job re-sent to an agent that just reconnected. When one of its
// destinations is busy, or an older queued job is waiting for one, the job is
// queued instead and started by the destination queue once all of them are
// free (issue #285). A job whose destinations could not be claimed because of a
// database error is queued too: left pending, it would only be retried when its
// agent reconnects (issue #578).
func (s *Scheduler) dispatch(job *db.Job, policy *db.Policy, policyDests []repositories.PolicyDestinationWithName) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	err := s.startBackup(ctx, job, policy, policyDests, s.queue.AdmitNew(job.ID, job.Type))
	if errors.Is(err, errClaimFailed) {
		s.logger.Warn("destinations not claimed, queueing the job",
			zap.String("job_id", job.ID.String()),
			zap.Error(err),
		)
	} else if !errors.Is(err, destqueue.ErrNotAdmitted) {
		return err
	}

	// Not ctx: on a slow database the claim may have used up its time.
	queueCtx, cancelQueue := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelQueue()
	return s.queue.Enqueue(queueCtx, job.ID)
}

// StartQueued implements destqueue.Starter for backups: it rebuilds a queued
// job from its policy and sends it once admit has claimed its destinations.
// Only the destinations the job was created with, and has not resolved yet,
// are backed up — a destination added to the policy while the job waited
// belongs to the next run.
func (s *Scheduler) StartQueued(ctx context.Context, job *db.Job, admit destqueue.AdmitFunc) error {
	policy, policyDests, err := s.policies.GetByIDWithDestinations(ctx, *job.PolicyID)
	if errors.Is(err, repositories.ErrNotFound) {
		now := time.Now().UTC()
		return s.jobs.UpdateStatus(ctx, job.ID, "failed", nil, &now, "the policy was deleted while this backup was waiting for its destinations")
	}
	if err != nil {
		return fmt.Errorf("failed to load policy %s: %w", *job.PolicyID, err)
	}

	queued, err := s.jobs.ListQueuedDestinationIDs(ctx, job.ID)
	if err != nil {
		return err
	}
	remaining := make([]repositories.PolicyDestinationWithName, 0, len(queued))
	for _, destID := range queued {
		i := slices.IndexFunc(policyDests, func(pd repositories.PolicyDestinationWithName) bool { return pd.DestinationID == destID })
		if i < 0 {
			now := time.Now().UTC()
			if err := s.jobs.UpdateDestinationStatus(ctx, job.ID, destID, "skipped", nil, &now, "", 0,
				"destination removed from the policy while this backup was waiting"); err != nil {
				s.logger.Error("failed to mark destination skipped",
					zap.String("destination_id", destID.String()),
					zap.Error(err),
				)
			}
			continue
		}
		remaining = append(remaining, policyDests[i])
	}

	return s.startBackup(ctx, job, policy, remaining, admit)
}

// startBackup builds a complete JobAssignment with the full backup payload and
// sends it to the agent via AgentManager. It loads full destination records
// (including decrypted credentials) so the agent has everything it needs
// without making additional calls back to the server.
//
// admit claims the busy gate of every destination the job runs against
// (issue #130), all at once or none (issue #285). When it refuses, nothing is
// sent and destqueue.ErrNotAdmitted is returned: the caller queues the job, or
// leaves it queued. errClaimFailed asks for the same.
func (s *Scheduler) startBackup(ctx context.Context, job *db.Job, policy *db.Policy, policyDests []repositories.PolicyDestinationWithName, admit destqueue.AdmitFunc) error {
	destPayloads := make([]destinationPayload, 0, len(policyDests))
	destIDs := make([]uuid.UUID, 0, len(policyDests))
	disabled := 0
	for _, pd := range policyDests {
		dest, err := s.dests.GetByID(ctx, pd.DestinationID)
		if err != nil {
			s.logger.Error("failed to load destination for dispatch",
				zap.String("destination_id", pd.DestinationID.String()),
				zap.Error(err),
			)
			continue
		}
		// A disabled destination is skipped. A job created while it was
		// enabled has a record for it (it was disabled while the job waited):
		// close that record; a fresh run has none.
		if !dest.Enabled {
			disabled++
			now := time.Now().UTC()
			if err := s.jobs.UpdateDestinationStatus(ctx, job.ID, dest.ID, "skipped", nil, &now, "", 0,
				"destination disabled"); err != nil && !errors.Is(err, repositories.ErrNotFound) {
				s.logger.Error("failed to mark disabled destination skipped",
					zap.String("destination_id", dest.ID.String()),
					zap.Error(err),
				)
			}
			continue
		}

		destIDs = append(destIDs, pd.DestinationID)
		// A backup only ever gets the backup credentials, never the
		// maintenance ones that can delete (ADR 0031).
		backupDest := destutil.ForRole(dest, destutil.RoleBackup)
		destPayloads = append(destPayloads, destinationPayload{
			DestinationID: dest.ID.String(),
			Type:          dest.Type,
			RepoURL:       destutil.BuildRepoURL(backupDest),
			Credentials:   string(backupDest.Credentials), // decrypted by EncryptedString scanner
			Config:        backupDest.Config,
			Env:           destutil.BuildEnv(backupDest),
			Priority:      pd.Priority,
			RepoMustExist: dest.RepoInitializedAt != nil,
		})
	}

	// Out of time: a destination that did not load is not an unavailable one.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %w", errClaimFailed, err)
	}

	// No destination could be loaded: sending the job would run the hooks, back
	// up to nothing and report success (issue #283). Close it as failed instead
	// so the user learns the backup did not happen.
	if len(destPayloads) == 0 {
		errMsg := "all destinations unavailable: backup not run"
		if disabled > 0 && disabled == len(policyDests) {
			errMsg = errAllDestinationsDisabled
		}
		now := time.Now().UTC()
		if err := s.jobs.UpdateStatus(ctx, job.ID, "failed", nil, &now, errMsg); err != nil {
			return fmt.Errorf("failed to mark job without destinations as failed: %w", err)
		}
		s.logger.Warn("no destination available, backup not dispatched",
			zap.String("job_id", job.ID.String()),
			zap.String("policy_id", policy.ID.String()),
		)
		go s.pinger.ReportJob(context.WithoutCancel(ctx), job.ID, "failed", errMsg)
		if s.notifSvc != nil {
			// Detached from the dispatch timeout: a slow SMTP send must not be cut short.
			if err := s.notifSvc.NotifyJobFailed(context.WithoutCancel(ctx), notification.JobSubject{JobID: job.ID, Type: job.Type, PolicyID: policy.ID, PolicyName: policy.Name}, errMsg); err != nil {
				s.logger.Warn("failed to send job failed notification",
					zap.String("job_id", job.ID.String()),
					zap.Error(err),
				)
			}
		}
		return nil
	}

	admitted, err := admit(ctx, destIDs)
	if err != nil {
		return fmt.Errorf("%w: %w", errClaimFailed, err)
	}
	if !admitted {
		return destqueue.ErrNotAdmitted
	}

	sourcePaths, err := policyutil.SourcePaths(policy.Sources)
	if err != nil {
		return fmt.Errorf("failed to build sources list: %w", err)
	}
	sourcesFlatBytes, err := json.Marshal(sourcePaths)
	if err != nil {
		return fmt.Errorf("failed to marshal sources list: %w", err)
	}
	sourcesFlat := string(sourcesFlatBytes)

	commandSources, err := policyutil.CommandSources(policy.Sources)
	if err != nil {
		return fmt.Errorf("failed to build command sources list: %w", err)
	}
	cmdPayloads := make([]commandSourcePayload, 0, len(commandSources))
	for _, cs := range commandSources {
		cmdPayloads = append(cmdPayloads, commandSourcePayload{
			Name:    cs.Name,
			Command: cs.Command,
			Tags:    []string{fmt.Sprintf("policy:%s:command:%s", policy.ID.String(), cs.Name)},
		})
	}

	excludePatterns := s.policyStringList(policy, "exclude_patterns", policy.ExcludePatterns)
	excludeIfPresent := s.policyStringList(policy, "exclude_if_present", policy.ExcludeIfPresent)

	payload := backupPayload{
		Sources:          sourcesFlat,
		RepoPassword:     string(policy.RepoPassword), // decrypted
		Destinations:     destPayloads,
		HookPreBackup:    policy.HookPreBackup,
		HookPostBackup:   policy.HookPostBackup,
		Tags:             []string{fmt.Sprintf("policy:%s", policy.ID.String())},
		ExcludePatterns:  excludePatterns,
		CommandSources:   cmdPayloads,
		ExcludeCaches:    policy.ExcludeCaches,
		ExcludeIfPresent: excludeIfPresent,
		OneFileSystem:    policy.OneFileSystem,
		// A row written outside the API with a negative value must not
		// reach restic, which would reject the flag and fail the backup.
		LimitUploadKiB:   max(policy.LimitUploadKiB, 0),
		LimitDownloadKiB: max(policy.LimitDownloadKiB, 0),
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal job payload: %w", err)
	}

	assignment := &proto.JobAssignment{
		JobId:    job.ID.String(),
		PolicyId: policy.ID.String(),
		Type:     proto.JobType_JOB_TYPE_BACKUP,
		Payload:  payloadBytes,
	}

	if err := s.agentMgr.Dispatch(job.AgentID.String(), assignment); err != nil {
		// The agent never received this job — release the busy gates we just
		// acquired so they don't sit locked until DispatchPending's eventual
		// retry (or, worse, until orphan recovery mistakes this for a crash).
		for _, destID := range destIDs {
			if relErr := s.dests.ReleaseBusy(ctx, destID, job.ID); relErr != nil {
				s.logger.Error("failed to release destination busy gate after dispatch failure",
					zap.String("destination_id", destID.String()),
					zap.Error(relErr),
				)
			}
		}
		return fmt.Errorf("agentmanager dispatch error: %w", err)
	}

	s.logger.Info("job dispatched",
		zap.String("job_id", job.ID.String()),
		zap.String("agent_id", job.AgentID.String()),
		zap.Int("destinations", len(destPayloads)),
	)
	return nil
}

// policyStringList decodes one of a policy's JSON-array columns (field names
// it in the log). An unreadable value is logged and ignored rather than
// failing the backup, as exclude_patterns always was.
func (s *Scheduler) policyStringList(policy *db.Policy, field, raw string) []string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		s.logger.Warn("failed to parse "+field+", ignoring",
			zap.String("policy_id", policy.ID.String()),
			zap.Error(err),
		)
		return nil
	}
	return out
}
