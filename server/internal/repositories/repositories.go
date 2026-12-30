package repositories

import (
	"context"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/google/uuid"
)

// -----------------------------------------------------------------------------
// Common
// -----------------------------------------------------------------------------

// ListOptions contains common pagination and filtering options for list queries.
// SortBy/SortDesc are optional; repositories that support sorting map SortBy to
// a whitelisted column (unknown/empty values fall back to the default order).
// Repositories that don't support sorting simply ignore these fields.
type ListOptions struct {
	Limit    int
	Offset   int
	SortBy   string
	SortDesc bool
}

// PolicyDestinationWithName extends db.PolicyDestination with the denormalised
// destination name resolved via JOIN. Deleted destinations are excluded from
// all queries that return this type.
type PolicyDestinationWithName struct {
	db.PolicyDestination
	DestinationName    string
	DestinationEnabled bool
}

// -----------------------------------------------------------------------------
// UserRepository
// -----------------------------------------------------------------------------

type UserRepository interface {
	Create(ctx context.Context, user *db.User) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.User, error)
	GetByEmail(ctx context.Context, email string) (*db.User, error)
	GetByOIDC(ctx context.Context, provider, sub string) (*db.User, error)
	Update(ctx context.Context, user *db.User) error
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context, opts ListOptions) ([]db.User, int64, error)
	// CountActiveAdmins returns how many active users hold the admin role.
	CountActiveAdmins(ctx context.Context) (int64, error)
	// ListActiveAdmins returns every active user holding the admin role.
	ListActiveAdmins(ctx context.Context) ([]db.User, error)
}

// -----------------------------------------------------------------------------
// RefreshTokenRepository
// -----------------------------------------------------------------------------

type RefreshTokenRepository interface {
	Create(ctx context.Context, token *db.RefreshToken) error
	GetByHash(ctx context.Context, hash string) (*db.RefreshToken, error)
	// Consume deletes an active token so it can be redeemed only once. Returns
	// ErrNotFound when another request consumed or revoked it first: only the
	// caller that gets nil may issue new tokens.
	Consume(ctx context.Context, id uuid.UUID) error
	DeleteByHash(ctx context.Context, hash string) error
	RevokeAllForUser(ctx context.Context, userID uuid.UUID) error
	// RevokeAllForUserExcept revokes every active token except keepHash.
	// Pass an empty keepHash to revoke all.
	RevokeAllForUserExcept(ctx context.Context, userID uuid.UUID, keepHash string) error
	DeleteExpired(ctx context.Context, before time.Time) error
}

// -----------------------------------------------------------------------------
// APITokenRepository
// -----------------------------------------------------------------------------

// APITokenWithOwner is an API token with its owner's email, for the admin
// listing of every user's tokens.
type APITokenWithOwner struct {
	db.APIToken
	UserEmail string
}

type APITokenRepository interface {
	Create(ctx context.Context, token *db.APIToken) error
	// GetByHash returns the token with this hash. Expiry and the owner's
	// state are checked by the caller. Returns ErrNotFound if none matches.
	GetByHash(ctx context.Context, hash string) (*db.APIToken, error)
	// ListByUser returns a user's tokens, newest first.
	ListByUser(ctx context.Context, userID uuid.UUID) ([]db.APIToken, error)
	// CountByUser returns how many tokens a user has.
	CountByUser(ctx context.Context, userID uuid.UUID) (int64, error)
	// ListAll returns every user's tokens with their owner's email, newest
	// first.
	ListAll(ctx context.Context) ([]APITokenWithOwner, error)
	// Delete removes a token. With a non-nil userID it removes the token only
	// if that user owns it. Returns the deleted token, or ErrNotFound.
	Delete(ctx context.Context, id uuid.UUID, userID *uuid.UUID) (*db.APIToken, error)
	// DeleteByUserID removes every token of a user, when the account may be
	// in someone else's hands (the events that also end every session).
	DeleteByUserID(ctx context.Context, userID uuid.UUID) error
	// TouchLastUsed records that the token was used at t.
	TouchLastUsed(ctx context.Context, id uuid.UUID, t time.Time) error
}

