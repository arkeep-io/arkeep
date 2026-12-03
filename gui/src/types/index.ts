// types/index.ts — Shared TypeScript interfaces for the Arkeep GUI.
//
// These types mirror the JSON shapes returned by the REST API (server/internal/api/).
// Keep them in sync with the Go structs in server/internal/db/models.go and the
// API response helpers in server/internal/api/response.go.
//
// Naming convention:
//   - Types that map directly to database models use the model name (Agent, Policy, …)
//   - Request/response envelopes use the suffix Request / Response
//   - Enum-like string unions are defined as const objects + typeof for autocomplete

// ─── Enums ────────────────────────────────────────────────────────────────────

export const UserRole = {
  Admin: 'admin',
  User: 'user',
} as const
export type UserRole = (typeof UserRole)[keyof typeof UserRole]

export const AgentStatus = {
  Online: 'online',
  Offline: 'offline',
  Unknown: 'unknown',
} as const
export type AgentStatus = (typeof AgentStatus)[keyof typeof AgentStatus]

export const JobStatus = {
  Pending: 'pending',
  // Waiting: queued because a destination is busy with another backup or
  // retention sweep; starts on its own once all its destinations are free.
  Waiting: 'waiting',
  Running: 'running',
  Succeeded: 'succeeded',
  Failed: 'failed',
  Cancelled: 'cancelled',
  // Interrupted: the agent vanished mid-run (host shut down, sleep, network
  // loss) rather than the backup failing. Eligible for automatic resume.
  Interrupted: 'interrupted',
  // Skipped: a destination row left out of the run (e.g. removed from the
  // policy while the job was waiting). Only ever set on destination rows.
  Skipped: 'skipped',
} as const
export type JobStatus = (typeof JobStatus)[keyof typeof JobStatus]
export const JobType = {
  Backup: 'backup',
  Restore: 'restore',
  Retention: 'retention',
  Check: 'check',
  // Repair: one restic repair command run under the destination's
  // maintenance mode (ADR 0026).
  Repair: 'repair',
} as const
export type JobType = (typeof JobType)[keyof typeof JobType]

export const DestinationType = {
  Local: 'local',
  S3: 's3',
  SFTP: 'sftp',
  RestServer: 'rest',
  Rclone: 'rclone',
} as const
export type DestinationType = (typeof DestinationType)[keyof typeof DestinationType]

// ─── Core models ──────────────────────────────────────────────────────────────

export interface User {
  id: string
  email: string
  display_name: string
  role: UserRole
  is_active: boolean
  is_oidc: boolean      // true for OIDC-provisioned accounts
  two_factor_enabled: boolean
  last_login_at: string | null
  created_at: string
  must_change_password: boolean // set by an admin's Set password
}

// ─── Two-factor authentication ────────────────────────────────────────────────

export interface TwoFactorStatus {
  enabled: boolean
  pending: boolean // a secret was generated via setup but never confirmed
  recovery_codes_remaining: number
}

export interface TwoFactorSetupResponse {
  secret: string
  otpauth_url: string
}

export interface TwoFactorRecoveryCodesResponse {
  recovery_codes: string[]
}

/**
 * What an API token may do (ADR 0030): read makes GET requests with the user
 * role's rights; operate also runs policies, retention sweeps, checks and
 * snapshot syncs and cancels jobs; write also changes the configuration. Only
 * admins hold operate and write.
 */
export type ApiTokenScope = 'read' | 'operate' | 'write'

/** An API token (ADR 0027). The token itself is only returned once, by its creation. */
export interface ApiToken {
  id: string
  name: string
  hint: string // the first characters of the token, e.g. "ark_Ab3x"
  scope: ApiTokenScope
  expires_at: string | null
  last_used_at: string | null
  created_at: string
  // Set in the admin listing only.
  user_id?: string
  user_email?: string
}

export interface CreatedApiToken extends ApiToken {
  token: string
}

export interface Agent {
  id: string
  name: string
  hostname: string
  os: string
  arch: string
  status: AgentStatus
  version: string
  // Versions of the restic and rclone binaries embedded in the agent;
  // empty for agents that do not report them.
  restic_version: string
  rclone_version: string
  docker_available: boolean
  // identity_bound is true once the agent registered with its mTLS client
  // certificate; RPCs from any other certificate are refused.
  identity_bound: boolean
  last_seen_at: string | null
  created_at: string
  updated_at: string
  // deleted_at is omitted — soft-deleted agents are not returned by the API
}

