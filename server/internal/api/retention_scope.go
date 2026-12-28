package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destutil"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// Retention scope of a destination (issue #559): whether its sweeps forget
// only the snapshots of the attached policies, or every snapshot of the
// repository. Widening it changes what Arkeep may delete, so it has its own
// endpoint, separate from PATCH: a preview of what the repository-wide pass
// would remove, and a switch that needs the destination's name typed back.

// forgetPreviewPayload is the JSON payload of a JOB_TYPE_FORGET_PREVIEW
// request. Must match agent/internal/connection's identical type
// field-for-field (pinned by shared/testdata/contract/forget_preview.json).
type forgetPreviewPayload struct {
	Type         string                    `json:"type"`
	RepoURL      string                    `json:"repo_url"`
	RepoPassword string                    `json:"repo_password"`
	Env          map[string]string         `json:"env"`
	Retention    retentionKeepPayload      `json:"retention"`
	Repository   retention.RepositorySweep `json:"repository"`
}

// retentionKeepPayload is a destination's keep-* values, as the retention
// sweep payload carries them.
type retentionKeepPayload struct {
	Last    int `json:"last"`
	Hourly  int `json:"hourly"`
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
	Yearly  int `json:"yearly"`
}

// retentionScopeRequest is the body of the preview and of the switch.
// Confirm is the destination's name, required to switch to the repository
// scope; the preview ignores it.
type retentionScopeRequest struct {
	Scope   string   `json:"scope"`
	GroupBy string   `json:"group_by"`
	Hosts   []string `json:"hosts"`
	Tags    []string `json:"tags"`
	Confirm string   `json:"confirm"`
}

func (req retentionScopeRequest) sweep() retention.RepositorySweep {
	return retention.RepositorySweep{GroupBy: req.GroupBy, Hosts: req.Hosts, Tags: req.Tags}
}

// retentionPreviewSnapshot is one snapshot the repository-wide pass would
// remove. PolicySnapshot is set when an Arkeep policy made it (it carries a
// "policy:" tag) rather than it being imported or foreign.
type retentionPreviewSnapshot struct {
	ID             string   `json:"id"`
	Time           string   `json:"time"`
	Hostname       string   `json:"hostname"`
	Paths          []string `json:"paths"`
	Tags           []string `json:"tags"`
	PolicySnapshot bool     `json:"policy_snapshot"`
}

// retentionPreviewGroup is one group restic applied the keep rules to.
type retentionPreviewGroup struct {
	Host              string                     `json:"host"`
	Paths             []string                   `json:"paths"`
	Tags              []string                   `json:"tags"`
	KeepCount         int64                      `json:"keep_count"`
	RemoveCount       int64                      `json:"remove_count"`
	RemovePolicyCount int64                      `json:"remove_policy_count"`
	Remove            []retentionPreviewSnapshot `json:"remove"`
}

// retentionPreviewResponse is what the repository-wide pass would do now with
// the requested settings and the destination's keep rules. The counts are
// complete; Truncated says the agent listed only part of the snapshots to
// remove.
type retentionPreviewResponse struct {
	GroupBy           string                  `json:"group_by"`
	Hosts             []string                `json:"hosts"`
	Tags              []string                `json:"tags"`
	KeepCount         int64                   `json:"keep_count"`
	RemoveCount       int64                   `json:"remove_count"`
	RemovePolicyCount int64                   `json:"remove_policy_count"`
	Truncated         bool                    `json:"truncated"`
	Groups            []retentionPreviewGroup `json:"groups"`
}

func newRetentionPreviewResponse(sweep retention.RepositorySweep, result agentmanager.ForgetPreviewResult) retentionPreviewResponse {
	resp := retentionPreviewResponse{
		GroupBy:   sweep.GroupBy,
		Hosts:     nonNil(sweep.Hosts),
		Tags:      nonNil(sweep.Tags),
		Truncated: result.Truncated,
		Groups:    make([]retentionPreviewGroup, 0, len(result.Groups)),
	}
	for _, g := range result.Groups {
		group := retentionPreviewGroup{
			Host:              g.Host,
			Paths:             nonNil(g.Paths),
			Tags:              nonNil(g.Tags),
			KeepCount:         g.KeepCount,
			RemoveCount:       g.RemoveCount,
			RemovePolicyCount: g.RemovePolicyCount,
			Remove:            make([]retentionPreviewSnapshot, 0, len(g.Remove)),
		}
		for _, s := range g.Remove {
			group.Remove = append(group.Remove, previewSnapshot(s))
		}
		resp.KeepCount += g.KeepCount
		resp.RemoveCount += g.RemoveCount
		resp.RemovePolicyCount += g.RemovePolicyCount
		resp.Groups = append(resp.Groups, group)
	}
	return resp
}