// -----------------------------------------------------------------------------
// PasswordResetTokenRepository
// -----------------------------------------------------------------------------

type PasswordResetTokenRepository interface {
	Create(ctx context.Context, token *db.PasswordResetToken) error
	// GetUnusedByHash returns an unused token matching the hash. Expiry is
	// checked by the caller in Go (timezone-safe), mirroring refresh tokens.
	// Returns ErrNotFound if no unused token matches.
	GetUnusedByHash(ctx context.Context, hash string) (*db.PasswordResetToken, error)
	// Consume marks the token used. Returns ErrNotFound when it was already
	// used or deleted: only the caller that gets nil may set the password.
	Consume(ctx context.Context, id uuid.UUID) error
	// DeleteByUserID removes all reset tokens for a user, invalidating any
	// outstanding links when a new reset is requested.
	DeleteByUserID(ctx context.Context, userID uuid.UUID) error
}

// -----------------------------------------------------------------------------
// TwoFactorChallengeRepository
// -----------------------------------------------------------------------------

// TwoFactorChallengeRepository stores the interim state of a two-step login.
type TwoFactorChallengeRepository interface {
	Create(ctx context.Context, challenge *db.TwoFactorChallenge) error
	// GetUnusedByHash returns an unconsumed challenge matching the hash.
	// Expiry is checked by the caller in Go, mirroring password reset tokens.
	// Returns ErrNotFound if no unconsumed challenge matches.
	GetUnusedByHash(ctx context.Context, hash string) (*db.TwoFactorChallenge, error)
	// ReserveAttempt counts one code attempt against the challenge before the
	// code is checked, only while the challenge is unused and has fewer than
	// max attempts. Returns ErrNotFound when it is used up, so parallel
	// requests cannot get more than max codes checked.
	ReserveAttempt(ctx context.Context, id uuid.UUID, max int) error
	// Consume marks the challenge used, only if it still is unused. Returns
	// ErrNotFound when another request consumed it first.
	Consume(ctx context.Context, id uuid.UUID) error
	// DeleteByUserID removes all outstanding challenges for a user, so a new
	// login attempt invalidates any previous one.
	DeleteByUserID(ctx context.Context, userID uuid.UUID) error
}

// -----------------------------------------------------------------------------
// PasswordChangeChallengeRepository
// -----------------------------------------------------------------------------

// PasswordChangeChallengeRepository stores the interim step of a login that
// must set a new password before a session is issued.
type PasswordChangeChallengeRepository interface {
	Create(ctx context.Context, challenge *db.PasswordChangeChallenge) error
	// GetUnusedByHash returns an unconsumed challenge matching the hash.
	// Expiry is checked by the caller. Returns ErrNotFound if none matches.
	GetUnusedByHash(ctx context.Context, hash string) (*db.PasswordChangeChallenge, error)
	// Consume marks the challenge used, only if it still is unused. Returns
	// ErrNotFound when another request consumed it first.
	Consume(ctx context.Context, id uuid.UUID) error
	// DeleteByUserID removes all outstanding challenges for a user.
	DeleteByUserID(ctx context.Context, userID uuid.UUID) error
}

// -----------------------------------------------------------------------------
// RecoveryCodeRepository
// -----------------------------------------------------------------------------

// RecoveryCodeRepository stores hashed single-use two-factor recovery codes.
type RecoveryCodeRepository interface {
	// CreateBatch inserts a whole freshly generated set in one call.
	CreateBatch(ctx context.Context, codes []db.RecoveryCode) error
	// GetUnusedByHash returns an unused code matching the hash. Returns
	// ErrNotFound if no unused code matches. Callers must verify the returned
	// code belongs to the expected user.
	GetUnusedByHash(ctx context.Context, hash string) (*db.RecoveryCode, error)
	// Consume marks the code used, only if it still is unused. Returns
	// ErrNotFound when another request consumed it first.
	Consume(ctx context.Context, id uuid.UUID) error
	// CountUnused reports how many codes the user has left.
	CountUnused(ctx context.Context, userID uuid.UUID) (int64, error)
	// DeleteByUserID removes every code for a user, used when regenerating the
	// set or disabling two-factor authentication.
	DeleteByUserID(ctx context.Context, userID uuid.UUID) error
}

