package db

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// base contains the common fields shared by all models.
// ID uses UUID v7 (time-ordered) for efficient B-tree indexing and natural
// chronological ordering without a separate created_at sort. CreatedAt and
// UpdatedAt are managed automatically by GORM.
type Base struct {
	ID        uuid.UUID `gorm:"type:text;primaryKey"`
	CreatedAt time.Time `gorm:"not null"`
	UpdatedAt time.Time `gorm:"not null"`
}

// BeforeCreate generates a new UUID v7 if the ID is not already set.
// This ensures every record has a valid time-ordered ID before insertion.
func (b *Base) BeforeCreate(tx *gorm.DB) error {
	if b.ID == (uuid.UUID{}) {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		b.ID = id
	}
	return nil
}

// softDelete extends base with a nullable DeletedAt field for soft deletion.
// GORM automatically filters out soft-deleted records from all queries unless
// Unscoped() is used explicitly.
type SoftDelete struct {
	Base
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

// -----------------------------------------------------------------------------
// Users & Auth
// -----------------------------------------------------------------------------

// User represents a local or OIDC-authenticated user.
// Password is only set for local accounts — OIDC users authenticate via the
// provider and have an empty Password field.
type User struct {
	Base
	Email        string          `gorm:"uniqueIndex;not null"`
	Password     EncryptedString `gorm:"type:text"` // empty for OIDC users
	DisplayName  string          `gorm:"not null"`
	Role         string          `gorm:"not null;default:'user'"`         // "admin" or "user"
	IsActive     bool            `gorm:"not null;default:true"`           // false = account disabled
	OIDCProvider string          `gorm:"column:oidc_provider;default:''"` // provider ID if OIDC user
	OIDCSub      string          `gorm:"column:oidc_sub;default:''"`      // subject claim from OIDC token
	LastLoginAt  *time.Time
	// TOTPSecret is the base32 TOTP shared secret, encrypted at rest. Empty
	// means no secret. A non-empty secret with TwoFactorEnabled false is a
	// pending enrollment that was never confirmed.
	TOTPSecret       EncryptedString `gorm:"type:text"`
	TwoFactorEnabled bool            `gorm:"not null;default:false"`
	// MustChangePassword stops a local login before any session is issued
	// and asks for a new password. Set by an admin with Set password.
	MustChangePassword bool `gorm:"not null;default:false"`
}

// RefreshToken stores a hashed refresh token associated with a user session.
// The raw token is never stored — only its SHA-256 hash. Tokens are rotated
// on every use and expire after 7 days.
type RefreshToken struct {
	Base
	UserID    uuid.UUID `gorm:"type:text;not null;index"`
	TokenHash string    `gorm:"not null;uniqueIndex"` // SHA-256 hex of the raw token
	ExpiresAt time.Time `gorm:"not null;index"`
	RevokedAt *time.Time
	UserAgent string
	IPAddress string
	// SessionExpiresAt is the absolute deadline of an OIDC session, copied on
	// every rotation so refreshing cannot extend it. nil = no deadline (local
	// logins).
	SessionExpiresAt *time.Time
}

// APIToken is a long-lived credential a user creates for a program that reads
// the API on their behalf, such as a Home Assistant integration (ADR 0027).
// The raw token is shown once at creation and never stored: only its SHA-256
// hash. A token is read-only whatever its owner's role: it authenticates GET
// requests with the rights of the "user" role. It stops working when it
// expires, when it is revoked (the row is deleted) and while its owner is
// disabled; deleting the owner deletes it.
type APIToken struct {
	Base
	UserID    uuid.UUID `gorm:"type:text;not null;index"`
	Name      string    `gorm:"not null"`
	TokenHash string    `gorm:"not null;uniqueIndex"` // SHA-256 hex of the raw token
	// Hint is the start of the raw token ("ark_" and a few characters), kept
	// so a user can tell their tokens apart. It is not enough to guess one.
	Hint string `gorm:"not null"`
	// Scope is "read", "operate" or "write" (ADR 0030): what the token may
	// do, capped at each request by its owner's role.
	Scope      string `gorm:"not null;default:'read'"`
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
}

// TableName maps to the migration-created table name.
func (APIToken) TableName() string { return "api_tokens" }

// PasswordResetToken stores a hashed, single-use token for the self-service
// password reset flow. Only local accounts can reset their password — OIDC
// users are managed by their identity provider. The raw token is never stored:
// only its SHA-256 hash. Tokens expire after a short window and are consumed
// (UsedAt set) on the first successful reset.
type PasswordResetToken struct {
	Base
	UserID    uuid.UUID  `gorm:"type:text;not null;index"`
	TokenHash string     `gorm:"not null;index"` // SHA-256 hex of the raw token
	ExpiresAt time.Time  `gorm:"not null"`
	UsedAt    *time.Time // nil = not yet used
}

// TwoFactorChallenge is the short-lived interim state of a two-step login: the
// password has been verified but the TOTP code has not. Only the SHA-256 hash
// of the challenge token is stored — the raw token is returned to the client
// once and echoed back on the second step. Attempts counts failed codes; the
// challenge is consumed (UsedAt set) on success or after too many failures.
type TwoFactorChallenge struct {
	Base
	UserID    uuid.UUID  `gorm:"type:text;not null;index"`
	TokenHash string     `gorm:"not null;index"` // SHA-256 hex of the raw token
	Attempts  int        `gorm:"not null;default:0"`
	ExpiresAt time.Time  `gorm:"not null"`
	UsedAt    *time.Time // nil = still usable
	// SessionExpiresAt carries the OIDC session deadline to the tokens issued
	// once the code is verified. nil for local logins.
	SessionExpiresAt *time.Time
}

// PasswordChangeChallenge is the short-lived interim state of a login whose
// account must change its password: the password (and the second factor, when
// enabled) has been verified, but no session is issued until a new password is
// set. Only the SHA-256 hash of the token is stored. It is single-use (UsedAt).
type PasswordChangeChallenge struct {
	Base
	UserID    uuid.UUID  `gorm:"type:text;not null;index"`
	TokenHash string     `gorm:"not null;index"` // SHA-256 hex of the raw token
	ExpiresAt time.Time  `gorm:"not null"`
	UsedAt    *time.Time // nil = still usable
}

// RecoveryCode is a single-use fallback credential issued when a user enables
// two-factor authentication. Only the SHA-256 hash of the normalised code is
// stored; the raw codes are shown to the user exactly once.
type RecoveryCode struct {
	Base
	UserID   uuid.UUID  `gorm:"type:text;not null;index"`
	CodeHash string     `gorm:"not null;index"` // SHA-256 hex of the normalised code
	UsedAt   *time.Time // nil = not yet used
}

// OIDCProvider stores the configuration for an external OIDC identity provider.
// ClientSecret is encrypted at rest. Multiple providers are supported.
// The callback URL is computed server-side as {base_url}/auth/oidc/callback
// and is not stored in the database.
type OIDCProvider struct {
	Base
	Name         string          `gorm:"not null"`
	Issuer       string          `gorm:"not null"`
	ClientID     string          `gorm:"not null"`
	ClientSecret EncryptedString `gorm:"type:text;not null"`
	Scopes       string          `gorm:"not null;default:'openid email profile'"` // space-separated
	Enabled      bool            `gorm:"not null;default:false"`
	// GroupsClaim names the ID token / UserInfo claim holding the user's
	// groups. Required when AllowedGroups or AdminGroups is set.
	GroupsClaim string `gorm:"not null;default:''"`
	// AllowedGroups restricts sign-in to members of at least one of these
	// groups; empty allows every user of the IdP.
	AllowedGroups string `gorm:"not null;default:''"` // comma-separated
	// AdminGroups grants the admin role to their members and the user role to
	// everyone else, re-evaluated on every login; empty leaves roles alone.
	AdminGroups string `gorm:"not null;default:''"` // comma-separated
	// SessionMaxHours caps how long a session started through this provider
	// lasts before the user must sign in at the IdP again.
	SessionMaxHours int `gorm:"not null;default:12"`
}

// TableName overrides GORM's default naming convention, which would produce
// "o_id_c_providers" by splitting each uppercase letter as a word boundary.
func (OIDCProvider) TableName() string { return "oidc_providers" }

// -----------------------------------------------------------------------------
// Agents
// -----------------------------------------------------------------------------

// Agent represents a registered backup agent running on a remote machine.
// Agents connect to the server via a persistent gRPC stream (pull pattern) and
// do not expose any ports. The RegistrationToken is used only during the initial
// handshake and is cleared after successful registration.
type Agent struct {
	SoftDelete
	Name       string `gorm:"not null"`
	Hostname   string `gorm:"not null"`
	IPAddress  string `gorm:"not null;default:''"`
	OS         string `gorm:"not null;default:''"`
	Arch       string `gorm:"not null;default:''"`
	Version    string `gorm:"not null;default:''"`
	Status     string `gorm:"not null;default:'offline'"` // "online", "offline", "error"
	LastSeenAt *time.Time
	// DockerAvailable is true when the agent can reach the Docker daemon on its host.
	// Advertised by the agent in the Register RPC via AgentCapabilities.docker.
	// Used by the GUI to show or hide the Docker volume source option in the policy form.
	DockerAvailable bool `gorm:"not null;default:false"`
	// ResticVersion and RcloneVersion are the versions of the binaries
	// embedded in the agent, reported on every registration; empty for
	// agents that predate the report.
	ResticVersion string `gorm:"not null;default:''"`
	RcloneVersion string `gorm:"not null;default:''"`
	// RepairAvailable is true when the agent reported AgentCapabilities.repair:
	// it handles repair jobs (ADR 0026). The server refuses a repair on a
	// maintenance agent without it, such as an agent older than repairs.
	RepairAvailable bool `gorm:"not null;default:false"`
	// RepositoryRetentionAvailable is true when the agent reported
	// AgentCapabilities.repository_retention: it runs the repository-wide
	// retention pass and its preview (issue #559). The server refuses the
	// repository retention scope on a maintenance agent without it.
	RepositoryRetentionAvailable bool `gorm:"not null;default:false"`
	// CertFingerprint is the hex SHA-256 of the mTLS client certificate the
	// agent is bound to; nil until its first registration with one. Read-only
	// for GORM so that Save on a stale copy can never undo a binding: it is
	// written only by AgentRepository.BindCertFingerprint/ResetCertFingerprint.
	CertFingerprint *string `gorm:"->"`
}

// -----------------------------------------------------------------------------
// Destinations
// -----------------------------------------------------------------------------

// Destination represents a backup storage target. Credentials are encrypted at
// rest via EncryptedString. The Config field holds provider-specific settings
// serialized as JSON (e.g. bucket name, endpoint, region for S3).
type Destination struct {
	SoftDelete
	Name        string          `gorm:"not null"`
	Type        string          `gorm:"not null"`               // "local", "s3", "sftp", "rest", "rclone"
	Credentials EncryptedString `gorm:"type:text"`              // JSON, encrypted
	Config      string          `gorm:"type:text;default:'{}'"` // JSON, not sensitive
	Enabled     bool            `gorm:"not null;default:true"`
	// MaintenanceCredentials is an optional second credential set (JSON,
	// encrypted), the one allowed to delete from the repository (ADR 0031).
	// When it is set, only the jobs of the maintenance agent (RetentionAgentID:
	// retention sweeps, integrity checks, repairs) receive it, and backups
	// keep Credentials, which can then be credentials without delete rights.
	// Empty means every job uses Credentials, as before. Accepted for s3 and
	// rest destinations only; see destutil.ForRole.
	MaintenanceCredentials EncryptedString `gorm:"type:text"`
	// RepoSizeBytes is the real deduplicated on-disk size of this destination's
	// restic repository (from `restic stats --mode raw-data`), refreshed after
	// each backup. Zero until the first backup or import completes.
	RepoSizeBytes     int64      `gorm:"not null;default:0"`
	RepoSizeUpdatedAt *time.Time `gorm:""`
	// RepoInitializedAt is when the restic repository was first known to
	// exist (the first job or snapshot sync that succeeded against it); nil
	// until then. Once set, a backup never runs `restic init` again, so a
	// repository that has gone missing — an unmounted disk, an emptied bucket —
	// fails the backup instead of being replaced by an empty one. Read-only
	// for GORM so that Save on a stale copy can never set or clear it: it is
	// written only by DestinationRepository.MarkRepoInitialized and
	// ResetRepoInitialized.
	RepoInitializedAt *time.Time `gorm:"->"`
	// RepoPassword is the Restic repository password. Originally populated
	// only for destinations whose snapshots were imported from a pre-existing
	// repository (browse/restore of those has no policy to take the password
	// from); now also the password the retention agent uses to unlock this
	// destination's repository for a standalone retention sweep, backfilled
	// from whichever policy was attached to this destination at the time
	// retention moved here (see the one-time migration backfill in
	// cmd/server/main.go). Any policy attached to a given destination shares
	// the same physical repository, so any one of their passwords is correct.
	RepoPassword EncryptedString `gorm:"type:text"`

	// Retention — one configuration per destination, applied uniformly to
	// every policy's own snapshot-tag pool here (see policy_destinations and
	// the "policy:<id>" restic tag convention). Moved off Policy so retention
	// runs on its own schedule, detached from any single backup job — see
	// server/internal/retentionscheduler.
	RetentionLast     int    `gorm:"not null;default:0"`
	RetentionHourly   int    `gorm:"not null;default:0"`
	RetentionDaily    int    `gorm:"not null;default:0"`
	RetentionWeekly   int    `gorm:"not null;default:0"`
	RetentionMonthly  int    `gorm:"not null;default:0"`
	RetentionYearly   int    `gorm:"not null;default:0"`
	RetentionSchedule string `gorm:"not null;default:''"` // cron expression; "" = unconfigured
	RetentionEnabled  bool   `gorm:"not null;default:false"`
	// RetentionAgentID is the connected agent responsible for running this
	// destination's retention sweeps. Explicit and admin-chosen — a
	// destination has no other owning agent (any number of policies, on any
	// agents, can write here). nil = not yet assigned.
	RetentionAgentID *uuid.UUID `gorm:"type:text"`
	// AppendOnly marks a repository that can never support `restic forget
	// --prune` (e.g. WORM/object-lock storage). The retention scheduler must
	// never even attempt a sweep here.
	AppendOnly bool `gorm:"not null;default:false"`
	// RetentionNeedsReview is set by the one-time migration backfill when this
	// destination was shared by 2+ policies with no single retention
	// configuration to inherit unambiguously. Cleared the first time an admin
	// explicitly saves retention config for this destination.
	RetentionNeedsReview bool `gorm:"not null;default:false"`
	// RetentionScope is which snapshots a sweep may forget (issue #559):
	// retention.ScopePolicies (the attached policies' own, one policy tag at
	// a time) or retention.ScopeRepository (then also every other snapshot of
	// the repository, in one more forget pass grouped by RetentionGroupBy and
	// narrowed by RetentionHosts and RetentionTags, JSON arrays). Written only
	// through the retention scope endpoint, which needs a confirmation.
	RetentionScope   string `gorm:"not null;default:'policies'"`
	RetentionGroupBy string `gorm:"not null;default:'host,paths,tags'"`
	RetentionHosts   string `gorm:"type:text;not null;default:'[]'"`
	RetentionTags    string `gorm:"type:text;not null;default:'[]'"`

	// Integrity check (restic check) — run on its own schedule by
	// RetentionAgentID, which acts as the destination's maintenance agent for
	// both retention and check. See server/internal/checkscheduler.
	CheckEnabled       bool   `gorm:"not null;default:false"`
	CheckSchedule      string `gorm:"not null;default:''"`       // cron expression; "" = unconfigured
	CheckMode          string `gorm:"not null;default:'subset'"` // structure | subset | full | rolling
	CheckSubsetPercent int    `gorm:"not null;default:5"`        // used by mode "subset" only
	// Mode "rolling" reads part CheckRollingNext of CheckRollingParts parts
	// of the pack data per run (restic check --read-data-subset=n/m). The
	// part advances after each successful run, so every pack is read once
	// every CheckRollingParts runs. See checkscheduler.Params.
	CheckRollingParts int `gorm:"not null;default:30"`
	CheckRollingNext  int `gorm:"not null;default:1"`
	// LastFullCoverageAt is when the pack data was last read in full without
	// error: by a successful "full" check, or by the successful last part of
	// a rolling cycle. nil until then. Read-only for GORM, so that Save on a
	// stale copy never moves it back: written only by
	// DestinationRepository.RecordCheckCoverage and ResetRepoInitialized.
	LastFullCoverageAt *time.Time `gorm:"->"`
	// RepoEpoch counts the repositories this destination has had. A check
	// keeps the value it started with, so its outcome is not applied to a
	// repository that replaced the one it read. Read-only for GORM: written
	// only by DestinationRepository.ResetRepoInitialized.
	RepoEpoch int `gorm:"->"`
	// Outcome of the most recent check job. LastCheckStatus is "" when no
	// check has completed yet, otherwise the job's terminal status.
	LastCheckAt     *time.Time
	LastCheckStatus string     `gorm:"not null;default:''"`
	LastCheckJobID  *uuid.UUID `gorm:"type:text"`

	// Staleness alerts for the maintenance runs, as Policy.StaleAfterHours
	// is for backups: the admins are told when retention (or the integrity
	// check) has not succeeded for this many hours. StaleOff turns it off and
	// StaleAuto derives the limit from RetentionSchedule (CheckSchedule).
	// *StaleSince are written only by DestinationRepository.SetStaleSince.
	RetentionStaleAfterHours  int        `gorm:"not null"`
	RetentionStaleSince       *time.Time `gorm:"->"`
	RetentionStaleWatchedFrom *time.Time // see Policy.StaleWatchedFrom
	CheckStaleAfterHours      int        `gorm:"not null"`
	CheckStaleSince           *time.Time `gorm:"->"`
	CheckStaleWatchedFrom     *time.Time // see Policy.StaleWatchedFrom
	// Optional Healthchecks.io ping URLs: retention and check jobs ping them
	// on start, success and failure (see internal/healthcheck), as backups
	// ping Policy.HealthcheckURL. Empty disables the pings.
	RetentionHealthcheckURL string `gorm:"type:text;not null;default:''"`
	CheckHealthcheckURL     string `gorm:"type:text;not null;default:''"`

	// Maintenance mode (ADR 0026). While it is active no job can claim the
	// destination (TryAcquireBusyAll), so scheduled work waits in the queue
	// and starts once it ends. MaintenanceJobID is set when a repair put the
	// destination in maintenance for its own duration: the maintenance is
	// then only active while that job is pending or running. Written only
	// through the DestinationRepository maintenance methods.
	MaintenanceSince *time.Time `gorm:"->"`
	MaintenanceBy    string     `gorm:"->"`
	MaintenanceJobID *uuid.UUID `gorm:"->;type:text"`
}

// Destination lock modes (issue #319). A backup holds its destinations shared:
// restic's own lock for a backup is non-exclusive, so backups run side by side.
// A retention sweep or an integrity check holds its destination exclusive, and
// so does a backup while the destination's repository is not known to exist yet
// (RepoInitializedAt unset): two `restic init` runs at the same time damage it
// (issue #604).
const (
	LockShared    = "shared"
	LockExclusive = "exclusive"
)

// LockModeFor returns the mode a job of jobType claims its destinations in.
// TryAcquireBusyAll turns a shared claim into an exclusive hold for a
// destination whose repository is not known to exist yet.
func LockModeFor(jobType string) string {
	if jobType == "backup" {
		return LockShared
	}
	return LockExclusive
}

// DestinationLock is one job's hold on a destination's repository: the
// server-side gate that keeps a retention sweep or integrity check from running
// alongside anything else on the same repository, instead of racing restic's
// own lock file (issues #130, #319). Deleting the job drops its holds.
type DestinationLock struct {
	DestinationID uuid.UUID `gorm:"type:text;primaryKey"`
	JobID         uuid.UUID `gorm:"type:text;primaryKey"`
	Mode          string    `gorm:"not null"` // LockShared | LockExclusive
	AcquiredAt    time.Time `gorm:"not null"`
}

// -----------------------------------------------------------------------------
// Policies
// -----------------------------------------------------------------------------

// Policy defines what to back up, when, and how. It is associated with one
// agent and one or more destinations via PolicyDestination. The schedule uses
// standard cron expression syntax (e.g. "0 2 * * *" for 2 AM daily).
//
// Association fields are intentionally absent from this struct. GORM cannot
// resolve foreign keys when the primary key is uuid.UUID (a custom type).
// Related records are loaded via explicit queries in the repository layer
// (see repository/policy.go: GetByIDWithDestinations).
type Policy struct {
	SoftDelete
	Name            string          `gorm:"not null"`
	AgentID         uuid.UUID       `gorm:"type:text;not null;index"`
	Schedule        string          `gorm:"not null"` // cron expression
	Enabled         bool            `gorm:"not null;default:true"`
	Sources         string          `gorm:"type:text;not null"`     // JSON array of source paths
	RepoPassword    EncryptedString `gorm:"type:text;not null"`     // Restic repository password
	HookPreBackup   string          `gorm:"type:text;default:''"`   // shell command, optional
	HookPostBackup  string          `gorm:"type:text;default:''"`   // shell command, optional
	ExcludePatterns string          `gorm:"type:text;default:'[]'"` // JSON array of --exclude patterns
	// ExcludeCaches skips directories tagged with a CACHEDIR.TAG file
	// (restic --exclude-caches).
	ExcludeCaches bool `gorm:"not null"`
	// ExcludeIfPresent is a JSON array of "filename[:header]" entries, each
	// passed as restic --exclude-if-present: a directory holding such a file
	// is skipped.
	ExcludeIfPresent string `gorm:"type:text;not null;default:'[]'"`
	// OneFileSystem keeps the backup on the file systems its sources are on
	// (restic --one-file-system). restic does not support it on Windows, where
	// the agent leaves it out.
	OneFileSystem bool `gorm:"not null"`
	// ResumeInterrupted enables automatic resume of a backup whose agent
	// disconnected mid-run. New policies default to true — restic reuses the
	// packs already uploaded, so resuming only transfers what is missing.
	//
	// No `default` tag on purpose: GORM omits a zero-valued field from the INSERT
	// when it knows the column has a default, which would silently turn an
	// explicit false into true. The DEFAULT TRUE in the migration is what
	// backfills pre-existing rows.
	ResumeInterrupted bool `gorm:"not null"`
	// NotifyOnSuccess / NotifyOnFailure override the global job_success /
	// job_failure notification toggles for this policy's jobs. One of the
	// Notify* values below.
	NotifyOnSuccess string `gorm:"type:text;not null"`
	NotifyOnFailure string `gorm:"type:text;not null"`
	// HealthcheckURL is an optional Healthchecks.io ping URL; backup jobs ping
	// it on start, success and failure (see internal/healthcheck). Empty
	// disables the pings.
	HealthcheckURL string `gorm:"type:text;not null;default:''"`
	// LimitUploadKiB and LimitDownloadKiB cap the transfer rates of the
	// policy's backups in KiB/s (restic --limit-upload and --limit-download).
	// 0 keeps the agent's own default limit, if it has one.
	LimitUploadKiB   int `gorm:"column:limit_upload_kib;not null;default:0"`
	LimitDownloadKiB int `gorm:"column:limit_download_kib;not null;default:0"`
	// StaleAfterHours is the staleness alert (see internal/staleness): the
	// admins are told when the policy has had no successful backup for this
	// many hours. StaleOff turns it off and StaleAuto derives the limit from
	// the schedule. No `default` tag, as for ResumeInterrupted: an explicit 0
	// must not be replaced by a default on insert.
	StaleAfterHours int `gorm:"not null"`
	// StaleSince is when the breach of StaleAfterHours was reported, nil while
	// there is none. Read-only for GORM so that Save on a stale copy can never
	// set or clear it: it is written only by PolicyRepository.SetStaleSince.
	StaleSince *time.Time `gorm:"->"`
	// StaleWatchedFrom is when the alert last (re)started counting: set when
	// the policy is enabled, or its schedule or limit changes, so that the time
	// before is not held against it. Nil counts from CreatedAt.
	StaleWatchedFrom *time.Time
	LastRunAt        *time.Time
	NextRunAt        *time.Time
}

// Special values of the staleness alert limits (Policy.StaleAfterHours,
// Destination.RetentionStaleAfterHours and CheckStaleAfterHours); any
// positive value is the limit in hours.
const (
	StaleOff  = 0  // no staleness alert
	StaleAuto = -1 // derive the limit from the schedule
	// StaleMaxHours bounds an explicit limit: one year.
	StaleMaxHours = 8760
)

// Kinds of runs the staleness alerts watch (see internal/staleness).
const (
	StaleKindBackup    = "backup"
	StaleKindRetention = "retention"
	StaleKindCheck     = "check"
)

// Values of Policy.NotifyOnSuccess / Policy.NotifyOnFailure.
const (
	NotifyInherit = "inherit" // follow the global notification setting
	NotifyAlways  = "always"
	NotifyNever   = "never"
)

// PolicyDestination is the join table between Policy and Destination.
// Priority determines the order in which destinations are tried (lower = first).
// This enables 3-2-1 backup rules with multiple destinations per policy.
type PolicyDestination struct {
	Base
	PolicyID      uuid.UUID `gorm:"type:text;not null;index"`
	DestinationID uuid.UUID `gorm:"type:text;not null;index"`
	Priority      int       `gorm:"not null;default:0"`
}

// -----------------------------------------------------------------------------
// Jobs
// -----------------------------------------------------------------------------

// Job represents a single backup execution triggered by the scheduler or
// manually. Status transitions: pending -> running -> succeeded | failed |
// cancelled | interrupted.
//
// "interrupted" means the agent vanished while the job was running (host shut
// down, sleep, network loss), as opposed to "failed", which is a real error
// reported by the agent. Only interrupted jobs are eligible for automatic
// resume.
type Job struct {
	Base
	// PolicyID is nil for a restore job started from an imported snapshot:
	// such a snapshot belongs to no policy.
	PolicyID  *uuid.UUID `gorm:"type:text;index"`
	AgentID   uuid.UUID  `gorm:"type:text;not null;index"`
	Type      string     `gorm:"not null;default:'backup'"`  // "backup", "restore"
	Status    string     `gorm:"not null;default:'pending'"` // "pending", "waiting", "running", "succeeded", "failed", "cancelled", "interrupted"
	StartedAt *time.Time
	EndedAt   *time.Time
	Error     string `gorm:"type:text;default:''"` // populated on failure

	// ResumeOfJobID is the interrupted job this run resumes, nil for a normal
	// run. No foreign key: the original job may be removed by job retention.
	ResumeOfJobID *uuid.UUID `gorm:"type:text"`
	// ResumeAttempt counts consecutive resumes, so a host that dies at the same
	// point every time stops being retried. Zero for a normal run.
	ResumeAttempt int `gorm:"not null;default:0"`

	// Params holds the parameters of a job started from the GUI with options,
	// as JSON without any secret: for a repair, its repair.Params. Empty for
	// scheduled jobs.
	Params string `gorm:"type:text;not null;default:''"`
	// RequestedBy is the email of the admin who started the job by hand, ""
	// for jobs started by a schedule.
	RequestedBy string `gorm:"not null;default:''"`
}

// JobDestination tracks the result of a backup job for each individual
// destination. A job can partially succeed if some destinations fail.
type JobDestination struct {
	Base
	JobID         uuid.UUID `gorm:"type:text;not null;index"`
	DestinationID uuid.UUID `gorm:"type:text;not null;index"`
	Status        string    `gorm:"not null;default:'pending'"` // mirrors Job.Status
	SnapshotID    string    `gorm:"default:''"`                 // opaque ID returned by the backup engine
	SizeBytes     int64     `gorm:"default:0"`
	StartedAt     *time.Time
	EndedAt       *time.Time
	Error         string `gorm:"type:text;default:''"`
}

// JobDestinationCommand tracks the result of one command-type source backed
// up to one destination. A command source is its own restic invocation and
// its own snapshot, so a job can have several of these per destination —
// which is why they cannot live in JobDestination (UNIQUE(job_id,
// destination_id), one scalar snapshot_id).
type JobDestinationCommand struct {
	Base
	JobID         uuid.UUID `gorm:"type:text;not null;index"`
	DestinationID uuid.UUID `gorm:"type:text;not null;index"`
	// SourceName is the policy source's name — also the restic
	// --stdin-filename and the suffix of its retention tag.
	SourceName string `gorm:"not null"`
	Status     string `gorm:"not null;default:'pending'"`
	SnapshotID string `gorm:"default:''"`
	SizeBytes  int64  `gorm:"default:0"`
	StartedAt  *time.Time
	EndedAt    *time.Time
	Error      string `gorm:"type:text;default:''"`
}

// JobRetentionTag tracks the result of one restic `forget --prune --tag`
// sweep within a standalone retention job (JOB_TYPE_FORGET). A retention job
// covers one Destination but must sweep every policy's own tag pool there
// independently (see agent/internal/restic/wrapper.go's Forget, which
// refuses to run unscoped), so a job can have several of these per
// destination — no snapshot/size fields, unlike JobDestinationCommand: a
// forget never creates a snapshot.
type JobRetentionTag struct {
	Base
	JobID         uuid.UUID `gorm:"type:text;not null;index"`
	DestinationID uuid.UUID `gorm:"type:text;not null;index"`
	// Tag is the restic --tag value swept, e.g. "policy:<id>" or
	// "policy:<id>:command:<name>".
	Tag       string `gorm:"not null"`
	Status    string `gorm:"not null;default:'pending'"` // "pending", "running", "succeeded", "failed", "skipped"
	StartedAt *time.Time
	EndedAt   *time.Time
	Error     string `gorm:"type:text;default:''"`
}

// JobLog stores structured log lines emitted during a job execution.
// Logs are flushed to the database in batches during execution so that
// the GUI can show partial logs even for in-progress jobs.
type JobLog struct {
	Base
	JobID     uuid.UUID `gorm:"type:text;not null;index"`
	Level     string    `gorm:"not null"` // "info", "warn", "error"
	Message   string    `gorm:"type:text;not null"`
	Timestamp time.Time `gorm:"not null;index"`
}

// -----------------------------------------------------------------------------
// Snapshots
// -----------------------------------------------------------------------------

// Snapshot represents a point-in-time backup recorded by the backup engine.
// Snapshots are synced from the engine after each successful job and cached
// in the database for fast listing and filtering without hitting the engine.
type Snapshot struct {
	Base
	// PolicyID and JobID are nil for snapshots imported from a pre-existing
	// repository: they belong to a destination but were not produced by any
	// backup run of any policy.
	PolicyID      *uuid.UUID `gorm:"type:text;index"`
	DestinationID uuid.UUID  `gorm:"type:text;not null;index"`
	JobID         *uuid.UUID `gorm:"type:text;index"`
	SnapshotID    string     `gorm:"not null;index"` // opaque ID from the backup engine
	// SizeBytes is the real footprint this backup added to the repository
	// (restic data_added_packed), not the logical source size — so it reconciles
	// with the destination's real repo size and never double-counts. Zero when
	// the backup added nothing new (e.g. re-backup of unchanged data).
	SizeBytes  int64     `gorm:"default:0"`
	FileCount  int64     `gorm:"default:0"`
	Tags       string    `gorm:"type:text;default:'[]'"` // JSON array
	Sources    string    `gorm:"type:text;default:'[]'"` // JSON array of paths backed up
	Hostname   string    `gorm:"not null;default:''"`
	IsImported bool      `gorm:"not null;default:false"`
	SnapshotAt time.Time `gorm:"not null;index"`
	SnapshotSummary
}

// SnapshotSummary holds the statistics restic records about a snapshot that
// Snapshot does not already carry as SizeBytes (data_added_packed) and
// FileCount (total_files_processed). BackupEnd is nil while the summary is
// unknown: the record predates it and no snapshot sync has filled it yet, or
// the snapshot was made by restic < 0.17, which records none.
type SnapshotSummary struct {
	// BackupStart and BackupEnd bound the restic run that created the snapshot.
	BackupStart *time.Time
	BackupEnd   *time.Time
	// FilesNew, FilesChanged and FilesUnmodified count the files of the
	// snapshot by how they compare with the parent snapshot.
	FilesNew        int64 `gorm:"not null;default:0"`
	FilesChanged    int64 `gorm:"not null;default:0"`
	FilesUnmodified int64 `gorm:"not null;default:0"`
	// TotalBytesProcessed is the logical size of the files the backup read.
	TotalBytesProcessed int64 `gorm:"not null;default:0"`
	// DataAdded is what the snapshot added to the repository after
	// deduplication, before compression.
	DataAdded int64 `gorm:"not null;default:0"`
}

// -----------------------------------------------------------------------------
// Notifications
// -----------------------------------------------------------------------------

// Notification stores in-app notifications delivered to users via WebSocket.
// Read notifications are kept for 30 days and then purged by a background job.
type Notification struct {
	Base
	UserID  uuid.UUID `gorm:"type:text;not null;index"`
	Type    string    `gorm:"not null"` // "job_success", "job_failure", "agent_offline", etc.
	Title   string    `gorm:"not null"`
	Body    string    `gorm:"type:text;not null"`
	ReadAt  *time.Time
	Payload string `gorm:"type:text;default:'{}'"` // JSON, extra context for the frontend
}

// NotificationDelivery tracks the delivery state of a single notification over
// a single external channel (email, webhook or one notification provider). Each
// Notification can have at most one NotificationDelivery row per channel.
//
// Status transitions:
//
//	pending → sent      (delivery succeeded)
//	pending → pending   (retry scheduled after backoff)
//	pending → exhausted (max 3 retries exceeded, no further attempts)
//
// Rows are automatically removed when the parent Notification is deleted
// (ON DELETE CASCADE on the foreign key).
type NotificationDelivery struct {
	Base
	NotificationID uuid.UUID  `gorm:"type:text;not null;index"`
	Type           string     `gorm:"not null"`                   // "email" | "webhook" | "provider"
	Status         string     `gorm:"not null;default:'pending'"` // "pending" | "sent" | "exhausted"
	Attempts       int        `gorm:"not null;default:0"`
	LastError      string     `gorm:"type:text;not null;default:''"`
	NextRetryAt    *time.Time // nil = ready to process immediately
	// ProviderID is the NotificationProvider of a "provider" delivery; nil for
	// email and webhook. The row is deleted with the provider.
	ProviderID *uuid.UUID `gorm:"type:text"`
}

// TableName maps to the migration-created table name.
func (NotificationDelivery) TableName() string { return "notification_delivery_queue" }

// NotificationProvider is a push or chat service (Gotify, ntfy, Telegram...)
// that receives notification events, sent through shoutrrr (ADR 0019). The
// shoutrrr URL is built from Type, Config and Secrets at send time by the
// notification package, which also validates them.
type NotificationProvider struct {
	Base
	Name string `gorm:"not null"`
	Type string `gorm:"not null"` // notification.Provider* constants
	// Config holds the non-secret fields as a JSON object of strings.
	Config string `gorm:"type:text;not null;default:'{}'"`
	// Secrets holds the secret fields (tokens, passwords, webhook URLs) as a
	// JSON object of strings, encrypted at rest. Never returned by the API.
	Secrets EncryptedString `gorm:"type:text;not null;default:''"`
	// Enabled has no GORM default: GORM would replace false with it on create.
	Enabled bool `gorm:"not null"`
	// Priority* is shoutrrr's priority parameter for each event type; empty
	// leaves the service default. The accepted values depend on the service.
	PriorityJobSuccess   string `gorm:"not null;default:''"`
	PriorityJobFailure   string `gorm:"not null;default:''"`
	PriorityAgentOffline string `gorm:"not null;default:''"`
	PriorityAgentOnline  string `gorm:"not null;default:''"`
}

// -----------------------------------------------------------------------------
// Audit Log
// -----------------------------------------------------------------------------

// AuditLog records every significant mutation performed via the API:
// who did it, what was changed, when, and from which IP address.
// The table is append-only — records are never updated or deleted.
// user_email is stored denormalized so the log remains readable even if the
// user account is later deleted.
type AuditLog struct {
	ID           uuid.UUID `gorm:"type:text;primaryKey"`
	CreatedAt    time.Time `gorm:"not null"`
	UserID       uuid.UUID `gorm:"type:text;not null;index"`
	UserEmail    string    `gorm:"not null"`
	Action       string    `gorm:"not null;index"` // e.g. "policy.update", "snapshot.restore"
	ResourceType string    `gorm:"not null;default:''"`
	ResourceID   string    `gorm:"type:text;not null;default:''"`
	Details      string    `gorm:"type:text;not null;default:'{}'"` // JSON
	IPAddress    string    `gorm:"not null;default:''"`
	// APITokenID and APITokenName identify the API token the request was
	// made with (ADR 0030); nil and '' for a session. The name is the one the
	// token had then, kept after the token is revoked.
	APITokenID   *uuid.UUID `gorm:"type:text;index"`
	APITokenName string     `gorm:"not null;default:''"`
}

// BeforeCreate generates a UUID v7 for new audit records (no UpdatedAt — append-only).
func (a *AuditLog) BeforeCreate(tx *gorm.DB) error {
	if a.ID == (uuid.UUID{}) {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		a.ID = id
	}
	return nil
}

// TableName maps to the migration-created table name.
func (AuditLog) TableName() string { return "audit_log" }

// -----------------------------------------------------------------------------
// Settings
// -----------------------------------------------------------------------------

// Setting is a generic key-value configuration entry stored in the database.
// Keys are namespaced by convention (e.g. "smtp.host", "webhook.url").
// Sensitive values (e.g. "smtp.password") are encrypted at the application
// layer via EncryptedString before being persisted.
//
// Setting does not embed base because it uses a string primary key (the key
// itself) rather than a UUID, and does not need CreatedAt.
type Setting struct {
	Key       string          `gorm:"primaryKey"`
	Value     EncryptedString `gorm:"type:text;not null"`
	UpdatedAt time.Time       `gorm:"not null;autoUpdateTime"`
}