// VolumeInfo is returned by GET /api/v1/agents/{id}/volumes.
// Mirrors the Docker volume metadata exposed by the agent's docker package.
export interface VolumeInfo {
  name: string
  mountpoint: string
  driver: string
}

// ─── Destination ──────────────────────────────────────────────────────────────

export interface Destination {
  id: string
  name: string
  type: DestinationType
  config: string
  // repository_password is always masked ("***") on read
  repository_password: string
  enabled: boolean
  created_at: string
  updated_at: string
  // repo_size_bytes is the real deduplicated on-disk size of this destination's
  // restic repository, refreshed after each backup/import. 0 until first measured.
  repo_size_bytes: number
  repo_size_updated_at: string // RFC3339, empty until first measured
  // repo_initialized_at: when the repository was first known to exist (RFC3339),
  // empty until then. Once set, backups no longer create the repository: a
  // missing one fails them until an admin resets it.
  repo_initialized_at: string
  // has_repo_password: true when this destination has a repository password
  // on file, captured when it was imported from a pre-existing repository.
  // Never the password itself — credentials are write-only.
  has_repo_password: boolean
  // has_maintenance_credentials: true when this destination has a separate
  // maintenance credential set (ADR 0031): only its maintenance agent then
  // receives credentials meant to delete. Never the credentials themselves.
  has_maintenance_credentials: boolean

  // Retention (issue #130) — one configuration per destination, applied
  // uniformly to every policy's own snapshot-tag pool here.
  retention_last: number
  retention_hourly: number
  retention_daily: number
  retention_weekly: number
  retention_monthly: number
  retention_yearly: number
  retention_schedule: string // cron expression; '' = unconfigured
  retention_enabled: boolean
  retention_agent_id: string // '' = unset
  retention_agent_name: string
  // append_only: repositories that can never support restic forget --prune
  // (e.g. WORM/object-lock storage) — retention is never scheduled for these.
  append_only: boolean
  // retention_needs_review: set by the migration backfill when this
  // destination was shared by 2+ policies with no single retention
  // configuration to inherit unambiguously. Cleared once an admin explicitly
  // saves retention config for this destination.
  retention_needs_review: boolean
  // Retention scope (issue #559): 'policies' sweeps only the snapshots of
  // the attached policies; 'repository' also sweeps every other snapshot of
  // the repository (imported ones, those of detached policies) in one more
  // pass, grouped by retention_group_by and narrowed by retention_hosts and
  // retention_tags (empty for every snapshot). Changed through
  // PUT /destinations/{id}/retention-scope only.
  retention_scope: RetentionScope
  retention_group_by: RetentionGroupBy
  retention_hosts: string[]
  retention_tags: string[]
  // repository_retention_available: the maintenance agent runs the
  // repository-wide pass and its preview.
  repository_retention_available: boolean

  // Integrity check (issue #307) — restic check on its own schedule, run by
  // retention_agent_id, the destination's maintenance agent.
  check_enabled: boolean
  check_schedule: string // cron expression; '' = unconfigured
  check_mode: CheckMode
  check_subset_percent: number // used by mode 'subset' only
  // Most recent completed check: last_check_status is '' when none has
  // completed yet, otherwise 'succeeded' or 'failed'.
  last_check_at: string // RFC3339, '' if never
  last_check_status: '' | 'succeeded' | 'failed'
  last_check_job_id: string
  // Staleness alerts of retention and the check (-1 automatic, 0 off, else
  // hours), the limits in effect (0 = not watched) and the current breaches
  // ('' if none). The Healthchecks.io ping URLs are '' for non-admins.
  retention_stale_after_hours: number
  retention_stale_limit_hours: number
  retention_stale_since: string
  check_stale_after_hours: number
  check_stale_limit_hours: number
  check_stale_since: string
  retention_healthcheck_url: string
  check_healthcheck_url: string
  // Mode 'rolling': the next run reads part check_rolling_next of
  // check_rolling_parts. last_full_coverage_at: when the pack data was last
  // read in full without error, by a full check or a completed rolling cycle.
  check_rolling_parts: number
  check_rolling_next: number
  last_full_coverage_at: string // RFC3339, '' if never
  // policy_count: how many live policies write to this destination — backs
  // the "already used by N other policies" notice in the policy editor's
  // destination picker.
  policy_count: number
  // locks: the jobs holding this destination's repository, oldest first,
  // empty when free (issue #319). Backups share it; a retention sweep or
  // integrity check holds it alone. Explains why a job here is waiting.
  locks: DestinationLock[]
  // maintenance: the destination's maintenance mode (ADR 0026), null when it
  // is not in maintenance. No job can claim it meanwhile: backups, retention
  // sweeps and checks wait and start once it ends.
  maintenance: DestinationMaintenance | null
  // repair_available: the maintenance agent reported that it can run repairs.
  repair_available: boolean
}