// -----------------------------------------------------------------------------
// OIDCProviderRepository
// -----------------------------------------------------------------------------

type OIDCProviderRepository interface {
	Create(ctx context.Context, provider *db.OIDCProvider) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.OIDCProvider, error)
	List(ctx context.Context) ([]*db.OIDCProvider, error)
	ListEnabled(ctx context.Context) ([]*db.OIDCProvider, error)
	Update(ctx context.Context, provider *db.OIDCProvider) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// -----------------------------------------------------------------------------
// NotificationProviderRepository
// -----------------------------------------------------------------------------

// NotificationProviderRepository manages the push and chat services that
// receive notification events (db.NotificationProvider).
type NotificationProviderRepository interface {
	Create(ctx context.Context, p *db.NotificationProvider) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.NotificationProvider, error)
	List(ctx context.Context) ([]*db.NotificationProvider, error)
	ListEnabled(ctx context.Context) ([]*db.NotificationProvider, error)
	Update(ctx context.Context, p *db.NotificationProvider) error
	Delete(ctx context.Context, id uuid.UUID) error
}

// -----------------------------------------------------------------------------
// AgentRepository
// -----------------------------------------------------------------------------

// AgentFilter restricts results returned by AgentRepository.ListFiltered.
// Zero values mean "no filter" for that field.
type AgentFilter struct {
	Search string // case-insensitive substring match on name
	Status string // exact match on status (e.g. "online", "offline")
}

type AgentRepository interface {
	Create(ctx context.Context, agent *db.Agent) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Agent, error)
	Update(ctx context.Context, agent *db.Agent) error
	UpdateStatus(ctx context.Context, id uuid.UUID, status string, lastSeenAt time.Time) error
	ListStale(ctx context.Context, cutoff time.Time) ([]db.Agent, error)
	MarkOfflineIfStale(ctx context.Context, id uuid.UUID, cutoff time.Time) (bool, error)
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context, opts ListOptions) ([]db.Agent, int64, error)
	ListFiltered(ctx context.Context, filter AgentFilter, opts ListOptions) ([]db.Agent, int64, error)

	// GetByCertFingerprint returns the live agent bound to the given client
	// certificate fingerprint, or ErrNotFound.
	GetByCertFingerprint(ctx context.Context, fingerprint string) (*db.Agent, error)
	// BindCertFingerprint binds an unbound agent to a client certificate.
	// Returns false when the agent is already bound (or does not exist), so
	// two certificates racing to bind the same agent cannot both win.
	BindCertFingerprint(ctx context.Context, id uuid.UUID, fingerprint string) (bool, error)
	// ResetCertFingerprint unbinds an agent: the next certificate that
	// registers as it binds it again.
	ResetCertFingerprint(ctx context.Context, id uuid.UUID) error

	// TotalCount returns the count of all non-deleted agents in the database.
	// Used by telemetry to report the registered agent count regardless of
	// whether agents are currently connected.
	TotalCount(ctx context.Context) int
}

// -----------------------------------------------------------------------------
// DestinationRepository
// -----------------------------------------------------------------------------

// DestinationFilter restricts results returned by DestinationRepository.ListFiltered.
// Zero values mean "no filter" for that field.
type DestinationFilter struct {
	Search string // case-insensitive substring match on name
}