func previewSnapshot(s *proto.ImportedSnapshotInfo) retentionPreviewSnapshot {
	return retentionPreviewSnapshot{
		ID:             s.ResticSnapshotId,
		Time:           s.SnapshotTime,
		Hostname:       s.Hostname,
		Paths:          nonNil(s.Paths),
		Tags:           nonNil(s.Tags),
		PolicySnapshot: retention.PolicySnapshot(s.Tags),
	}
}

func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// loadRetentionDestination loads the destination of a retention scope request
// and checks what both the preview and the switch to the repository scope
// need: retention can run on it, it has keep rules, and its maintenance agent
// runs the repository-wide pass. Writes the error response and returns nil
// when a check fails.
func (h *DestinationHandler) loadRetentionDestination(w http.ResponseWriter, r *http.Request, id uuid.UUID) (*db.Destination, *db.Agent) {
	dest, err := h.repo.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrNotFound(w)
			return nil, nil
		}
		h.logger.Error("failed to get destination for retention scope", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return nil, nil
	}
	if dest.AppendOnly {
		ErrBadRequest(w, "retention cannot run on an append-only destination")
		return nil, nil
	}
	if err := validateRetentionKeep(true, dest.RetentionLast, dest.RetentionHourly, dest.RetentionDaily,
		dest.RetentionWeekly, dest.RetentionMonthly, dest.RetentionYearly); err != nil {
		ErrBadRequest(w, "save the destination's keep rules first: "+err.Error())
		return nil, nil
	}
	if dest.RetentionAgentID == nil {
		ErrBadRequest(w, "assign a maintenance agent to the destination first")
		return nil, nil
	}
	agent, err := h.agentRepo.GetByID(r.Context(), *dest.RetentionAgentID)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			ErrBadRequest(w, "the destination's maintenance agent no longer exists")
			return nil, nil
		}
		h.logger.Error("failed to look up retention agent", zap.String("agent_id", dest.RetentionAgentID.String()), zap.Error(err))
		ErrInternal(w)
		return nil, nil
	}
	if !agent.RepositoryRetentionAvailable {
		ErrConflict(w, "the maintenance agent "+agent.Name+" does not support repository-wide retention: update the agent")
		return nil, nil
	}
	return dest, agent
}