export type RetentionScope = 'policies' | 'repository'
export type RetentionGroupBy = 'host,paths,tags' | 'host,paths'

// Body of PUT /destinations/{id}/retention-scope and, without scope and
// confirm, of POST /destinations/{id}/retention-scope/preview. confirm: the
// destination's name, required to switch to the repository scope.
export interface RetentionScopeRequest {
  scope?: RetentionScope
  group_by?: RetentionGroupBy
  hosts?: string[]
  tags?: string[]
  confirm?: string
}

// One snapshot the repository-wide pass would remove. policy_snapshot: an
// Arkeep policy made it (it carries a "policy:" tag).
export interface RetentionPreviewSnapshot {
  id: string
  time: string
  hostname: string
  paths: string[]
  tags: string[]
  policy_snapshot: boolean
}

// One group restic applies the keep rules to.
export interface RetentionPreviewGroup {
  host: string
  paths: string[]
  tags: string[]
  keep_count: number
  remove_count: number
  remove_policy_count: number
  remove: RetentionPreviewSnapshot[]
}

// What the repository-wide pass would do now. The counts are complete;
// truncated: the agent listed only part of the snapshots to remove.
export interface RetentionPreview {
  group_by: RetentionGroupBy
  hosts: string[]
  tags: string[]
  keep_count: number
  remove_count: number
  remove_policy_count: number
  truncated: boolean
  groups: RetentionPreviewGroup[]
}

export interface DestinationMaintenance {
  since: string // RFC3339
  by: string // email of the admin who started it
  // repair_job_id: set when a repair put the destination in maintenance for
  // its own duration; '' when an admin did.
  repair_job_id: string
  // effective: no job holds the destination any more, so a repair can start.
  effective: boolean
}

// One job's hold on a destination's repository.
export interface DestinationLock {
  job_id: string
  mode: 'shared' | 'exclusive'
  since: string // RFC3339
}

// structure: repository metadata only; subset: plus a share of the pack data;
// full: plus all pack data; rolling: plus the next of check_rolling_parts
// parts of the pack data, so every pack is read over that many runs.
export type CheckMode = 'structure' | 'subset' | 'full' | 'rolling'

// CheckParams are the settings a check job ran with (its params): part and
// parts are set for mode 'rolling' only.
export interface CheckParams {
  mode: CheckMode
  subset_percent?: number
  part?: number
  parts?: number
}

// ─── Policy ───────────────────────────────────────────────────────────────────

interface PolicyDestination {
  destination_id: string
  destination_name: string // denormalized for display; populated by server join
  priority: number // lower = higher priority; used for 3-2-1 ordering
}

export type NotifyOverride = 'inherit' | 'always' | 'never'

export interface Policy {
  id: string
  name: string
  agent_id: string
  agent_name: string
  sources: string           // JSON string — parse client-side when needed
  schedule: string
  hook_pre_backup: string   // JSON string or empty
  hook_post_backup: string  // JSON string or empty
  exclude_patterns: string  // JSON array string or empty
  // restic --exclude-caches, --exclude-if-present (JSON array of
  // "filename[:header]") and --one-file-system.
  exclude_caches: boolean
  exclude_if_present: string
  one_file_system: boolean
  enabled: boolean
  // resume_interrupted: re-run a backup automatically when the agent reconnects
  // after having disconnected mid-run.
  resume_interrupted: boolean
  // Per-policy override of the global job_success / job_failure email and
  // webhook toggles.
  notify_on_success: NotifyOverride
  notify_on_failure: NotifyOverride
  // Healthchecks.io ping URL; empty = no pings. Only admins may change it.
  healthcheck_url: string
  // Transfer rate limits of the policy's backups in KiB/s (restic
  // --limit-upload / --limit-download); 0 = the agent's default.
  limit_upload_kib: number
  limit_download_kib: number
  // Staleness alert: -1 automatic (from the schedule), 0 off, else hours.
  // stale_limit_hours is the limit in effect (0 = not watched) and
  // stale_since when the current breach was reported (null if none).
  stale_after_hours: number
  stale_limit_hours: number
  stale_since: string | null
  destinations: PolicyDestination[]
  last_run_at: string | null
  next_run_at: string | null
  created_at: string
  updated_at: string
  // Latest backup runs, newest first (at most 5). Only the list endpoint
  // returns them; absent when the policy has never run.
  recent_jobs?: PolicyRecentJob[]
}