type DestinationRepository interface {
	Create(ctx context.Context, destination *db.Destination) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Destination, error)
	// GetByIDIncludingDeleted is GetByID without the soft-delete filter.
	GetByIDIncludingDeleted(ctx context.Context, id uuid.UUID) (*db.Destination, error)
	Update(ctx context.Context, destination *db.Destination) error
	// UpdateRepoSize refreshes only the cached restic repository size and its
	// timestamp, leaving all other destination fields untouched.
	UpdateRepoSize(ctx context.Context, id uuid.UUID, sizeBytes int64, at time.Time) error
	// MarkRepoInitialized records that the destination's repository exists,
	// unless that is already recorded.
	MarkRepoInitialized(ctx context.Context, id uuid.UUID, at time.Time) error
	// ResetRepoInitialized forgets that the destination's repository exists,
	// so the next backup creates one, and starts the integrity check coverage
	// over: CheckRollingNext back to 1, LastFullCoverageAt cleared,
	// and RepoEpoch raised so checks already running do not count.
	ResetRepoInitialized(ctx context.Context, id uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context, opts ListOptions) ([]db.Destination, int64, error)
	ListFiltered(ctx context.Context, filter DestinationFilter, opts ListOptions) ([]db.Destination, int64, error)

	// ListPoliciesByDestination returns every live (non-deleted) policy
	// attached to a destination via policy_destinations. Used by the
	// retention scheduler to know which restic tags to sweep, and by the
	// one-time migration backfill.
	ListPoliciesByDestination(ctx context.Context, destinationID uuid.UUID) ([]db.Policy, error)

	// ListByMaintenanceAgent returns every live destination whose retention
	// sweeps and integrity checks run on the given agent.
	ListByMaintenanceAgent(ctx context.Context, agentID uuid.UUID) ([]db.Destination, error)

	// PolicyCountsByDestination returns, for every destination with at least
	// one live policy attached, how many such policies there are. Used to
	// surface "shared by N policies" in the GUI.
	PolicyCountsByDestination(ctx context.Context) (map[uuid.UUID]int64, error)

	// ListWithRetentionSchedule returns every enabled, non-append-only
	// destination with a non-empty RetentionSchedule — the set the
	// retention scheduler registers a gocron job for on Start.
	ListWithRetentionSchedule(ctx context.Context) ([]db.Destination, error)

	// ListWithCheckSchedule returns every destination with integrity checks
	// enabled and a non-empty CheckSchedule — the set the check scheduler
	// registers a gocron job for on Start.
	ListWithCheckSchedule(ctx context.Context) ([]db.Destination, error)

	// UpdateLastCheck records the terminal status of a destination's most
	// recent integrity check job.
	UpdateLastCheck(ctx context.Context, destinationID, jobID uuid.UUID, status string, at time.Time) error
	// RecordCheckCoverage records the pack data a successful integrity check
	// read. parts == 0 is a full read: LastFullCoverageAt becomes at. Otherwise
	// the check read part `part` of `parts` of a rolling check: the
	// destination's next part advances (wrapping to 1 after the last), and
	// the last part completes the cycle, which sets LastFullCoverageAt. Only
	// a destination still in mode "rolling" with the same number of parts and
	// still waiting for this part advances, so a check whose settings changed
	// while it ran changes nothing. Neither does a check of a repository the
	// destination no longer has: repoEpoch is its RepoEpoch when the check
	// was created.
	RecordCheckCoverage(ctx context.Context, destinationID uuid.UUID, repoEpoch, part, parts int, at time.Time) error

	// ListForStaleness returns every live destination with a retention or
	// check staleness alert, or with a breach still recorded.
	ListForStaleness(ctx context.Context) ([]db.Destination, error)
	// SetStaleSince records (since non-nil) or clears (nil) the breach of the
	// staleness alert of kind (db.StaleKindRetention or db.StaleKindCheck).
	// It reports whether it changed anything: recording a breach already
	// recorded, or clearing one that is not, is a no-op, so two sweeps can
	// never report the same breach twice.
	SetStaleSince(ctx context.Context, id uuid.UUID, kind string, since *time.Time) (bool, error)

	// Destination locks (issues #130, #319): the server-side gate on a
	// destination's repository, instead of relying only on restic's own lock
	// file (see agent/internal/restic/wrapper.go's withLockRetry, which only
	// recovers a stale lock from a dead process). Backups hold their
	// destinations shared and run side by side; a retention sweep or an
	// integrity check holds its destination exclusive.
	//
	// A shared claim still takes a destination whose repository is not known to
	// exist yet exclusive, so the first backups of a new repository never run
	// `restic init` at the same time (issue #604).
	//
	// TryAcquireBusyAll claims every listed destination for jobID in mode
	// (db.LockShared, db.LockExclusive) in one transaction, or none of them
	// (issue #285): a job never holds part of what it needs while waiting for
	// the rest. A false, nil-error return means a conflicting hold exists —
	// callers queue the job, it is not a failure.
	TryAcquireBusyAll(ctx context.Context, destinationIDs []uuid.UUID, jobID uuid.UUID, mode string) (bool, error)
	// ReleaseBusy releases jobID's hold on the destination; a no-op when it
	// has none, so a stale/duplicate release never frees another job's hold.
	ReleaseBusy(ctx context.Context, destinationID, jobID uuid.UUID) error
	// ReleaseBusyForJobs releases every hold of a set of jobs.
	ReleaseBusyForJobs(ctx context.Context, jobIDs []uuid.UUID) error
	// ReleaseStaleBusy clears every hold of a job that is no longer
	// pending/waiting/running. Run at server startup.
	ReleaseStaleBusy(ctx context.Context) (int64, error)
	// ListLocks returns the holds of active jobs on the given destinations,
	// oldest first.
	ListLocks(ctx context.Context, destinationIDs []uuid.UUID) ([]db.DestinationLock, error)

	// Maintenance mode (ADR 0026). While a destination is in maintenance,
	// TryAcquireBusyAll refuses every claim on it, so jobs wait in the queue.
	//
	// StartMaintenance puts the destination in maintenance until
	// EndMaintenance, which is refused with ErrRepairInProgress while a repair
	// of it is pending or running.
	StartMaintenance(ctx context.Context, id uuid.UUID, by string) error
	EndMaintenance(ctx context.Context, id uuid.UUID) error
	// ClaimForRepair admits an existing repair job, or refuses it with
	// ErrDestinationBusy or ErrRepairInProgress; auto reports that the
	// destination was not in maintenance and now is for the job's duration.
	ClaimForRepair(ctx context.Context, destinationID, jobID uuid.UUID, by string) (auto bool, err error)
	// ClearEndedMaintenance clears the maintenance columns of destinations
	// whose maintenance was started by a repair that has ended.
	ClearEndedMaintenance(ctx context.Context) (int64, error)
}

