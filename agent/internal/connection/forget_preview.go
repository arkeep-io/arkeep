package connection

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/agent/internal/restic"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// maxPreviewSnapshots caps the snapshots a forget preview lists in its
// report, across all groups. A repository adopted with years of history can
// hold tens of thousands of snapshots to remove; the counts stay complete and
// the report says it was truncated.
const maxPreviewSnapshots = 2000

// forgetPreviewPayload is the JSON body sent by the server inside a
// JOB_TYPE_FORGET_PREVIEW JobAssignment (pinned by
// shared/testdata/contract/forget_preview.json).
type forgetPreviewPayload struct {
	Type         string                    `json:"type"`
	RepoURL      string                    `json:"repo_url"`
	RepoPassword string                    `json:"repo_password"`
	Env          map[string]string         `json:"env"`
	Retention    forgetPreviewKeep         `json:"retention"`
	Repository   retention.RepositorySweep `json:"repository"`
}

// forgetPreviewKeep is the destination's keep-* values.
type forgetPreviewKeep struct {
	Last    int `json:"last"`
	Hourly  int `json:"hourly"`
	Daily   int `json:"daily"`
	Weekly  int `json:"weekly"`
	Monthly int `json:"monthly"`
	Yearly  int `json:"yearly"`
}

func (k forgetPreviewKeep) policy() restic.RetentionPolicy {
	return restic.RetentionPolicy{Last: k.Last, Hourly: k.Hourly, Daily: k.Daily, Weekly: k.Weekly, Monthly: k.Monthly, Yearly: k.Yearly}
}

// handleForgetPreviewRequest runs restic forget --dry-run for the
// repository-wide retention pass the payload describes, and reports what it
// would keep and remove via ReportForgetPreview. Runs in its own goroutine so
// it does not block the job stream loop.
func (m *Manager) handleForgetPreviewRequest(correlationID, agentID string, payload []byte) {
	m.mu.RLock()
	client := m.client
	ctx := m.sessionCtx
	m.mu.RUnlock()

	if client == nil {
		m.logger.Warn("handleForgetPreviewRequest: no active client, cannot respond",
			zap.String("correlation_id", correlationID))
		return
	}

	report := &proto.ForgetPreviewReport{AgentId: agentID, CorrelationId: correlationID}
	if groups, err := m.forgetPreview(ctx, payload); err != nil {
		report.Error = err.Error()
	} else {
		report.Groups, report.Truncated = forgetPreviewGroups(groups, maxPreviewSnapshots)
	}

	if _, err := client.ReportForgetPreview(ctx, report); err != nil {
		m.logger.Warn("handleForgetPreviewRequest: ReportForgetPreview RPC failed",
			zap.String("correlation_id", correlationID),
			zap.Error(err),
		)
	}
}

func (m *Manager) forgetPreview(ctx context.Context, payload []byte) ([]restic.ForgetGroup, error) {
	if m.wrapper == nil {
		return nil, fmt.Errorf("restic is unavailable on this agent")
	}
	var p forgetPreviewPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil, fmt.Errorf("failed to parse forget preview payload: %w", err)
	}
	repoURL := p.RepoURL
	if restic.DestinationType(p.Type) == restic.DestLocal {
		repoURL = m.exec.TranslateLocalPath(repoURL)
	}
	dest := restic.Destination{
		Type:     restic.DestinationType(p.Type),
		RepoURL:  repoURL,
		Password: p.RepoPassword,
		Env:      p.Env,
	}
	return m.wrapper.ForgetPreview(ctx, dest, p.Retention.policy(), p.Repository)
}

// forgetPreviewGroups converts restic's forget groups into the report, with
// each group's snapshots to remove oldest first, and at most limit snapshots
// listed across all groups. truncated is set when some were left out; the
// counts always cover every snapshot.
func forgetPreviewGroups(groups []restic.ForgetGroup, limit int) (out []*proto.ForgetPreviewGroup, truncated bool) {
	listed := 0
	for _, g := range groups {
		remove := append([]restic.SnapshotInfo(nil), g.Remove...)
		sort.SliceStable(remove, func(i, j int) bool { return snapshotTime(remove[i]).Before(snapshotTime(remove[j])) })

		pg := &proto.ForgetPreviewGroup{
			Host:        g.Host,
			Paths:       g.Paths,
			Tags:        g.Tags,
			KeepCount:   int64(len(g.Keep)),
			RemoveCount: int64(len(g.Remove)),
		}
		for _, s := range remove {
			if retention.PolicySnapshot(s.Tags) {
				pg.RemovePolicyCount++
			}
			if listed >= limit {
				truncated = true
				continue
			}
			listed++
			pg.Remove = append(pg.Remove, &proto.ImportedSnapshotInfo{
				ResticSnapshotId: s.ID,
				SnapshotTime:     s.Time,
				Paths:            s.Paths,
				Tags:             s.Tags,
				Hostname:         s.Hostname,
				SizeBytes:        s.Summary.DataAddedPacked,
				FileCount:        s.Summary.TotalFilesProcessed,
			})
		}
		out = append(out, pg)
	}
	return out, truncated
}

// snapshotTime parses a snapshot's RFC 3339 time; an unparsable one sorts
// first.
func snapshotTime(s restic.SnapshotInfo) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s.Time)
	return t
}