export interface PolicyRecentJob {
  id: string
  status: JobStatus
  created_at: string
  started_at: string | null
  ended_at: string | null
}

// ─── Job ──────────────────────────────────────────────────────────────────────

interface JobDestination {
  id: string
  destination_id: string
  destination_name: string  // denormalized via JOIN in the API layer
  status: JobStatus
  snapshot_id: string       // opaque ID returned by the backup engine
  size_bytes: number        // total repository size after backup (SizeBytes in DB)
  started_at: string | null
  ended_at: string | null
  error: string
}

// JobDestinationCommand is the result of one command-type source's own
// restic invocation (backup --stdin-from-command) to one destination. A job
// can have several of these per destination — one per command source of the
// policy — distinct from the single regular backup result in JobDestination.
interface JobDestinationCommand {
  id: string
  destination_id: string
  destination_name: string  // denormalized via JOIN in the API layer
  source_name: string
  status: JobStatus
  snapshot_id: string
  size_bytes: number
  started_at: string | null
  ended_at: string | null
  error: string
}

// JobRetentionTag is the result of one restic tag's own forget --prune sweep
// within a standalone retention job (type "retention"). A job can have
// several of these — one per policy attached to the destination, plus one
// per that policy's command sources.
interface JobRetentionTag {
  id: string
  tag: string
  status: JobStatus
  started_at: string | null
  ended_at: string | null
  error: string
}

export interface JobLog {
  id: string
  level: 'debug' | 'info' | 'warn' | 'error'
  message: string
  timestamp: string   // maps to Timestamp field in db.JobLog
}

export interface Job {
  id: string
  policy_id: string
  policy_name: string   // denormalized via JOIN in the API layer
  agent_id: string
  agent_name: string    // denormalized via JOIN in the API layer
  type: JobType
  status: JobStatus
  error: string
  started_at: string | null
  ended_at: string | null
  created_at: string
  // Populated only on GetByID (detail endpoint)
  destinations?: JobDestination[]
  command_sources?: JobDestinationCommand[]
  retention_tags?: JobRetentionTag[]
  // params: the parameters of a job started from the GUI with options (a
  // repair's RepairParams), null otherwise. requested_by: the email of the
  // admin who started it, '' for scheduled jobs.
  params?: RepairParams | CheckParams | null
  requested_by?: string
}

// ─── Repository repair (ADR 0026) ─────────────────────────────────────────────

export type RepairAction =
  | 'unlock'
  | 'repair-index'
  | 'repair-snapshots'
  | 'repair-packs'
  | 'find-packs'
  | 'check'

// Mirrors shared/repair.Params. repair-snapshots is a dry run unless apply
// is set.
export interface RepairParams {
  action: RepairAction
  read_all_packs?: boolean
  apply?: boolean
  forget?: boolean
  hosts?: string[]
  tags?: string[]
  snapshot_ids?: string[]
  pack_ids?: string[]
  read_data?: boolean
}

export interface RepairRequest extends RepairParams {
  // confirm: the destination's name, required for destructive actions.
  confirm?: string
}

export interface RepairResponse {
  job_id: string
  maintenance_started: boolean
}

// ─── Snapshot Browse ──────────────────────────────────────────────────────────

export interface SnapshotFileEntry {
  path: string
  type: 'file' | 'dir'
  size: number
  mtime: string
}

export interface SnapshotBrowseResponse {
  entries: SnapshotFileEntry[]
}

// ─── Snapshot ─────────────────────────────────────────────────────────────────

export interface Snapshot {
  id: string
  policy_id: string | null
  policy_name: string
  destination_id: string
  destination_name: string
  destination_type: string
  // destination_deleted: the destination was deleted and its stored
  // credentials were erased — a restore must supply them again, and browse /
  // download are unavailable.
  destination_deleted: boolean
  // repo_password_required: a restore of a deleted destination must also
  // supply the restic repository password (no live policy holds it).
  repo_password_required: boolean
  agent_id: string
  agent_name: string
  job_id: string | null
  restic_snapshot_id: string
  size_bytes: number
  tags: string
  hostname: string
  is_imported: boolean
  created_at: string
  // summary is null when the restic summary of the snapshot is unknown: the
  // record predates it and no snapshot sync has filled it in yet, or the
  // snapshot was made by restic < 0.17.
  summary: SnapshotSummary | null
}