// -----------------------------------------------------------------------------
// PolicyRepository
// -----------------------------------------------------------------------------

type PolicyRepository interface {
	Create(ctx context.Context, policy *db.Policy) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Policy, error)

	// GetByIDWithDestinations retrieves a policy together with its associated
	// PolicyDestination records. The destinations are returned as a separate
	// slice rather than embedded in the Policy struct, because GORM cannot
	// auto-resolve UUID-typed foreign keys. Callers iterate the slice directly.
	// Destinations that have been deleted are excluded automatically.
	GetByIDWithDestinations(ctx context.Context, id uuid.UUID) (*db.Policy, []PolicyDestinationWithName, error)

	Update(ctx context.Context, policy *db.Policy) error
	Delete(ctx context.Context, id uuid.UUID) error
	List(ctx context.Context, opts ListOptions) ([]db.Policy, int64, error)
	ListByAgent(ctx context.Context, agentID uuid.UUID) ([]db.Policy, error)
	ListEnabled(ctx context.Context) ([]db.Policy, error)
	UpdateSchedule(ctx context.Context, id uuid.UUID, lastRunAt, nextRunAt time.Time) error
	UpdateNextRunAt(ctx context.Context, id uuid.UUID, nextRunAt time.Time) error

	// ListForStaleness returns every live policy with a staleness alert, or
	// with a breach still recorded.
	ListForStaleness(ctx context.Context) ([]db.Policy, error)
	// SetStaleSince records (since non-nil) or clears (nil) the breach of the
	// policy's staleness alert, and reports whether it changed anything, as
	// DestinationRepository.SetStaleSince does.
	SetStaleSince(ctx context.Context, id uuid.UUID, since *time.Time) (bool, error)

	// ActivePoliciesCount returns the count of enabled, non-deleted policies.
	// Used by telemetry.
	ActivePoliciesCount(ctx context.Context) int

	// CreateWithDestinations and UpdateWithDestinations write a policy and
	// its destination associations in one transaction. A nil dests leaves
	// the associations of an update unchanged.
	CreateWithDestinations(ctx context.Context, policy *db.Policy, dests []db.PolicyDestination) error
	UpdateWithDestinations(ctx context.Context, policy *db.Policy, dests []db.PolicyDestination) error

	// PolicyDestination
	AddDestination(ctx context.Context, pd *db.PolicyDestination) error
	RemoveDestination(ctx context.Context, policyID, destinationID uuid.UUID) error
	DeleteDestinationAssociations(ctx context.Context, destinationID uuid.UUID) error
	// GetDestinations returns the destination associations of a policy ordered by
	// priority. It does not filter soft-deleted destinations: deleting one removes
	// its associations (DeleteDestinationAssociations).
	GetDestinations(ctx context.Context, policyID uuid.UUID) ([]PolicyDestinationWithName, error)
}