// PreviewRetentionScope handles POST
// /api/v1/destinations/{id}/retention-scope/preview (admin only). It runs
// `restic forget --dry-run --no-lock` on the destination's maintenance agent
// with the requested repository-wide settings and the destination's saved
// keep rules, and returns what would be kept and removed. Nothing is changed.
func (h *DestinationHandler) PreviewRetentionScope(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	var req retentionScopeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	sweep := req.sweep()
	if err := sweep.Validate(); err != nil {
		ErrBadRequest(w, err.Error())
		return
	}
	dest, agent := h.loadRetentionDestination(w, r, id)
	if dest == nil {
		return
	}
	ctx := r.Context()
	policies, err := h.repo.ListPoliciesByDestination(ctx, dest.ID)
	if err != nil {
		h.logger.Error("failed to load policies of destination", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}
	password := destutil.RepoPassword(dest, policies)
	if password == "" {
		ErrBadRequest(w, "the repository password of the destination is unknown")
		return
	}

	// The same repository and credentials as the sweep itself (ADR 0031).
	maintDest := destutil.ForRole(dest, destutil.RoleMaintenance)
	payload := forgetPreviewPayload{
		Type:         dest.Type,
		RepoURL:      destutil.BuildRepoURL(maintDest),
		RepoPassword: password,
		Env:          destutil.BuildEnv(maintDest),
		Retention: retentionKeepPayload{
			Last:    dest.RetentionLast,
			Hourly:  dest.RetentionHourly,
			Daily:   dest.RetentionDaily,
			Weekly:  dest.RetentionWeekly,
			Monthly: dest.RetentionMonthly,
			Yearly:  dest.RetentionYearly,
		},
		Repository: sweep,
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		h.logger.Error("failed to marshal forget preview payload", zap.Error(err))
		ErrInternal(w)
		return
	}

	// Listing every snapshot of a cold remote repository can exceed the
	// server's default write timeout: extend it past the agent wait (5m), as
	// Import does.
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(6 * time.Minute)); err != nil {
		h.logger.Debug("retention preview: could not extend write deadline", zap.Error(err))
	}
	result, err := h.agentMgr.RequestForgetPreview(ctx, agent.ID.String(), uuid.New().String(), payloadBytes)
	if err != nil {
		switch {
		case errors.Is(err, agentmanager.ErrAgentNotConnected):
			ErrConflict(w, "the maintenance agent is not connected")
		case errors.Is(err, agentmanager.ErrForgetPreviewTimeout):
			ErrServiceUnavailable(w, "the maintenance agent did not respond in time")
		default:
			h.logger.Error("forget preview request failed", zap.Error(err))
			ErrInternal(w)
		}
		return
	}
	if result.Err != "" {
		ErrServiceUnavailable(w, extractResticMessage(result.Err))
		return
	}

	resp := newRetentionPreviewResponse(sweep, result)
	logAudit(r, h.auditRepo, h.logger, "destination.retention_scope_preview", "destination", id.String(), map[string]any{
		"name":                dest.Name,
		"group_by":            sweep.GroupBy,
		"hosts":               resp.Hosts,
		"tags":                resp.Tags,
		"keep_count":          resp.KeepCount,
		"remove_count":        resp.RemoveCount,
		"remove_policy_count": resp.RemovePolicyCount,
	})
	Ok(w, resp)
}

// SetRetentionScope handles PUT /api/v1/destinations/{id}/retention-scope
// (admin only). Switching to the repository scope, or changing its settings,
// needs the destination's name in confirm: the GUI asks for it after showing
// the preview. Switching back to the policies scope needs nothing and keeps
// the stored grouping and filters for next time.
func (h *DestinationHandler) SetRetentionScope(w http.ResponseWriter, r *http.Request) {
	id, ok := parseUUID(w, r, "id")
	if !ok {
		return
	}
	var req retentionScopeRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	var dest *db.Destination
	switch req.Scope {
	case retention.ScopePolicies:
		var err error
		dest, err = h.repo.GetByID(r.Context(), id)
		if err != nil {
			if errors.Is(err, repositories.ErrNotFound) {
				ErrNotFound(w)
				return
			}
			h.logger.Error("failed to get destination for retention scope", zap.String("id", id.String()), zap.Error(err))
			ErrInternal(w)
			return
		}
	case retention.ScopeRepository:
		sweep := req.sweep()
		if err := sweep.Validate(); err != nil {
			ErrBadRequest(w, err.Error())
			return
		}
		if dest, _ = h.loadRetentionDestination(w, r, id); dest == nil {
			return
		}
		if req.Confirm != dest.Name {
			ErrBadRequest(w, "type the destination's name in confirm to let retention forget every snapshot of its repository")
			return
		}
		dest.RetentionGroupBy = sweep.GroupBy
		dest.RetentionHosts = destutil.EncodeStringList(sweep.Hosts)
		dest.RetentionTags = destutil.EncodeStringList(sweep.Tags)
	default:
		ErrBadRequest(w, `scope must be "policies" or "repository"`)
		return
	}

	oldScope := dest.RetentionScope
	dest.RetentionScope = req.Scope
	if err := h.repo.Update(r.Context(), dest); err != nil {
		h.logger.Error("failed to update destination retention scope", zap.String("id", id.String()), zap.Error(err))
		ErrInternal(w)
		return
	}

	details := map[string]any{"name": dest.Name, "old_scope": oldScope, "scope": dest.RetentionScope}
	if dest.RetentionScope == retention.ScopeRepository {
		details["group_by"] = dest.RetentionGroupBy
		details["hosts"] = nonNil(req.Hosts)
		details["tags"] = nonNil(req.Tags)
	}
	logAudit(r, h.auditRepo, h.logger, "destination.retention_scope", "destination", id.String(), details)
	Ok(w, h.singleDestinationResponse(r.Context(), dest))
}
