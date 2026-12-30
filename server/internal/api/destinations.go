package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/checkscheduler"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destutil"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	"github.com/arkeep-io/arkeep/server/internal/retentionscheduler"
	"github.com/arkeep-io/arkeep/server/internal/snapshotsync"
	"github.com/arkeep-io/arkeep/server/internal/staleness"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// DestinationHandler groups all destination-related HTTP handlers.
type DestinationHandler struct {
	repo           repositories.DestinationRepository
	policyRepo     repositories.PolicyRepository
	agentRepo      repositories.AgentRepository
	agentMgr       *agentmanager.Manager
	retentionSched *retentionscheduler.RetentionScheduler
	checkSched     *checkscheduler.CheckScheduler
	snapshotSync   *snapshotsync.Service
	auditRepo      repositories.AuditRepository
	logger         *zap.Logger
}

// NewDestinationHandler creates a new DestinationHandler.
func NewDestinationHandler(
	repo repositories.DestinationRepository,
	policyRepo repositories.PolicyRepository,
	agentRepo repositories.AgentRepository,
	agentMgr *agentmanager.Manager,
	retentionSched *retentionscheduler.RetentionScheduler,
	checkSched *checkscheduler.CheckScheduler,
	snapshotSync *snapshotsync.Service,
	auditRepo repositories.AuditRepository,
	logger *zap.Logger,
) *DestinationHandler {
	return &DestinationHandler{
		repo:           repo,
		policyRepo:     policyRepo,
		agentRepo:      agentRepo,
		agentMgr:       agentMgr,
		retentionSched: retentionSched,
		checkSched:     checkSched,
		snapshotSync:   snapshotSync,
		auditRepo:      auditRepo,
		logger:         logger.Named("destination_handler"),
	}
}