// -----------------------------------------------------------------------------
// JobRepository
// -----------------------------------------------------------------------------

// JobFilter restricts the result set returned by JobRepository.ListFiltered.
// Zero values mean "no filter" for that field.
type JobFilter struct {
	Status        string     // e.g. "pending", "running", "succeeded", "failed", "cancelled"
	Type          string     // e.g. "backup", "restore"
	PolicyID      *uuid.UUID // jobs of this policy
	AgentID       *uuid.UUID // jobs run by this agent
	DestinationID *uuid.UUID // jobs that wrote to or swept this destination
}

type JobRepository interface {
	Create(ctx context.Context, job *db.Job) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Job, error)
	GetByIDWithDetails(ctx context.Context, id uuid.UUID) (*JobWithNames, []JobDestinationWithName, []JobDestinationCommandWithName, []db.JobRetentionTag, []db.JobLog, error)
	GetByIDWithDestinations(ctx context.Context, id uuid.UUID) (*JobWithNames, []JobDestinationWithName, []JobDestinationCommandWithName, error)
	Update(ctx context.Context, job *db.Job) error
	UpdateStatus(ctx context.Context, id uuid.UUID, status string, startedAt *time.Time, endedAt *time.Time, errMsg string) error
	MarkRunningJobsInterruptedForAgent(ctx context.Context, agentID uuid.UUID, errMsg string) (int64, error)
	MarkRunningJobsInterrupted(ctx context.Context, errMsg string) (int64, error)
	MarkResumeExhausted(ctx context.Context, id uuid.UUID, errMsg string) error
	List(ctx context.Context, opts ListOptions) ([]JobWithNames, int64, error)
	ListFiltered(ctx context.Context, filter JobFilter, opts ListOptions) ([]JobWithNames, int64, error)
	ListByPolicy(ctx context.Context, policyID uuid.UUID, opts ListOptions) ([]JobWithNames, int64, error)
	ListByAgentAndStatus(ctx context.Context, agentID uuid.UUID, jobStatus string, opts ListOptions) ([]JobWithNames, error)
	HasJobForPolicyAfter(ctx context.Context, policyID uuid.UUID, after time.Time) (bool, error)
	// ListRecentBackupsByPolicies returns up to perPolicy of each policy's
	// most recent backup jobs, newest first, keyed by policy ID, in a single
	// query. Policies without any backup job are absent from the map. Only
	// ID, PolicyID, Status, CreatedAt, StartedAt and EndedAt are filled.
	ListRecentBackupsByPolicies(ctx context.Context, policyIDs []uuid.UUID, perPolicy int) (map[uuid.UUID][]db.Job, error)
	HasPendingJob(ctx context.Context, policyID uuid.UUID) (bool, error)
	// LastSucceededBackups returns each policy's most recent succeeded
	// backup, keyed by policy ID. Policies without one are absent.
	LastSucceededBackups(ctx context.Context) (map[uuid.UUID]LastRun, error)
	// LastSucceededByDestination returns, for each destination, its most
	// recent succeeded job of jobType ("retention", "check"), keyed by
	// destination ID. Destinations without one are absent.
	LastSucceededByDestination(ctx context.Context, jobType string) (map[uuid.UUID]LastRun, error)
	// ListEndedBetween returns the jobs that reached a terminal status with
	// an end time in (from, to], ordered by start time, for the job report
	// email. A job still running at to is not included: it ends after to and
	// is listed by the next call.
	ListEndedBetween(ctx context.Context, from, to time.Time) ([]JobReportRow, error)

	// Destination queue (issue #285). A job whose destinations are held by
	// another operation waits in status "waiting" until all of them are free.
	//
	// ListWaiting returns waiting jobs oldest first — the queue order.
	ListWaiting(ctx context.Context, limit int) ([]db.Job, error)
	// ListPendingBefore returns pending jobs whose status last changed before
	// cutoff, oldest first — the ones the queue timeout fails (issue #325).
	ListPendingBefore(ctx context.Context, cutoff time.Time, limit int) ([]db.Job, error)
	// HasWaitingForDestinations reports whether a waiting job other than
	// excludeJobID needs any of the given destinations in a mode that
	// conflicts with mode, so a new job queues behind it instead of
	// overtaking it.
	HasWaitingForDestinations(ctx context.Context, destinationIDs []uuid.UUID, excludeJobID uuid.UUID, mode string) (bool, error)
	// HasActiveJobOfType reports whether a job of jobType ("retention",
	// "check") for the destination is already pending, waiting or running, so
	// a new one is not queued right behind one that will do the same work.
	HasActiveJobOfType(ctx context.Context, jobType string, destinationID uuid.UUID) (bool, error)
	// ListQueuedDestinationIDs returns the destinations a queued job still
	// has to run against: its job_destinations rows not yet resolved.
	ListQueuedDestinationIDs(ctx context.Context, jobID uuid.UUID) ([]uuid.UUID, error)

	// JobDestination
	CreateDestination(ctx context.Context, jd *db.JobDestination) error
	ListDestinationsByJob(ctx context.Context, jobID uuid.UUID) ([]JobDestinationWithName, error)
	UpdateDestinationStatus(ctx context.Context, jobID uuid.UUID, destID uuid.UUID, status string, startedAt *time.Time, endedAt *time.Time, snapshotID string, sizeBytes int64, errMsg string) error

	// JobDestinationCommand
	UpsertDestinationCommandResult(ctx context.Context, jobID, destID uuid.UUID, sourceName, status string, startedAt, endedAt *time.Time, snapshotID string, sizeBytes int64, errMsg string) error
	ListDestinationCommandsByJob(ctx context.Context, jobID uuid.UUID) ([]JobDestinationCommandWithName, error)

	// JobRetentionTag — one row per restic tag swept within a standalone
	// retention job (JOB_TYPE_FORGET), one per policy attached to the
	// destination (see policyutil.CommandSources for the command-source tags
	// included alongside each policy's bare tag).
	CreateRetentionTag(ctx context.Context, t *db.JobRetentionTag) error
	UpdateRetentionTagStatus(ctx context.Context, jobID, destID uuid.UUID, tag, status string, startedAt, endedAt *time.Time, errMsg string) error
	ListRetentionTagsByJob(ctx context.Context, jobID uuid.UUID) ([]db.JobRetentionTag, error)

	// JobLog
	BulkCreateLogs(ctx context.Context, logs []db.JobLog) error
	GetLogs(ctx context.Context, jobID uuid.UUID) ([]db.JobLog, error)

	// Log retention. PruneLogsByLevel deletes job_logs rows whose level is in
	// levels and whose timestamp is before the cutoff, in batches of batchSize
	// so a large first cleanup does not hold a long write lock. ReclaimLogSpace
	// returns freed disk space to the filesystem (driver-aware).
	PruneLogsByLevel(ctx context.Context, levels []string, before time.Time, batchSize int) (int64, error)
	ReclaimLogSpace(ctx context.Context) error
}