// SnapshotSummary is the statistics restic records about a snapshot. What it
// added after compression is Snapshot.size_bytes.
export interface SnapshotSummary {
  backup_start: string
  backup_end: string
  // Files compared with the parent snapshot.
  files_new: number
  files_changed: number
  files_unmodified: number
  // Number and logical size of the files the backup read.
  total_files_processed: number
  total_bytes_processed: number
  // Added to the repository after deduplication, before compression.
  data_added: number
}

// ─── Notification ─────────────────────────────────────────────────────────────

// Notification mirrors the notificationResponse JSON shape returned by
// GET /api/v1/notifications.
export interface Notification {
  id: string
  type: string       // "job_success" | "job_failure" | "agent_offline" | "policy_stale" | ...
  title: string
  body: string
  payload: string    // JSON string with extra event context
  read_at: string | null
  created_at: string
}

// ─── Settings ─────────────────────────────────────────────────────────────────

// SMTPSettings maps to the smtp.* keys in the settings table.
export interface SMTPSettings {
  configured: boolean // false until SMTP settings are saved; the rest is then empty
  host: string
  port: number
  username: string
  password: string // write-only — always returned masked from the API
  from: string
  from_name: string // optional sender display name; defaults to "Arkeep" when empty
  tls: boolean
  recipients: string[] // explicit email recipient list; empty = all active admins
}

// WebhookSettings maps to the webhook.* keys in the settings table.
export interface WebhookSettings {
  configured: boolean // false until a webhook is saved; the rest is then empty
  url: string
  secret: string // HMAC signing secret — write-only, returned masked
  enabled: boolean
}

// NotificationProviderPriorities is the priority sent with each event type;
// empty leaves the service default.
export interface NotificationProviderPriorities {
  job_success: string
  job_failure: string
  agent_offline: string
  agent_online: string
}

// NotificationProvider is a push or chat service (Gotify, Telegram...) events
// are sent to. Secret fields are write-only: secrets_set lists those stored.
export interface NotificationProvider {
  id: string
  name: string
  type: string
  enabled: boolean
  config: Record<string, string>
  secrets_set: string[]
  priorities: NotificationProviderPriorities
  created_at: string
  updated_at: string
}

// NotificationSettings controls which event types trigger external delivery
// (email + webhook). In-app notifications are always shown regardless.
export interface NotificationSettings {
  job_success: boolean
  job_failure: boolean
  agent_offline: boolean
  agent_online: boolean
  // Event notifications by email; the webhook has its own switch.
  email_enabled: boolean
  // How often the job report email is sent, and the time of the daily,
  // weekly and monthly one ("HH:MM" in the server's time zone).
  report_frequency: ReportFrequency
  report_time: string
  // The minute past the hour of the hourly report, 0 to 59.
  report_minute: number
  // The day of the weekly report, 0 (Sunday) to 6.
  report_weekday: number
  // The day of the month of the monthly report, 1 to 28.
  report_day: number
  // The server's time zone (e.g. "CET"), read-only.
  server_timezone: string
}

export type ReportFrequency = 'off' | 'hourly' | 'daily' | 'weekly' | 'monthly'

// LogRetentionSettings controls automatic pruning of job_logs rows. Days are
// counted from each log line's timestamp; 0 means "keep forever" (disabled).
export interface LogRetentionSettings {
  info_days: number
  warn_error_days: number
}

// JobQueueSettings configures the destination queue: how long a job may wait
// for a busy destination before it is failed. 0 disables the timeout.
export interface JobQueueSettings {
  timeout_minutes: number
}
// SnapshotSyncSettings controls the periodic sync of every destination's
// snapshot records with its repository. 0 means disabled.
export interface SnapshotSyncSettings {
  interval_hours: number
}

// OIDCProvider maps to the oidc_providers table (admin settings view).
// callback_url is computed server-side and returned read-only — copy it into
// the identity provider's allowed redirect URIs.
export interface OIDCProvider {
  id: string
  name: string
  issuer: string
  client_id: string
  callback_url: string // read-only, computed by the server
  scopes: string
  enabled: boolean
  groups_claim: string // claim holding the user's groups
  allowed_groups: string // comma-separated; empty = every user of the IdP
  admin_groups: string // comma-separated; empty = roles managed in Arkeep
  session_max_hours: number // 1–168, hours before signing in at the IdP again
  created_at: string
  updated_at: string
}