// destinationResponse is the JSON representation of a destination.
// Credentials are intentionally omitted from all responses — they are
// write-only and never returned to the client after creation.
type destinationResponse struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Config    string `json:"config"`
	Enabled   bool   `json:"enabled"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	// RepoSizeBytes is the real deduplicated on-disk size of this destination's
	// restic repository, refreshed after each backup/import. RepoSizeUpdatedAt
	// is empty until the first measurement.
	RepoSizeBytes     int64  `json:"repo_size_bytes"`
	RepoSizeUpdatedAt string `json:"repo_size_updated_at"`
	// RepoInitializedAt is when the repository was first known to exist, ""
	// until then. Once set, backups no longer create the repository.
	RepoInitializedAt string `json:"repo_initialized_at"`
	// HasRepoPassword reports whether this destination has a stored password
	// for a pre-existing repository (captured when it was imported). Never the
	// password itself — credentials are write-only, like everywhere else in
	// this API.
	HasRepoPassword bool `json:"has_repo_password"`
	// HasMaintenanceCredentials reports whether this destination has a
	// separate maintenance credential set (ADR 0031): only its maintenance
	// agent then receives credentials meant to delete, and backups get the
	// others. Never the credentials themselves.
	HasMaintenanceCredentials bool `json:"has_maintenance_credentials"`

	// Retention — issue #130: one configuration per destination, applied
	// uniformly to every policy's own snapshot-tag pool here.
	RetentionLast        int    `json:"retention_last"`
	RetentionHourly      int    `json:"retention_hourly"`
	RetentionDaily       int    `json:"retention_daily"`
	RetentionWeekly      int    `json:"retention_weekly"`
	RetentionMonthly     int    `json:"retention_monthly"`
	RetentionYearly      int    `json:"retention_yearly"`
	RetentionSchedule    string `json:"retention_schedule"`
	RetentionEnabled     bool   `json:"retention_enabled"`
	RetentionAgentID     string `json:"retention_agent_id"` // "" if unset
	RetentionAgentName   string `json:"retention_agent_name"`
	AppendOnly           bool   `json:"append_only"`
	RetentionNeedsReview bool   `json:"retention_needs_review"`
	// Retention scope (issue #559): "policies" (the attached policies'
	// snapshots only) or "repository" (every snapshot of the repository, in
	// one more pass grouped by RetentionGroupBy and narrowed by
	// RetentionHosts and RetentionTags). Changed through
	// PUT /destinations/{id}/retention-scope only.
	RetentionScope   string   `json:"retention_scope"`
	RetentionGroupBy string   `json:"retention_group_by"`
	RetentionHosts   []string `json:"retention_hosts"`
	RetentionTags    []string `json:"retention_tags"`
	// RepositoryRetentionAvailable reports that the maintenance agent runs
	// the repository-wide pass and its preview.
	RepositoryRetentionAvailable bool `json:"repository_retention_available"`

	// Integrity check — issue #307, run by the retention agent above, which
	// acts as the destination's maintenance agent. LastCheck* describe the
	// most recent completed check: LastCheckStatus is "" when none has
	// completed yet.
	CheckEnabled       bool   `json:"check_enabled"`
	CheckSchedule      string `json:"check_schedule"`
	CheckMode          string `json:"check_mode"`
	CheckSubsetPercent int    `json:"check_subset_percent"`
	LastCheckAt        string `json:"last_check_at"`
	LastCheckStatus    string `json:"last_check_status"`
	LastCheckJobID     string `json:"last_check_job_id"`

	// Staleness alerts for retention and the integrity check: the setting
	// (-1 automatic, 0 off, else hours), the limit in effect in hours (0 when
	// not watched) and when the current breach was reported ("" if none).
	RetentionStaleAfterHours int    `json:"retention_stale_after_hours"`
	RetentionStaleLimitHours int    `json:"retention_stale_limit_hours"`
	RetentionStaleSince      string `json:"retention_stale_since"`
	CheckStaleAfterHours     int    `json:"check_stale_after_hours"`
	CheckStaleLimitHours     int    `json:"check_stale_limit_hours"`
	CheckStaleSince          string `json:"check_stale_since"`
	// Healthchecks.io ping URLs of the retention sweeps and integrity checks
	// (admin only, see forReader).
	RetentionHealthcheckURL string `json:"retention_healthcheck_url"`
	CheckHealthcheckURL     string `json:"check_healthcheck_url"`
	// Mode "rolling": the next run reads part CheckRollingNext of
	// CheckRollingParts. LastFullCoverageAt is when the pack data was last
	// read in full without error, "" if never.
	CheckRollingParts  int    `json:"check_rolling_parts"`
	CheckRollingNext   int    `json:"check_rolling_next"`
	LastFullCoverageAt string `json:"last_full_coverage_at"`
	// PolicyCount is how many live policies write to this destination —
	// backs the "already used by N other policies" notice in the policy
	// editor's destination picker.
	PolicyCount int64 `json:"policy_count"`
	// Locks are the jobs currently holding this destination, oldest first,
	// empty when it is free: backups hold it shared, a retention sweep or
	// integrity check exclusive (issue #319), and so does a backup while the
	// repository is not known to exist yet (issue #604). Lets the GUI explain
	// why a job on this destination is waiting.
	Locks []destinationLockResponse `json:"locks"`

	// Maintenance is the destination's maintenance mode (ADR 0026), null when
	// it is not in maintenance.
	Maintenance *destinationMaintenanceResponse `json:"maintenance"`
	// RepairAvailable reports that the maintenance agent can run repairs: it
	// reported the repair capability at its last registration.
	RepairAvailable bool `json:"repair_available"`
}

// destinationMaintenanceResponse describes a destination in maintenance. No
// job can claim it meanwhile. Effective is true once the jobs that held it
// when the maintenance started have ended: only then can a repair start.
// RepairJobID is set when a repair put the destination in maintenance for
// its own duration, "" when an admin did.
type destinationMaintenanceResponse struct {
	Since       string `json:"since"`
	By          string `json:"by"`
	RepairJobID string `json:"repair_job_id"`
	Effective   bool   `json:"effective"`
}

// maintenanceAgentInfo is what a destination response shows of its
// maintenance agent, resolved by the caller.
type maintenanceAgentInfo struct {
	Name                         string
	RepairAvailable              bool
	RepositoryRetentionAvailable bool
}

// newMaintenanceAgentInfo is what a destination response shows of agent.
func newMaintenanceAgentInfo(agent *db.Agent) maintenanceAgentInfo {
	return maintenanceAgentInfo{
		Name:                         agent.Name,
		RepairAvailable:              agent.RepairAvailable,
		RepositoryRetentionAvailable: agent.RepositoryRetentionAvailable,
	}
}

// destinationLockResponse is one job's hold on a destination.
type destinationLockResponse struct {
	JobID string `json:"job_id"`
	Mode  string `json:"mode"` // "shared" | "exclusive"
	Since string `json:"since"`
}

// singleDestinationResponse builds a destinationResponse for a single
// destination, resolving its policy count and retention agent name — the
// non-batched counterpart to List's dedup loop, used by Create/GetByID/Update
// where there's only ever one destination to resolve.
func (h *DestinationHandler) singleDestinationResponse(ctx context.Context, d *db.Destination) destinationResponse {
	var policyCount int64
	if counts, err := h.repo.PolicyCountsByDestination(ctx); err == nil {
		policyCount = counts[d.ID]
	}
	var agentInfo maintenanceAgentInfo
	if d.RetentionAgentID != nil {
		if agent, err := h.agentRepo.GetByID(ctx, *d.RetentionAgentID); err == nil {
			agentInfo = newMaintenanceAgentInfo(agent)
		}
	}
	locks, err := h.repo.ListLocks(ctx, []uuid.UUID{d.ID})
	if err != nil {
		h.logger.Warn("failed to load destination locks", zap.String("destination_id", d.ID.String()), zap.Error(err))
	}
	return destinationToResponse(d, policyCount, agentInfo, locks)
}

// destinationToResponse converts a db.Destination to a destinationResponse.
// policyCount, the maintenance agent and locks (the destination's own) are
// resolved by the caller (List/GetByID) to avoid this pure conversion function
// needing repository access.
func destinationToResponse(d *db.Destination, policyCount int64, agent maintenanceAgentInfo, locks []db.DestinationLock) destinationResponse {
	resp := destinationResponse{
		ID:            d.ID.String(),
		Name:          d.Name,
		Type:          d.Type,
		Config:        d.Config,
		Enabled:       d.Enabled,
		CreatedAt:     d.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     d.UpdatedAt.UTC().Format(time.RFC3339),
		RepoSizeBytes: d.RepoSizeBytes,
		RepoSizeUpdatedAt: func() string {
			if d.RepoSizeUpdatedAt == nil {
				return ""
			}
			return d.RepoSizeUpdatedAt.UTC().Format(time.RFC3339)
		}(),
		RepoInitializedAt: func() string {
			if d.RepoInitializedAt == nil {
				return ""
			}
			return d.RepoInitializedAt.UTC().Format(time.RFC3339)
		}(),
		HasRepoPassword:      d.RepoPassword != "",
		RetentionLast:        d.RetentionLast,
		RetentionHourly:      d.RetentionHourly,
		RetentionDaily:       d.RetentionDaily,
		RetentionWeekly:      d.RetentionWeekly,
		RetentionMonthly:     d.RetentionMonthly,
		RetentionYearly:      d.RetentionYearly,
		RetentionSchedule:    d.RetentionSchedule,
		RetentionEnabled:     d.RetentionEnabled,
		RetentionAgentName:   agent.Name,
		RepairAvailable:      agent.RepairAvailable,
		AppendOnly:           d.AppendOnly,
		RetentionNeedsReview: d.RetentionNeedsReview,
		RetentionScope:       d.RetentionScope,
		RetentionGroupBy:     d.RetentionGroupBy,
		CheckEnabled:         d.CheckEnabled,
		CheckSchedule:        d.CheckSchedule,
		CheckMode:            d.CheckMode,
		CheckSubsetPercent:   d.CheckSubsetPercent,
		CheckRollingParts:    d.CheckRollingParts,
		CheckRollingNext:     d.CheckRollingNext,
		LastCheckStatus:      d.LastCheckStatus,
		PolicyCount:          policyCount,
		Locks:                make([]destinationLockResponse, 0, len(locks)),
	}
	resp.HasMaintenanceCredentials = destutil.HasMaintenanceCredentials(d)
	if d.LastCheckAt != nil {
		resp.LastCheckAt = d.LastCheckAt.UTC().Format(time.RFC3339)
	}
	if d.LastCheckJobID != nil {
		resp.LastCheckJobID = d.LastCheckJobID.String()
	}
	resp.RetentionStaleAfterHours = d.RetentionStaleAfterHours
	resp.CheckStaleAfterHours = d.CheckStaleAfterHours
	retentionLimit, checkLimit := destinationStaleLimits(d, time.Now())
	resp.RetentionStaleLimitHours = hours(retentionLimit)
	resp.CheckStaleLimitHours = hours(checkLimit)
	resp.RetentionStaleSince = formatTimeOrEmpty(d.RetentionStaleSince)
	resp.CheckStaleSince = formatTimeOrEmpty(d.CheckStaleSince)
	resp.RetentionHealthcheckURL = d.RetentionHealthcheckURL
	resp.CheckHealthcheckURL = d.CheckHealthcheckURL
	if d.LastFullCoverageAt != nil {
		resp.LastFullCoverageAt = d.LastFullCoverageAt.UTC().Format(time.RFC3339)
	}
	for _, l := range locks {
		resp.Locks = append(resp.Locks, destinationLockResponse{
			JobID: l.JobID.String(),
			Mode:  l.Mode,
			Since: l.AcquiredAt.UTC().Format(time.RFC3339),
		})
	}
	if d.MaintenanceSince != nil {
		m := &destinationMaintenanceResponse{
			Since:     d.MaintenanceSince.UTC().Format(time.RFC3339),
			By:        d.MaintenanceBy,
			Effective: len(locks) == 0,
		}
		if d.MaintenanceJobID != nil {
			m.RepairJobID = d.MaintenanceJobID.String()
		}
		resp.Maintenance = m
	}
	if d.RetentionAgentID != nil {
		resp.RetentionAgentID = d.RetentionAgentID.String()
	}
	resp.RepositoryRetentionAvailable = agent.RepositoryRetentionAvailable
	if resp.RetentionScope == "" {
		resp.RetentionScope = retention.ScopePolicies
	}
	// A corrupt filter column reads as no filter here; a sweep refuses to
	// run with it (destutil.RepositorySweep).
	hosts, tags, _ := destutil.RetentionFilters(d)
	resp.RetentionHosts = nonNil(hosts)
	resp.RetentionTags = nonNil(tags)
	return resp
}

// forReader removes from a destination response what only admins may read:
// the Healthchecks.io ping URLs, which are themselves the credential that
// reports a run's outcome (as for policies, see policyResponse.forReader).
func (resp destinationResponse) forReader(r *http.Request) destinationResponse {
	if isAdmin(r) {
		return resp
	}
	resp.RetentionHealthcheckURL = ""
	resp.CheckHealthcheckURL = ""
	return resp
}

// destinationStaleLimits returns the staleness limits of the destination's
// retention sweeps and integrity checks in effect at now, 0 for one that is
// not watched: the conditions of the staleness sweep.
func destinationStaleLimits(d *db.Destination, now time.Time) (retention, check time.Duration) {
	if d.Enabled && d.RetentionEnabled && !d.AppendOnly && d.RetentionSchedule != "" {
		retention = staleness.Limit(d.RetentionStaleAfterHours, d.RetentionSchedule, time.Local, now)
	}
	if d.Enabled && d.CheckEnabled && d.CheckSchedule != "" {
		check = staleness.Limit(d.CheckStaleAfterHours, d.CheckSchedule, time.Local, now)
	}
	return retention, check
}

// listDestinationsResponse wraps a paginated list of destinations.
type listDestinationsResponse struct {
	Items []destinationResponse `json:"items"`
	Total int64                 `json:"total"`
}

// validDestinationTypes lists the accepted destination type values.
var validDestinationTypes = map[string]bool{
	"local":  true,
	"s3":     true,
	"sftp":   true,
	"rest":   true,
	"rclone": true,
}

// List handles GET /api/v1/destinations.
// Supports an optional ?search= query parameter for substring name filtering.
func (h *DestinationHandler) List(w http.ResponseWriter, r *http.Request) {
	// Optional server-side sort (e.g. ?sort=usage&order=desc).
	opts := sortedPaginationOpts(r)

	var destinations []db.Destination
	var total int64
	var err error

	if search := r.URL.Query().Get("search"); search != "" {
		destinations, total, err = h.repo.ListFiltered(r.Context(), repositories.DestinationFilter{Search: search}, opts)
	} else {
		destinations, total, err = h.repo.List(r.Context(), opts)
	}
	if err != nil {
		h.logger.Error("failed to list destinations", zap.Error(err))
		ErrInternal(w)
		return
	}

	policyCounts, err := h.repo.PolicyCountsByDestination(r.Context())
	if err != nil {
		h.logger.Warn("failed to load policy counts for destinations list", zap.Error(err))
		policyCounts = map[uuid.UUID]int64{}
	}

	// Dedup retention agent IDs before resolving names, same technique as
	// PolicyHandler.List's agent-name batching, to avoid N+1 lookups.
	agentByID := make(map[uuid.UUID]maintenanceAgentInfo)
	for i := range destinations {
		if destinations[i].RetentionAgentID != nil {
			agentByID[*destinations[i].RetentionAgentID] = maintenanceAgentInfo{}
		}
	}
	for agentID := range agentByID {
		if agent, err := h.agentRepo.GetByID(r.Context(), agentID); err == nil {
			agentByID[agentID] = newMaintenanceAgentInfo(agent)
		}
	}

	// One query for the locks of the whole page.
	destIDs := make([]uuid.UUID, len(destinations))
	for i := range destinations {
		destIDs[i] = destinations[i].ID
	}
	locksByDest := make(map[uuid.UUID][]db.DestinationLock)
	if locks, err := h.repo.ListLocks(r.Context(), destIDs); err != nil {
		h.logger.Warn("failed to load locks for destinations list", zap.Error(err))
	} else {
		for _, l := range locks {
			locksByDest[l.DestinationID] = append(locksByDest[l.DestinationID], l)
		}
	}

	items := make([]destinationResponse, len(destinations))
	for i := range destinations {
		var agentInfo maintenanceAgentInfo
		if destinations[i].RetentionAgentID != nil {
			agentInfo = agentByID[*destinations[i].RetentionAgentID]
		}
		items[i] = destinationToResponse(&destinations[i], policyCounts[destinations[i].ID], agentInfo, locksByDest[destinations[i].ID]).forReader(r)
		if items[i].Maintenance != nil {
			items[i].Maintenance.By = requesterFor(r, items[i].Maintenance.By)
		}
	}

	Ok(w, listDestinationsResponse{Items: items, Total: total})
}

// createDestinationRequest is the JSON body expected by POST /api/v1/destinations.
// Credentials is a JSON string containing provider-specific auth data
// (e.g. access key + secret for S3). It is encrypted at rest automatically
// by EncryptedString — the handler stores it as plain text and the DB layer
// handles encryption transparently.
type createDestinationRequest struct {
	Name               string `json:"name"`
	Type               string `json:"type"`
	Credentials        string `json:"credentials"` // JSON, stored encrypted
	Config             string `json:"config"`      // JSON, not sensitive
	ImportAgentID      string `json:"import_agent_id,omitempty"`
	ImportRepoPassword string `json:"import_repo_password,omitempty"`

	// MaintenanceCredentials is the optional credential set of the
	// maintenance agent's jobs (ADR 0031), JSON, stored encrypted. s3 and
	// rest only; blank means none.
	MaintenanceCredentials string `json:"maintenance_credentials"`

	// Retention — issue #130, all optional at creation (defaults: disabled).
	RetentionLast     int    `json:"retention_last"`
	RetentionHourly   int    `json:"retention_hourly"`
	RetentionDaily    int    `json:"retention_daily"`
	RetentionWeekly   int    `json:"retention_weekly"`
	RetentionMonthly  int    `json:"retention_monthly"`
	RetentionYearly   int    `json:"retention_yearly"`
	RetentionSchedule string `json:"retention_schedule"`
	RetentionEnabled  bool   `json:"retention_enabled"`
	RetentionAgentID  string `json:"retention_agent_id"`
	AppendOnly        bool   `json:"append_only"`

	// Integrity check — issue #307, all optional at creation. Omitting
	// check_enabled turns the check on with defaultCheckSchedule, as the GUI
	// form does; mode defaults to "subset" and the share to 5%, the parts
	// of mode "rolling" to 30.
	CheckEnabled       *bool  `json:"check_enabled"`
	CheckSchedule      string `json:"check_schedule"`
	CheckMode          string `json:"check_mode"`
	CheckSubsetPercent int    `json:"check_subset_percent"`

	// Staleness alerts, optional: omitted means automatic (db.StaleAuto),
	// derived from the schedule. Healthchecks.io ping URLs, optional.
	RetentionStaleAfterHours *int   `json:"retention_stale_after_hours"`
	CheckStaleAfterHours     *int   `json:"check_stale_after_hours"`
	RetentionHealthcheckURL  string `json:"retention_healthcheck_url"`
	CheckHealthcheckURL      string `json:"check_healthcheck_url"`
	CheckRollingParts        int    `json:"check_rolling_parts"`
}

type createDestinationResponse struct {
	destinationResponse
	Import *importDestinationResponse `json:"import,omitempty"`
}

// Create handles POST /api/v1/destinations.
func (h *DestinationHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req createDestinationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if refuseTokenCredentialChange(w, r, hasNonEmptyCredential(req.Credentials) || hasNonEmptyCredential(req.MaintenanceCredentials)) {
		return
	}

	if req.Name == "" {
		ErrBadRequest(w, "name is required")
		return
	}
	if !validDestinationTypes[req.Type] {
		ErrBadRequest(w, "type must be one of: local, s3, sftp, rest, rclone")
		return
	}
	if req.Config == "" {
		req.Config = "{}"
	}
	if err := destutil.ValidateConfig(req.Type, req.Config); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	if err := destutil.ValidateCredentials(req.Type, req.Credentials); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	if hasNonEmptyCredential(req.MaintenanceCredentials) {
		if err := destutil.ValidateMaintenanceCredentials(req.Type, req.MaintenanceCredentials, req.Credentials); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	} else {
		req.MaintenanceCredentials = ""
	}
	if req.RetentionEnabled && req.AppendOnly {
		ErrBadRequest(w, "retention cannot be enabled on an append-only destination")
		return
	}
	if err := validateRetentionKeep(req.RetentionEnabled, req.RetentionLast, req.RetentionHourly, req.RetentionDaily,
		req.RetentionWeekly, req.RetentionMonthly, req.RetentionYearly); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	if req.RetentionSchedule != "" {
		if err := validateSchedule(req.RetentionSchedule); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	}
	checkEnabled := true
	if req.CheckEnabled != nil {
		checkEnabled = *req.CheckEnabled
	} else if req.CheckSchedule == "" {
		req.CheckSchedule = defaultCheckSchedule
	}
	if req.CheckMode == "" {
		req.CheckMode = checkscheduler.ModeSubset
	}
	if req.CheckSubsetPercent == 0 {
		req.CheckSubsetPercent = defaultCheckSubsetPercent
	}
	if req.CheckRollingParts == 0 {
		req.CheckRollingParts = defaultCheckRollingParts
	}
	if err := validateCheckSettings(req.CheckSchedule, req.CheckMode, req.CheckSubsetPercent, req.CheckRollingParts); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	retentionStale, checkStale := db.StaleAuto, db.StaleAuto
	if req.RetentionStaleAfterHours != nil {
		retentionStale = *req.RetentionStaleAfterHours
	}
	if req.CheckStaleAfterHours != nil {
		checkStale = *req.CheckStaleAfterHours
	}
	if err := validateMaintenanceAlerts(retentionStale, checkStale, req.RetentionHealthcheckURL, req.CheckHealthcheckURL); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	var retentionAgentID *uuid.UUID
	if req.RetentionAgentID != "" {
		agentID, err := uuid.Parse(req.RetentionAgentID)
		if err != nil {
			ErrBadRequest(w, "retention_agent_id must be a valid UUID")
			return
		}
		if _, err := h.agentRepo.GetByID(r.Context(), agentID); err != nil {
			if errors.Is(err, repositories.ErrNotFound) {
				ErrBadRequest(w, "retention agent not found")
				return
			}
			h.logger.Error("failed to look up retention agent", zap.String("agent_id", agentID.String()), zap.Error(err))
			ErrInternal(w)
			return
		}
		retentionAgentID = &agentID
	}

	dest := &db.Destination{
		Name:               req.Name,
		Type:               req.Type,
		Credentials:        db.EncryptedString(req.Credentials),
		Config:             req.Config,
		Enabled:            true,
		RetentionLast:      req.RetentionLast,
		RetentionHourly:    req.RetentionHourly,
		RetentionDaily:     req.RetentionDaily,
		RetentionWeekly:    req.RetentionWeekly,
		RetentionMonthly:   req.RetentionMonthly,
		RetentionYearly:    req.RetentionYearly,
		RetentionSchedule:  req.RetentionSchedule,
		RetentionEnabled:   req.RetentionEnabled,
		RetentionAgentID:   retentionAgentID,
		AppendOnly:         req.AppendOnly,
		CheckEnabled:       checkEnabled,
		CheckSchedule:      req.CheckSchedule,
		CheckMode:          req.CheckMode,
		CheckSubsetPercent: req.CheckSubsetPercent,

		RetentionStaleAfterHours: retentionStale,
		CheckStaleAfterHours:     checkStale,
		RetentionHealthcheckURL:  req.RetentionHealthcheckURL,
		CheckHealthcheckURL:      req.CheckHealthcheckURL,
		CheckRollingParts:        req.CheckRollingParts,
		CheckRollingNext:         1,
	}
	dest.MaintenanceCredentials = db.EncryptedString(req.MaintenanceCredentials)

	ctx := r.Context()

	// If import fields are provided, test via agent BEFORE persisting anything.
	// BuildEnv/BuildRepoURL work on the in-memory dest because db.EncryptedString
	// returns the raw string when not persisted through GORM.
	var importResult *agentmanager.SnapshotImportResult
	if req.ImportAgentID != "" {
		payload := snapshotsync.NewImportPayload(dest, req.ImportRepoPassword)
		payloadBytes, err := json.Marshal(payload)
		if err != nil {
			h.logger.Error("failed to marshal import payload", zap.Error(err))
			ErrInternal(w)
			return
		}
		// Listing snapshots on a cold remote repository can exceed the server's
		// default 30s write timeout; extend it past the agent wait
		// (snapshotImportTimeout, 5m) so the response — success or the 503 —
		// can always be written.
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Minute)); err != nil {
			h.logger.Debug("import: could not extend write deadline", zap.Error(err))
		}
		correlationID := uuid.New().String()
		res, err := h.agentMgr.RequestSnapshotImport(ctx, req.ImportAgentID, correlationID, payloadBytes)
		if err != nil {
			if errors.Is(err, agentmanager.ErrAgentNotConnected) {
				ErrConflict(w, "agent is not connected")
				return
			}
			if errors.Is(err, agentmanager.ErrSnapshotImportTimeout) {
				ErrServiceUnavailable(w, "agent did not respond in time")
				return
			}
			h.logger.Error("snapshot import test failed", zap.Error(err))
			ErrInternal(w)
			return
		}
		if res.Err != "" {
			ErrUnprocessable(w, extractResticMessage(res.Err))
			return
		}
		importResult = &res
		// Store the repository password: the imported snapshots have no policy
		// to take it from, and browse/restore need it.
		dest.RepoPassword = db.EncryptedString(req.ImportRepoPassword)
	}

	if err := h.repo.Create(ctx, dest); err != nil {
		h.logger.Error("failed to create destination", zap.Error(err))
		ErrInternal(w)
		return
	}

	if h.retentionSched != nil {
		if err := h.retentionSched.AddDestination(dest); err != nil {
			h.logger.Warn("failed to add destination to retention scheduler", zap.String("id", dest.ID.String()), zap.Error(err))
		}
	}
	if h.checkSched != nil {
		if err := h.checkSched.AddDestination(dest); err != nil {
			h.logger.Warn("failed to add destination to check scheduler", zap.String("id", dest.ID.String()), zap.Error(err))
		}
	}

	resp := createDestinationResponse{destinationResponse: h.singleDestinationResponse(ctx, dest)}

	if importResult != nil {
		out := h.snapshotSync.PersistImported(ctx, dest, importResult)
		logAudit(r, h.auditRepo, h.logger, "destination.import", "destination", dest.ID.String(), map[string]any{
			"found":    len(importResult.Snapshots),
			"imported": out.Imported,
			"skipped":  out.Skipped,
			"failed":   out.Failed,
		})
		imp := newImportDestinationResponse(len(importResult.Snapshots), out)
		resp.Import = &imp
	}

	logAudit(r, h.auditRepo, h.logger, "destination.create", "destination", dest.ID.String(), map[string]any{
		"name": dest.Name, "type": dest.Type, "maintenance_credentials": destutil.HasMaintenanceCredentials(dest),
	})
	Created(w, resp)
}

// GetByID handles GET /api/v1/destinations/{id}.
func (h *DestinationHandler) GetByID(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	dest, err := h.repo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get destination", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	resp := h.singleDestinationResponse(r.Context(), dest).forReader(r)
	if resp.Maintenance != nil {
		resp.Maintenance.By = requesterFor(r, resp.Maintenance.By)
	}
	Ok(w, resp)
}

// updateDestinationRequest is the JSON body for PATCH /api/v1/destinations/{id}.
// All fields are optional — only non-nil values are applied.
type updateDestinationRequest struct {
	Name        *string `json:"name"`
	Credentials *string `json:"credentials"`
	Config      *string `json:"config"`
	Enabled     *bool   `json:"enabled"`
	// MaintenanceCredentials replaces the maintenance credential set (ADR
	// 0031); blank keeps the stored one, like Credentials.
	// RemoveMaintenanceCredentials deletes it, so every job uses Credentials
	// again. The two cannot be combined.
	MaintenanceCredentials       *string `json:"maintenance_credentials"`
	RemoveMaintenanceCredentials bool    `json:"remove_maintenance_credentials"`

	// Retention — issue #130. All optional; only non-nil values are applied.
	RetentionLast     *int    `json:"retention_last"`
	RetentionHourly   *int    `json:"retention_hourly"`
	RetentionDaily    *int    `json:"retention_daily"`
	RetentionWeekly   *int    `json:"retention_weekly"`
	RetentionMonthly  *int    `json:"retention_monthly"`
	RetentionYearly   *int    `json:"retention_yearly"`
	RetentionSchedule *string `json:"retention_schedule"`
	RetentionEnabled  *bool   `json:"retention_enabled"`
	// RetentionAgentID: "" clears the assignment.
	RetentionAgentID *string `json:"retention_agent_id"`
	AppendOnly       *bool   `json:"append_only"`

	// Integrity check — issue #307. All optional; only non-nil values are
	// applied.
	CheckEnabled       *bool   `json:"check_enabled"`
	CheckSchedule      *string `json:"check_schedule"`
	CheckMode          *string `json:"check_mode"`
	CheckSubsetPercent *int    `json:"check_subset_percent"`

	// Staleness alerts and Healthchecks.io ping URLs. All optional; only
	// non-nil values are applied.
	RetentionStaleAfterHours *int    `json:"retention_stale_after_hours"`
	CheckStaleAfterHours     *int    `json:"check_stale_after_hours"`
	RetentionHealthcheckURL  *string `json:"retention_healthcheck_url"`
	CheckHealthcheckURL      *string `json:"check_healthcheck_url"`
	CheckRollingParts        *int    `json:"check_rolling_parts"`
}

// Update handles PATCH /api/v1/destinations/{id}.
func (h *DestinationHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	var req updateDestinationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	// Blank credentials keep the stored ones and change nothing.
	setsCredentials := req.Credentials != nil && hasNonEmptyCredential(*req.Credentials) ||
		req.MaintenanceCredentials != nil && hasNonEmptyCredential(*req.MaintenanceCredentials) ||
		req.RemoveMaintenanceCredentials
	if refuseTokenCredentialChange(w, r, setsCredentials) {
		return
	}

	dest, err := h.repo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get destination for update", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	retentionWatch, checkWatch := destinationStaleWatches(dest)

	if req.Name != nil {
		if *req.Name == "" {
			ErrBadRequest(w, "name cannot be empty")
			return
		}
		dest.Name = *req.Name
	}
	// Only what the PATCH changes is validated, so a legacy row can still be
	// renamed or disabled; BuildRepoURL refuses an invalid rclone remote at
	// dispatch time regardless, and BuildEnv ignores rclone credentials.
	// Blank credentials mean "keep the stored ones" and are not validated.
	if req.Config != nil {
		if err := destutil.ValidateConfig(dest.Type, *req.Config); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	}
	if req.Credentials != nil && hasNonEmptyCredential(*req.Credentials) {
		if err := destutil.ValidateCredentials(dest.Type, *req.Credentials); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	}
	oldSweepRepoURL := destutil.BuildRepoURL(destutil.ForRole(dest, destutil.RoleMaintenance))
	newCredentials := req.Credentials != nil && hasNonEmptyCredential(*req.Credentials)
	if newCredentials {
		dest.Credentials = db.EncryptedString(*req.Credentials)
	}
	// Maintenance credentials (ADR 0031): replaced, removed or kept.
	newMaintenance := req.MaintenanceCredentials != nil && hasNonEmptyCredential(*req.MaintenanceCredentials)
	if newMaintenance && req.RemoveMaintenanceCredentials {
		ErrBadRequest(w, "maintenance_credentials and remove_maintenance_credentials cannot be combined")
		return
	}
	oldMaintenanceHost := destutil.MaintenanceCredentialHost(dest)
	maintenanceChange := ""
	switch {
	case newMaintenance:
		if err := destutil.ValidateMaintenanceCredentials(dest.Type, *req.MaintenanceCredentials, string(dest.Credentials)); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
		dest.MaintenanceCredentials = db.EncryptedString(*req.MaintenanceCredentials)
		maintenanceChange = "set"
	case req.RemoveMaintenanceCredentials:
		if dest.MaintenanceCredentials != "" {
			maintenanceChange = "removed"
		}
		dest.MaintenanceCredentials = ""
	case newCredentials && destutil.HasMaintenanceCredentials(dest) &&
		destutil.SameIdentity(dest.Type, string(dest.Credentials), string(dest.MaintenanceCredentials)):
		// New backup credentials must not be the stored maintenance ones.
		ErrBadRequest(w, destutil.ErrMaintenanceCredentialsSame.Error())
		return
	}
	oldRepoURL := destutil.BuildRepoURL(dest)
	oldMaintenanceRepoURL := destutil.BuildRepoURL(destutil.ForRole(dest, destutil.RoleMaintenance))
	oldHost := destutil.CredentialHost(dest)
	if req.Config != nil {
		dest.Config = *req.Config
	}
	// Blank credentials keep the stored ones, but only for the server they
	// were entered for: the next backup would otherwise send them to whatever
	// host the update names (S-17).
	newHost := destutil.CredentialHost(dest)
	if newHost != oldHost && !newCredentials && hasNonEmptyCredential(string(dest.Credentials)) {
		ErrBadRequest(w, "the server changed: enter the credentials again for "+newHost)
		return
	}
	// The same holds for kept maintenance credentials: those without their
	// own address follow the configured one.
	keptMaintenance := !newMaintenance && !req.RemoveMaintenanceCredentials
	if newMaintenanceHost := destutil.MaintenanceCredentialHost(dest); keptMaintenance && oldMaintenanceHost != "" &&
		newMaintenanceHost != oldMaintenanceHost {
		ErrBadRequest(w, "the server changed: enter the maintenance credentials again for "+newMaintenanceHost)
		return
	}
	// A new location holds a new repository, which the next backup creates.
	repoMoved := destutil.BuildRepoURL(dest) != oldRepoURL
	// Kept maintenance credentials with their own URL still name the old
	// repository: retention would go on deleting there, and never here.
	if repoMoved && keptMaintenance && destutil.HasMaintenanceCredentials(dest) &&
		destutil.BuildRepoURL(destutil.ForRole(dest, destutil.RoleMaintenance)) == oldMaintenanceRepoURL {
		ErrBadRequest(w, "the repository moved: enter the maintenance credentials again with their URL for the new one")
		return
	}
	// The repository scope was previewed and confirmed for the repository the
	// sweeps ran on: on another one, they go back to the policies' snapshots.
	scopeReset := dest.RetentionScope == retention.ScopeRepository &&
		destutil.BuildRepoURL(destutil.ForRole(dest, destutil.RoleMaintenance)) != oldSweepRepoURL
	if scopeReset {
		dest.RetentionScope = retention.ScopePolicies
	}
	if req.Enabled != nil {
		dest.Enabled = *req.Enabled
	}

	// Retention (issue #130). retentionTouched gates the "admin explicitly
	// reconfigured this" signal that clears RetentionNeedsReview — a plain
	// Enabled/Name/Credentials edit must not silently clear a review flag the
	// admin never actually looked at.
	retentionTouched := req.RetentionLast != nil || req.RetentionHourly != nil || req.RetentionDaily != nil ||
		req.RetentionWeekly != nil || req.RetentionMonthly != nil || req.RetentionYearly != nil ||
		req.RetentionSchedule != nil || req.RetentionEnabled != nil || req.RetentionAgentID != nil

	if req.AppendOnly != nil {
		dest.AppendOnly = *req.AppendOnly
	}
	effectiveRetentionEnabled := dest.RetentionEnabled
	if req.RetentionEnabled != nil {
		effectiveRetentionEnabled = *req.RetentionEnabled
	}
	if effectiveRetentionEnabled && dest.AppendOnly {
		ErrBadRequest(w, "retention cannot be enabled on an append-only destination")
		return
	}
	if req.RetentionSchedule != nil {
		if *req.RetentionSchedule != "" {
			if err := validateSchedule(*req.RetentionSchedule); err != nil {
				ErrBadRequest(w, err.Error())
				return
			}
		}
		dest.RetentionSchedule = *req.RetentionSchedule
	}
	if req.RetentionAgentID != nil {
		if *req.RetentionAgentID == "" {
			dest.RetentionAgentID = nil
		} else {
			agentID, err := uuid.Parse(*req.RetentionAgentID)
			if err != nil {
				ErrBadRequest(w, "retention_agent_id must be a valid UUID")
				return
			}
			agent, err := h.agentRepo.GetByID(r.Context(), agentID)
			if err != nil {
				if errors.Is(err, repositories.ErrNotFound) {
					ErrBadRequest(w, "retention agent not found")
					return
				}
				h.logger.Error("failed to look up retention agent", zap.String("agent_id", agentID.String()), zap.Error(err))
				ErrInternal(w)
				return
			}
			// The repository-wide pass would be refused at every sweep.
			if dest.RetentionScope == retention.ScopeRepository && !agent.RepositoryRetentionAvailable {
				ErrBadRequest(w, "agent "+agent.Name+" does not support the repository retention scope of this destination: update it, or switch the scope back to policies first")
				return
			}
			dest.RetentionAgentID = &agentID
		}
	}
	if req.RetentionLast != nil {
		dest.RetentionLast = *req.RetentionLast
	}
	if req.RetentionHourly != nil {
		dest.RetentionHourly = *req.RetentionHourly
	}
	if req.RetentionDaily != nil {
		dest.RetentionDaily = *req.RetentionDaily
	}
	if req.RetentionWeekly != nil {
		dest.RetentionWeekly = *req.RetentionWeekly
	}
	if req.RetentionMonthly != nil {
		dest.RetentionMonthly = *req.RetentionMonthly
	}
	if req.RetentionYearly != nil {
		dest.RetentionYearly = *req.RetentionYearly
	}
	dest.RetentionEnabled = effectiveRetentionEnabled
	// Checked only when the request changes retention, so a destination saved
	// before these rules existed can still be edited otherwise.
	if retentionTouched {
		if err := validateRetentionKeep(dest.RetentionEnabled, dest.RetentionLast, dest.RetentionHourly, dest.RetentionDaily,
			dest.RetentionWeekly, dest.RetentionMonthly, dest.RetentionYearly); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	}

	if req.CheckEnabled != nil {
		dest.CheckEnabled = *req.CheckEnabled
	}
	if req.CheckSchedule != nil {
		dest.CheckSchedule = *req.CheckSchedule
	}
	// Switching to mode "rolling" or changing its number of parts starts a
	// new cycle: parts of another partition say nothing about this one.
	if (req.CheckMode != nil && *req.CheckMode != dest.CheckMode && *req.CheckMode == checkscheduler.ModeRolling) ||
		(req.CheckRollingParts != nil && *req.CheckRollingParts != dest.CheckRollingParts) {
		dest.CheckRollingNext = 1
	}
	if req.CheckMode != nil {
		dest.CheckMode = *req.CheckMode
	}
	if req.CheckSubsetPercent != nil {
		dest.CheckSubsetPercent = *req.CheckSubsetPercent
	}
	if req.CheckRollingParts != nil {
		dest.CheckRollingParts = *req.CheckRollingParts
	}
	if err := validateCheckSettings(dest.CheckSchedule, dest.CheckMode, dest.CheckSubsetPercent, dest.CheckRollingParts); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}

	alertsTouched := req.RetentionStaleAfterHours != nil || req.CheckStaleAfterHours != nil ||
		req.RetentionHealthcheckURL != nil || req.CheckHealthcheckURL != nil
	if req.RetentionStaleAfterHours != nil {
		dest.RetentionStaleAfterHours = *req.RetentionStaleAfterHours
	}
	if req.CheckStaleAfterHours != nil {
		dest.CheckStaleAfterHours = *req.CheckStaleAfterHours
	}
	if req.RetentionHealthcheckURL != nil {
		dest.RetentionHealthcheckURL = *req.RetentionHealthcheckURL
	}
	if req.CheckHealthcheckURL != nil {
		dest.CheckHealthcheckURL = *req.CheckHealthcheckURL
	}
	// Checked only when the request changes them, like retention.
	if alertsTouched {
		if err := validateMaintenanceAlerts(dest.RetentionStaleAfterHours, dest.CheckStaleAfterHours,
			dest.RetentionHealthcheckURL, dest.CheckHealthcheckURL); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
	}

	if retentionTouched {
		// The admin explicitly saved retention config for this destination —
		// whatever ambiguity the migration backfill flagged has now been
		// resolved one way or another.
		dest.RetentionNeedsReview = false
	}

	newRetentionWatch, newCheckWatch := destinationStaleWatches(dest)
	if newRetentionWatch != retentionWatch {
		dest.RetentionStaleWatchedFrom = new(time.Now().UTC())
	}
	if newCheckWatch != checkWatch {
		dest.CheckStaleWatchedFrom = new(time.Now().UTC())
	}

	if err := h.repo.Update(r.Context(), dest); err != nil {
		h.logger.Error("failed to update destination", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	if repoMoved {
		if err := h.repo.ResetRepoInitialized(r.Context(), id); err != nil {
			h.logger.Error("failed to reset repository state after a location change", zap.String("id", id.String()), zap.Error(err))
			ErrInternal(w)
			return
		}
		dest.RepoInitializedAt = nil
		dest.CheckRollingNext = 1
		dest.LastFullCoverageAt = nil
	}

	if h.retentionSched != nil {
		if err := h.retentionSched.UpdateDestination(dest); err != nil {
			h.logger.Warn("failed to update retention scheduler for destination", zap.String("id", id.String()), zap.Error(err))
		}
	}
	if h.checkSched != nil {
		if err := h.checkSched.UpdateDestination(dest); err != nil {
			h.logger.Warn("failed to update check scheduler for destination", zap.String("id", id.String()), zap.Error(err))
		}
	}

	logAudit(r, h.auditRepo, h.logger, "destination.update", "destination", id.String(), map[string]any{
		"name": dest.Name, "retention_updated": retentionTouched, "location_changed": repoMoved, "host": newHost,
		"maintenance_credentials": maintenanceChange, "retention_scope_reset": scopeReset,
	})
	Ok(w, h.singleDestinationResponse(r.Context(), dest))
}

// ResetRepository handles POST /api/v1/destinations/{id}/reset-repository
// (admin only). Once a destination's repository is known to exist, backups
// no longer create it, so a missing repository fails them. This forgets that
// it existed: for storage replaced on purpose, where the next backup should
// start a new repository at the same location.
func (h *DestinationHandler) ResetRepository(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	if err := h.repo.ResetRepoInitialized(r.Context(), id); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to reset destination repository", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	dest, err := h.repo.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to reload destination after repository reset", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "destination.reset_repository", "destination", id.String(), map[string]any{"name": dest.Name})
	Ok(w, h.singleDestinationResponse(r.Context(), dest))
}

// maxRetentionKeep caps each retention keep value. The GUI enforces the same
// range.
const maxRetentionKeep = 1000

// validateRetentionKeep validates the keep-last/hourly/daily/weekly/monthly/
// yearly values of a destination's retention. An enabled retention needs at
// least one of them above 0: with none, restic forget is run without a rule
// and removes nothing.
func validateRetentionKeep(enabled bool, keep ...int) error {
	anyRule := false
	for _, k := range keep {
		if k < 0 || k > maxRetentionKeep {
			return fmt.Errorf("retention keep values must be between 0 and %d", maxRetentionKeep)
		}
		anyRule = anyRule || k > 0
	}
	if enabled && !anyRule {
		return errors.New("retention needs at least one keep value above 0")
	}
	return nil
}

// defaultCheckSubsetPercent is the share of pack data a "subset" integrity
// check reads when the request does not say.
const defaultCheckSubsetPercent = 5

// defaultCheckSchedule runs the integrity check of a new destination weekly,
// Sunday at 03:00, when the create request leaves check_enabled out. Matches
// the GUI form's default.
const defaultCheckSchedule = "0 3 * * 0"

// defaultCheckRollingParts is how many runs a "rolling" integrity check
// spreads one full read of the pack data over when the request does not say:
// about a month with a daily check.
const defaultCheckRollingParts = 30

// validateCheckSettings validates a destination's integrity check settings.
// An empty schedule is allowed: the check is then never run on its own.
func validateCheckSettings(schedule, mode string, subsetPercent, rollingParts int) error {
	if schedule != "" {
		if err := validateSchedule(schedule); err != nil {
			return err
		}
	}
	switch mode {
	case checkscheduler.ModeStructure, checkscheduler.ModeSubset, checkscheduler.ModeFull, checkscheduler.ModeRolling:
	default:
		return errors.New("check_mode must be one of: structure, subset, full, rolling")
	}
	if subsetPercent < 1 || subsetPercent > 100 {
		return errors.New("check_subset_percent must be between 1 and 100")
	}
	if rollingParts < checkscheduler.MinRollingParts || rollingParts > checkscheduler.MaxRollingParts {
		return fmt.Errorf("check_rolling_parts must be between %d and %d", checkscheduler.MinRollingParts, checkscheduler.MaxRollingParts)
	}
	return nil
}

// validateMaintenanceAlerts checks a destination's staleness alert settings
// and Healthchecks.io ping URLs.
func validateMaintenanceAlerts(retentionStale, checkStale int, retentionURL, checkURL string) error {
	if err := validateStaleAfterHours(retentionStale); err != nil {
		return errors.New("retention_stale_after_hours: " + err.Error())
	}
	if err := validateStaleAfterHours(checkStale); err != nil {
		return errors.New("check_stale_after_hours: " + err.Error())
	}
	if retentionURL != "" {
		if err := healthcheck.ValidateURL(retentionURL); err != nil {
			return errors.New("retention_" + err.Error())
		}
	}
	if checkURL != "" {
		if err := healthcheck.ValidateURL(checkURL); err != nil {
			return errors.New("check_" + err.Error())
		}
	}
	return nil
}

// hasNonEmptyCredential reports whether the credentials JSON carries at least
// one non-empty value. Prevents an edit form that never echoes secrets back
// from wiping stored credentials with a blank payload (e.g. {"password":""}).
func hasNonEmptyCredential(creds string) bool {
	s := strings.TrimSpace(creds)
	if s == "" || s == "{}" {
		return false
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return true // not a flat string map — treat as a real update
	}
	for _, v := range m {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// importDestinationRequest is the body for POST /api/v1/destinations/{id}/import.
type importDestinationRequest struct {
	AgentID      string `json:"agent_id"`
	RepoPassword string `json:"repo_password"`
}

// importDestinationResponse reports how many snapshots were found and saved.
// Found is what the repository holds; Imported were newly recorded; Skipped
// were already known for this destination; Failed could not be recorded, which
// the GUI must surface rather than pass off as a successful import.
type importDestinationResponse struct {
	Found    int `json:"found"`
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
	Failed   int `json:"failed"`
}

// newImportDestinationResponse builds the API payload from an import outcome.
func newImportDestinationResponse(found int, out snapshotsync.ImportOutcome) importDestinationResponse {
	return importDestinationResponse{
		Found:    found,
		Imported: out.Imported,
		Skipped:  out.Skipped,
		Failed:   out.Failed,
	}
}

// Import handles POST /api/v1/destinations/{id}/import.
// It dispatches a JOB_TYPE_IMPORT_SNAPSHOTS request to the chosen agent and
// persists any snapshots not already present in the database.
func (h *DestinationHandler) Import(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	var req importDestinationRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.AgentID == "" {
		ErrBadRequest(w, "agent_id is required")
		return
	}
	if req.RepoPassword == "" {
		ErrBadRequest(w, "repo_password is required")
		return
	}

	agentID, err := uuid.Parse(req.AgentID)
	if err != nil {
		ErrBadRequest(w, "invalid agent_id: must be a valid UUID")
		return
	}
	_ = agentID // used as string below

	ctx := r.Context()

	dest, err := h.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get destination for import", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	payload := snapshotsync.NewImportPayload(dest, req.RepoPassword)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		h.logger.Error("failed to marshal import payload", zap.Error(err))
		ErrInternal(w)
		return
	}

	// Listing snapshots on a cold remote repository can exceed the server's
	// default 30s write timeout; extend it past the agent wait
	// (snapshotImportTimeout, 5m) so the response — success or the 503 — can
	// always be written.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Minute)); err != nil {
		h.logger.Debug("import: could not extend write deadline", zap.Error(err))
	}
	correlationID := uuid.New().String()
	result, err := h.agentMgr.RequestSnapshotImport(ctx, req.AgentID, correlationID, payloadBytes)
	if err != nil {
		if errors.Is(err, agentmanager.ErrAgentNotConnected) {
			ErrConflict(w, "agent is not connected")
			return
		}
		if errors.Is(err, agentmanager.ErrSnapshotImportTimeout) {
			ErrServiceUnavailable(w, "agent did not respond in time")
			return
		}
		h.logger.Error("snapshot import request failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	if result.Err != "" {
		ErrServiceUnavailable(w, extractResticMessage(result.Err))
		return
	}

	// Store the repository password so the imported snapshots — which have no
	// policy to take it from — can later be browsed and restored. Non-fatal:
	// the snapshots are still worth recording without it.
	dest.RepoPassword = db.EncryptedString(req.RepoPassword)
	if err := h.repo.Update(ctx, dest); err != nil {
		h.logger.Warn("failed to store repository password on destination after import",
			zap.String("id", id.String()),
			zap.Error(err),
		)
	}

	out := h.snapshotSync.PersistImported(ctx, dest, &result)

	logAudit(r, h.auditRepo, h.logger, "destination.import", "destination", id.String(), map[string]any{
		"found":    len(result.Snapshots),
		"imported": out.Imported,
		"skipped":  out.Skipped,
		"failed":   out.Failed,
	})
	Ok(w, newImportDestinationResponse(len(result.Snapshots), out))
}

// checkRepoRequest is the body for POST /api/v1/destinations/{id}/check-repo.
type checkRepoRequest struct {
	AgentID      string `json:"agent_id"`
	RepoPassword string `json:"repo_password"`
}

// checkRepoResponse reports whether a repository already exists at this
// destination and, if so, whether the given password unlocks it.
type checkRepoResponse struct {
	// Status is one of "no_repo", "ok", "wrong_password", "unknown".
	Status  string `json:"status"`
	Message string `json:"message"`
}

// CheckRepo handles POST /api/v1/destinations/{id}/check-repo. It is a
// read-only probe — unlike Import, it never persists anything (no stored
// password, no snapshot records) — used by the policy creation form to warn
// about a wrong manually-entered repository password before the policy is
// created, instead of only failing at the first scheduled backup.
func (h *DestinationHandler) CheckRepo(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	var req checkRepoRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.AgentID == "" {
		ErrBadRequest(w, "agent_id is required")
		return
	}
	if req.RepoPassword == "" {
		ErrBadRequest(w, "repo_password is required")
		return
	}
	if _, err := uuid.Parse(req.AgentID); err != nil {
		ErrBadRequest(w, "invalid agent_id: must be a valid UUID")
		return
	}

	ctx := r.Context()

	dest, err := h.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get destination for check-repo", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	payload := snapshotsync.NewImportPayload(dest, req.RepoPassword)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		h.logger.Error("failed to marshal check-repo payload", zap.Error(err))
		ErrInternal(w)
		return
	}

	// Same rationale as Import: listing snapshots on a cold remote repository
	// can exceed the server's default 30s write timeout.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Minute)); err != nil {
		h.logger.Debug("check-repo: could not extend write deadline", zap.Error(err))
	}
	correlationID := uuid.New().String()
	result, err := h.agentMgr.RequestSnapshotImport(ctx, req.AgentID, correlationID, payloadBytes)
	if err != nil {
		if errors.Is(err, agentmanager.ErrAgentNotConnected) {
			ErrConflict(w, "agent is not connected")
			return
		}
		if errors.Is(err, agentmanager.ErrSnapshotImportTimeout) {
			ErrServiceUnavailable(w, "agent did not respond in time")
			return
		}
		h.logger.Error("check-repo request failed", zap.Error(err))
		ErrInternal(w)
		return
	}

	if result.Err == "" {
		Ok(w, checkRepoResponse{Status: "ok", Message: "A repository already exists here and this password unlocks it."})
		return
	}

	status, msg := classifyRepoCheckError(result.Err)
	Ok(w, checkRepoResponse{Status: status, Message: msg})
}

// resticExitCodeRe extracts the numeric exit code from the agent's error
// string, "restic: <message> (exit status 12)", when no JSON "code" field is
// present. The trailing form is tried first, since restic's message may
// itself mention an exit status; resticAnyExitCodeRe covers the older
// "restic: command failed: exit status 12\n…" format of earlier agents.
var (
	resticExitCodeRe    = regexp.MustCompile(`\(exit status (\d+)\)\s*$`)
	resticAnyExitCodeRe = regexp.MustCompile(`exit status (\d+)`)
)

// classifyRepoCheckError turns a raw restic error string (from
// SnapshotImportResult.Err) into a check-repo status and human message.
// Restic's documented exit codes (see wrapper.go's lockConflictExitCode=11
// for the existing precedent, verified against the embedded restic binary)
// are 10 = repository does not exist and 12 = wrong password. Matching on the
// numeric code rather than restic's human-readable message text is
// deliberate: the code is the stable contract, the wording is not.
func classifyRepoCheckError(raw string) (status string, message string) {
	code := -1
	if i := strings.Index(raw, "{"); i >= 0 {
		var v struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal([]byte(raw[i:]), &v); err == nil && v.Code != 0 {
			code = v.Code
		}
	}
	if code == -1 {
		m := resticExitCodeRe.FindStringSubmatch(raw)
		if m == nil {
			m = resticAnyExitCodeRe.FindStringSubmatch(raw)
		}
		if m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				code = n
			}
		}
	}

	switch code {
	case 10:
		return "no_repo", "No repository found at this destination yet — one will be created on the first backup."
	case 12:
		return "wrong_password", "A repository already exists at this destination, but this password does not unlock it."
	default:
		return "unknown", extractResticMessage(raw)
	}
}

// Delete handles DELETE /api/v1/destinations/{id}. A destination that live
// policies back up to is refused with 409 and those policies, unless the
// request has ?force=true: it is then deleted and detached from them.
func (h *DestinationHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	// A destination that policies back up to is only deleted when the caller
	// says so (?force=true): those policies would otherwise lose it without
	// a word and keep running with fewer copies, or none.
	usage, err := h.usage(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to load destination usage", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	if len(usage.Policies) > 0 && r.URL.Query().Get("force") != "true" {
		names := make([]string, len(usage.Policies))
		for i, p := range usage.Policies {
			names[i] = p.Name
		}
		JSON(w, http.StatusConflict, envelope{"error": destinationInUseError{
			Message: fmt.Sprintf("the destination is used by %d %s (%s): remove it from them first, or delete it with force=true to detach it from them",
				len(names), pluralPolicies(len(names)), strings.Join(names, ", ")),
			Code:     "destination_in_use",
			Policies: usage.Policies,
		}})
		return
	}

	if err := h.repo.Delete(r.Context(), id); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Warn("failed to delete destination", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	if err := h.policyRepo.DeleteDestinationAssociations(r.Context(), id); err != nil {
		h.logger.Warn("failed to clean up policy associations after destination delete", zap.String("id", id.String()), zap.Error(err))
	}

	if h.retentionSched != nil {
		if err := h.retentionSched.RemoveDestination(id); err != nil {
			h.logger.Warn("failed to remove destination from retention scheduler", zap.String("id", id.String()), zap.Error(err))
		}
	}
	if h.checkSched != nil {
		if err := h.checkSched.RemoveDestination(id); err != nil {
			h.logger.Warn("failed to remove destination from check scheduler", zap.String("id", id.String()), zap.Error(err))
		}
	}

	details := map[string]any{}
	if len(usage.Policies) > 0 {
		details["detached_policies"] = usage.Policies
	}
	logAudit(r, h.auditRepo, h.logger, "destination.delete", "destination", id.String(), details)
	NoContent(w)
}

// destinationUsageRef names a policy that backs up to a destination.
type destinationUsageRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// destinationUsageResponse lists the policies that back up to a destination.
type destinationUsageResponse struct {
	Policies []destinationUsageRef `json:"policies"`
}

// destinationInUseError is the error of a delete refused because policies
// still back up to the destination: errorResponse plus those policies.
type destinationInUseError struct {
	Message  string                `json:"message"`
	Code     string                `json:"code"`
	Policies []destinationUsageRef `json:"policies"`
}

func pluralPolicies(n int) string {
	if n == 1 {
		return "policy"
	}
	return "policies"
}

// usage loads the live policies that back up to destination id.
func (h *DestinationHandler) usage(ctx context.Context, id uuid.UUID) (destinationUsageResponse, error) {
	out := destinationUsageResponse{Policies: []destinationUsageRef{}}
	policies, err := h.repo.ListPoliciesByDestination(ctx, id)
	if err != nil {
		return out, err
	}
	for _, p := range policies {
		out.Policies = append(out.Policies, destinationUsageRef{ID: p.ID.String(), Name: p.Name})
	}
	return out, nil
}

// Usage handles GET /api/v1/destinations/{id}/usage (admin only). The delete
// dialog shows it: deleting a destination in use detaches it from these
// policies, so the dialog asks for an explicit confirmation first.
func (h *DestinationHandler) Usage(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	if _, err := h.repo.GetByID(r.Context(), id); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return
		}
		h.logger.Error("failed to get destination for usage", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	usage, err := h.usage(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to load destination usage", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	Ok(w, usage)
}

// TriggerRetention handles POST /api/v1/destinations/{id}/trigger-retention
// (admin only). Manually runs a destination's retention sweep immediately,
// bypassing its cron schedule — mirrors PolicyHandler.Trigger.
func (h *DestinationHandler) TriggerRetention(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	if h.retentionSched == nil {
		ErrServiceUnavailable(w, "retention scheduler is not available")
		return
	}

	job, err := h.retentionSched.TriggerNow(r.Context(), id)
	if err != nil {
		h.logger.Warn("failed to trigger retention",
			zap.String("destination_id", id.String()),
			zap.Error(err),
		)
		ErrConflict(w, err.Error())
		return
	}

	logAudit(r, h.auditRepo, h.logger, "destination.trigger_retention", "destination", id.String(), map[string]any{"job_id": job.ID.String()})
	Ok(w, map[string]string{"job_id": job.ID.String()})
}

// TriggerCheck handles POST /api/v1/destinations/{id}/trigger-check (admin
// only). Manually runs a destination's integrity check immediately, bypassing
// its cron schedule and enabled flag — mirrors TriggerRetention.
func (h *DestinationHandler) TriggerCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	if h.checkSched == nil {
		ErrServiceUnavailable(w, "check scheduler is not available")
		return
	}

	job, err := h.checkSched.TriggerNow(r.Context(), id)
	if err != nil {
		h.logger.Warn("failed to trigger check",
			zap.String("destination_id", id.String()),
			zap.Error(err),
		)
		ErrConflict(w, err.Error())
		return
	}

	logAudit(r, h.auditRepo, h.logger, "destination.trigger_check", "destination", id.String(), map[string]any{"job_id": job.ID.String()})
	Ok(w, map[string]string{"job_id": job.ID.String()})
}

// syncDestinationResponse reports what a snapshot sync changed. Found is what
// the repository holds; Imported were newly recorded; Removed were records of
// snapshots no longer in the repository; Failed could not be recorded.
type syncDestinationResponse struct {
	Found    int   `json:"found"`
	Imported int   `json:"imported"`
	Removed  int64 `json:"removed"`
	Failed   int   `json:"failed"`
}

// Sync handles POST /api/v1/destinations/{id}/sync (admin only). It lists the
// destination's repository through a connected agent and makes the snapshot
// records match it, so snapshots pruned or added outside arkeep show up
// without waiting for the next backup (issue #288).
func (h *DestinationHandler) Sync(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}

	// Same rationale as Import: listing snapshots on a cold remote repository
	// can exceed the server's default 30s write timeout.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Minute)); err != nil {
		h.logger.Debug("sync: could not extend write deadline", zap.Error(err))
	}

	res, err := h.snapshotSync.SyncDestination(r.Context(), id)
	var listingErr *snapshotsync.ListingError
	switch {
	case err == nil:
	case errors.Is(err, repositories.ErrNotFound):
		ErrNotFound(w)
		return
	case errors.Is(err, snapshotsync.ErrNoAgentAvailable):
		ErrConflict(w, "no agent that can reach this destination is connected")
		return
	case errors.Is(err, snapshotsync.ErrDestinationBusy):
		ErrConflict(w, "a backup, retention sweep or integrity check is running on this destination — try again when it finishes")
		return
	case errors.Is(err, snapshotsync.ErrNoRepoPassword):
		ErrConflict(w, "the repository password of this destination is unknown — import its snapshots once to store it")
		return
	case errors.Is(err, agentmanager.ErrSnapshotImportTimeout):
		ErrServiceUnavailable(w, "agent did not respond in time")
		return
	case errors.As(err, &listingErr):
		ErrServiceUnavailable(w, extractResticMessage(listingErr.Message))
		return
	default:
		h.logger.Error("snapshot sync failed", zap.String("destination_id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	logAudit(r, h.auditRepo, h.logger, "destination.sync", "destination", id.String(), map[string]any{
		"found":    res.Found,
		"imported": res.Imported,
		"removed":  res.Removed,
		"failed":   res.Failed,
	})
	Ok(w, syncDestinationResponse{
		Found:    res.Found,
		Imported: res.Imported,
		Removed:  res.Removed,
		Failed:   res.Failed,
	})
}

// extractResticMessage parses a restic error string and returns only the
// human-readable message. Current agents already send it readable
// ("restic: <message> (exit status 12)"); earlier ones sent restic's JSON:
//
//	restic: command failed: exit status 12 {"message_type":"exit_error","code":12,"message":"Fatal: ..."}
//
// If a JSON object with a "message" field is found, that value is returned.
// Otherwise the original string is returned unchanged.
func extractResticMessage(s string) string {
	if i := strings.Index(s, "{"); i >= 0 {
		var v struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(s[i:]), &v); err == nil && v.Message != "" {
			return v.Message
		}
	}
	return s
}