// -----------------------------------------------------------------------------
// SnapshotRepository
// -----------------------------------------------------------------------------

type SnapshotRepository interface {
	Create(ctx context.Context, snapshot *db.Snapshot) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Snapshot, error)
	GetByIDWithNames(ctx context.Context, id uuid.UUID) (*SnapshotWithNames, error)
	Delete(ctx context.Context, id uuid.UUID) error
	DeleteStaleByDestination(ctx context.Context, destinationID uuid.UUID, liveIDs []string, cutoff time.Time) (int64, error)
	ExistsBySnapshotIDAndDestination(ctx context.Context, snapshotID string, destinationID uuid.UUID) (bool, error)
	FillMissingSummary(ctx context.Context, destinationID uuid.UUID, snapshotID string, fileCount int64, summary db.SnapshotSummary) (bool, error)
	List(ctx context.Context, opts ListOptions) ([]SnapshotWithNames, int64, error)
	ListByPolicy(ctx context.Context, policyID uuid.UUID, opts ListOptions) ([]SnapshotWithNames, int64, error)
	ListByDestination(ctx context.Context, destinationID uuid.UUID, opts ListOptions) ([]SnapshotWithNames, int64, error)
}

// -----------------------------------------------------------------------------
// NotificationRepository
// -----------------------------------------------------------------------------