// OIDCProviderSummary is the minimal shape returned by the public
// GET /api/v1/auth/oidc/providers endpoint used by the login page.
export interface OIDCProviderSummary {
  id: string
  name: string
}

// ImportDestinationRequest is sent to POST /api/v1/destinations/{id}/import.
export interface ImportDestinationRequest {
  agent_id: string
  repo_password: string
}

// ImportDestinationResponse is returned by the import endpoint.
// found is what the repository holds, imported were newly recorded, skipped
// were already known for this destination, and failed could not be recorded.
export interface ImportDestinationResponse {
  found: number
  imported: number
  skipped: number
  failed: number
}

// SyncDestinationResponse is returned by POST /api/v1/destinations/{id}/sync.
// found is what the repository holds, imported were newly recorded, removed
// were records of snapshots no longer in the repository, and failed could not
// be recorded.
export interface SyncDestinationResponse {
  found: number
  imported: number
  removed: number
  failed: number
}

// CreateDestinationResponse is returned by POST /api/v1/destinations.
// The import field is present only when import_agent_id was supplied in the request.
export interface CreateDestinationResponse extends Destination {
  import?: ImportDestinationResponse
}

// ─── API request / response shapes ───────────────────────────────────────────

// Standard paginated list envelope
export interface PaginatedResponse<T> {
  items: T[]
  total: number
}

export interface TokenResponse {
  // Absent when two_factor_required is true — the password was correct but a
  // second factor is still outstanding.
  access_token?: string
  expires_in?: number
  two_factor_required?: boolean
  // The account must set a new password before a session is issued; the
  // challenge_token goes to /auth/login/password with it.
  password_change_required?: boolean
  challenge_token?: string
}

export interface RestoreResponse {
  job_id: string
}

export interface TriggerResponse {
  job_id: string
}

export interface VersionInfo {
  server_version: string
  latest_version: string
  update_available: boolean
}

// ResticProgressEvent is emitted by restic --json during backup/restore and
// arrives on the WebSocket as a log message whose message field is JSON.
export interface ResticProgressEvent {
  message_type: 'status' | 'summary' | 'error'
  percent_done: number
  files_new: number
  files_done: number
  bytes_done: number
  total_files: number
  total_bytes: number
  snapshot_id?: string
  total_bytes_processed?: number
  data_added?: number
}

// CheckProgressEvent is sent by the agent during an integrity check (#550) and
// arrives like a ResticProgressEvent. restic check reports no progress in JSON,
// so the agent builds it from restic's text output.
export interface CheckProgressEvent {
  message_type: 'check_status'
  phase: 'index' | 'packs' | 'structure' | 'data'
  done: number
  total: number // 0 when restic does not know it
  unit: string // what restic counts: "snapshots" or "packs"
}

// ─── WebSocket message payloads ───────────────────────────────────────────────
// These types describe the `payload` field of WSMessage for each topic type.
// They are used in conjunction with services/websocket.ts.

export interface JobStatusPayload {
  job_id: string
  status: JobStatus
  error?: string
  started_at?: string
  finished_at?: string
}

export interface JobLogPayload {
  job_id: string
  level: JobLog['level']
  message: string
  timestamp: string
}

// WSNotificationPayload is the shape of msg.payload when msg.type === 'notification'.
// The server sends the notification fields directly (not wrapped in a 'notification' key).
// The payload field here is an object (not a JSON string like in the REST response).
export interface WSNotificationPayload {
  id: string
  type: string
  title: string
  body: string
  payload: Record<string, unknown>
  created_at: string
}

// AuditLog represents a single admin-action audit record returned by
// GET /api/v1/audit. The details field is a JSON object whose
// shape varies by action type (e.g. policy events include "name",
// auth events include "email").
export interface AuditLog {
  id: string
  user_id: string
  user_email: string
  action: string
  resource_type: string
  resource_id: string
  details: Record<string, unknown>
  ip_address: string
  created_at: string
  // The API token the request was made with; null and '' for a session.
  api_token_id: string | null
  api_token_name: string
}

// Standard response envelope returned by all server endpoints via Ok()
export interface ApiResponse<T> {
  data: T
}