package repositories

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// PolicyMetrics is the state of one live policy as /metrics exposes it.
type PolicyMetrics struct {
	ID   uuid.UUID
	Name string
	// LastSuccess is the policy's most recent succeeded backup, nil if it
	// has none.
	LastSuccess *LastRun
	// LastAddedBytes is what that backup added to its repositories, summed
	// over the snapshots it made (every destination and command source).
	LastAddedBytes int64
	// Snapshots counts the policy's snapshots on all its destinations.
	Snapshots int64
	// Stale reports an open staleness breach (stale_since is set).
	Stale bool
}

// DestinationMetrics is the state of one live destination as /metrics
// exposes it.
type DestinationMetrics struct {
	ID            uuid.UUID
	Name          string
	RepoSizeBytes int64
	// Snapshots counts the snapshots in the destination's repository,
	// imported ones included.
	Snapshots int64
	// LastRetention and LastCheck are the most recent succeeded retention
	// sweep and integrity check, nil if there is none.
	LastRetention  *LastRun
	LastCheck      *LastRun
	RetentionStale bool
	CheckStale     bool
}

// MetricsRepository reads the per-policy and per-destination state that the
// Prometheus collector exposes on every scrape.
type MetricsRepository interface {
	PolicyMetrics(ctx context.Context) ([]PolicyMetrics, error)
	DestinationMetrics(ctx context.Context) ([]DestinationMetrics, error)
}

type gormMetricsRepository struct {
	db   *gorm.DB
	jobs *gormJobRepository
}

// NewMetricsRepository returns a MetricsRepository backed by GORM.
func NewMetricsRepository(gdb *gorm.DB) MetricsRepository {
	return &gormMetricsRepository{db: gdb, jobs: &gormJobRepository{db: gdb}}
}

// countRow is one row of a grouped count or sum.
type countRow struct {
	KeyID uuid.UUID
	N     int64
}

// countBy runs query, which must select key_id and n, into a map.
func countBy(query *gorm.DB) (map[uuid.UUID]int64, error) {
	var rows []countRow
	if err := query.Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]int64, len(rows))
	for _, row := range rows {
		out[row.KeyID] = row.N
	}
	return out, nil
}

// PolicyMetrics returns the state of every live policy, in creation order.
func (r *gormMetricsRepository) PolicyMetrics(ctx context.Context) ([]PolicyMetrics, error) {
	var policies []db.Policy
	if err := r.db.WithContext(ctx).
		Select("id", "name", "stale_since").
		Order("created_at ASC").
		Find(&policies).Error; err != nil {
		return nil, fmt.Errorf("metrics: list policies: %w", err)
	}
	lastRuns, err := r.jobs.LastSucceededBackups(ctx)
	if err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	snapshots, err := countBy(r.db.WithContext(ctx).Model(&db.Snapshot{}).
		Select("policy_id AS key_id, COUNT(*) AS n").
		Where("policy_id IS NOT NULL").
		Group("policy_id"))
	if err != nil {
		return nil, fmt.Errorf("metrics: count snapshots by policy: %w", err)
	}
	jobIDs := make([]uuid.UUID, 0, len(lastRuns))
	for _, run := range lastRuns {
		jobIDs = append(jobIDs, run.JobID)
	}
	added := map[uuid.UUID]int64{}
	if len(jobIDs) > 0 {
		added, err = countBy(r.db.WithContext(ctx).Model(&db.Snapshot{}).
			Select("job_id AS key_id, SUM(size_bytes) AS n").
			Where("job_id IN ?", jobIDs).
			Group("job_id"))
		if err != nil {
			return nil, fmt.Errorf("metrics: sum bytes added by job: %w", err)
		}
	}

	out := make([]PolicyMetrics, 0, len(policies))
	for _, p := range policies {
		m := PolicyMetrics{ID: p.ID, Name: p.Name, Snapshots: snapshots[p.ID], Stale: p.StaleSince != nil}
		if run, ok := lastRuns[p.ID]; ok {
			m.LastSuccess = &run
			m.LastAddedBytes = added[run.JobID]
		}
		out = append(out, m)
	}
	return out, nil
}

// DestinationMetrics returns the state of every live destination, in
// creation order.
func (r *gormMetricsRepository) DestinationMetrics(ctx context.Context) ([]DestinationMetrics, error) {
	var destinations []db.Destination
	if err := r.db.WithContext(ctx).
		Select("id", "name", "repo_size_bytes", "retention_stale_since", "check_stale_since").
		Order("created_at ASC").
		Find(&destinations).Error; err != nil {
		return nil, fmt.Errorf("metrics: list destinations: %w", err)
	}
	retention, err := r.jobs.LastSucceededByDestination(ctx, "retention")
	if err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	check, err := r.jobs.LastSucceededByDestination(ctx, "check")
	if err != nil {
		return nil, fmt.Errorf("metrics: %w", err)
	}
	snapshots, err := countBy(r.db.WithContext(ctx).Model(&db.Snapshot{}).
		Select("destination_id AS key_id, COUNT(*) AS n").
		Group("destination_id"))
	if err != nil {
		return nil, fmt.Errorf("metrics: count snapshots by destination: %w", err)
	}

	out := make([]DestinationMetrics, 0, len(destinations))
	for _, d := range destinations {
		m := DestinationMetrics{
			ID: d.ID, Name: d.Name, RepoSizeBytes: d.RepoSizeBytes, Snapshots: snapshots[d.ID],
			RetentionStale: d.RetentionStaleSince != nil, CheckStale: d.CheckStaleSince != nil,
		}
		if run, ok := retention[d.ID]; ok {
			m.LastRetention = &run
		}
		if run, ok := check[d.ID]; ok {
			m.LastCheck = &run
		}
		out = append(out, m)
	}
	return out, nil
}