type NotificationRepository interface {
	Create(ctx context.Context, notification *db.Notification) error
	GetByID(ctx context.Context, id uuid.UUID) (*db.Notification, error)
	MarkAsRead(ctx context.Context, id uuid.UUID) error
	MarkAllAsRead(ctx context.Context, userID uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID) error
	ListByUser(ctx context.Context, userID uuid.UUID, opts ListOptions) ([]db.Notification, int64, error)
	DeleteReadOlderThan(ctx context.Context, t time.Time) error

	// Delivery queue — used by the notification retrier goroutine.

	// CreateDelivery inserts a new delivery row for the given channel type.
	CreateDelivery(ctx context.Context, d *db.NotificationDelivery) error

	// UpdateDelivery persists a delivery row after a send attempt (status,
	// attempts, last_error, next_retry_at are the fields typically changed).
	UpdateDelivery(ctx context.Context, d *db.NotificationDelivery) error

	// ListPendingDeliveries returns up to limit delivery rows whose status is
	// "pending" and whose next_retry_at is at or before `before`.
	// Used by the retrier to find work to process.
	ListPendingDeliveries(ctx context.Context, before time.Time, limit int) ([]*db.NotificationDelivery, error)

	// ListDeliveriesByStatus returns delivery rows filtered by status, ordered
	// newest first. Used by the admin queue visibility endpoint.
	ListDeliveriesByStatus(ctx context.Context, status string, opts ListOptions) ([]db.NotificationDelivery, int64, error)
}

// -----------------------------------------------------------------------------
// AuditRepository
// -----------------------------------------------------------------------------

// AuditRepository provides append-only access to the audit_log table.
// Records are never updated or deleted — only created and listed.
type AuditRepository interface {
	Create(ctx context.Context, entry *db.AuditLog) error
	List(ctx context.Context, filter AuditFilter, opts ListOptions) ([]db.AuditLog, int64, error)
}

// AuditFilter restricts the result set returned by AuditRepository.List.
// Zero values mean "no filter" for that field.
type AuditFilter struct {
	UserID       *uuid.UUID
	Action       string // prefix match: "policy." matches all policy events
	ResourceType string
	// APITokenID keeps the entries written for requests made with that API
	// token.
	APITokenID *uuid.UUID
	From       *time.Time
	To         *time.Time
}

// -----------------------------------------------------------------------------
// SettingsRepository
// -----------------------------------------------------------------------------

// SettingsRepository manages server configuration key-value pairs.
// It is the single point of access for the settings table — no other component
// should read or write settings directly.
type SettingsRepository interface {
	// Get retrieves a single setting by key. Returns ErrNotFound if absent.
	Get(ctx context.Context, key string) (*db.Setting, error)

	// Set creates or updates a setting (upsert semantics).
	Set(ctx context.Context, key string, value db.EncryptedString) error

	// GetMany retrieves multiple settings by key prefix (e.g. "smtp." returns
	// all SMTP settings). Returns an empty slice if none match.
	GetMany(ctx context.Context, prefix string) ([]db.Setting, error)

	// Delete removes a setting. No-op if the key does not exist.
	Delete(ctx context.Context, key string) error
}
