package repositories

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// LastRun is the most recent succeeded job of a policy or destination, as the
// staleness alerts need it.
type LastRun struct {
	JobID     uuid.UUID
	StartedAt *time.Time
	EndedAt   time.Time
}

// lastRunRow is one row of the last-run queries: KeyID is the policy or
// destination the run belongs to.
type lastRunRow struct {
	ID        uuid.UUID
	KeyID     uuid.UUID
	StartedAt *time.Time
	EndedAt   time.Time
}

// lastRuns keeps, of the succeeded jobs selected by base (which must select
// jobs.id, jobs.started_at, jobs.ended_at and the grouping key as key_id),
// the most recent one per key. A window function rather than MAX keeps the
// columns their types on SQLite, which reports an aggregate without one.
func lastRuns(ctx context.Context, gdb *gorm.DB, base *gorm.DB, partition string) (map[uuid.UUID]LastRun, error) {
	ranked := base.Select("jobs.id, " + partition + " AS key_id, jobs.started_at, jobs.ended_at, " +
		"ROW_NUMBER() OVER (PARTITION BY " + partition + " ORDER BY jobs.ended_at DESC, jobs.id DESC) AS rn")

	var rows []lastRunRow
	if err := gdb.WithContext(ctx).
		Table("(?) AS ranked", ranked).
		Select("ranked.id, ranked.key_id, ranked.started_at, ranked.ended_at").
		Where("ranked.rn = 1").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]LastRun, len(rows))
	for _, row := range rows {
		out[row.KeyID] = LastRun{JobID: row.ID, StartedAt: row.StartedAt, EndedAt: row.EndedAt}
	}
	return out, nil
}

// LastSucceededBackups returns each policy's most recent succeeded backup.
// A backup succeeds only when every destination it ran against did.
func (r *gormJobRepository) LastSucceededBackups(ctx context.Context) (map[uuid.UUID]LastRun, error) {
	base := r.db.WithContext(ctx).
		Model(&db.Job{}).
		Where("jobs.type = ? AND jobs.status = ? AND jobs.policy_id IS NOT NULL AND jobs.ended_at IS NOT NULL",
			"backup", "succeeded")
	out, err := lastRuns(ctx, r.db, base, "jobs.policy_id")
	if err != nil {
		return nil, fmt.Errorf("jobs: last succeeded backups: %w", err)
	}
	return out, nil
}

// LastSucceededByDestination returns each destination's most recent
// succeeded job of jobType. Retention and check jobs run against exactly one
// destination, recorded in job_destinations.
func (r *gormJobRepository) LastSucceededByDestination(ctx context.Context, jobType string) (map[uuid.UUID]LastRun, error) {
	base := r.db.WithContext(ctx).
		Model(&db.Job{}).
		Joins("INNER JOIN job_destinations ON job_destinations.job_id = jobs.id").
		Where("jobs.type = ? AND jobs.status = ? AND jobs.ended_at IS NOT NULL", jobType, "succeeded")
	out, err := lastRuns(ctx, r.db, base, "job_destinations.destination_id")
	if err != nil {
		return nil, fmt.Errorf("jobs: last succeeded %s by destination: %w", jobType, err)
	}
	return out, nil
}

// ListForStaleness returns the live policies with a staleness alert or a
// recorded breach: the ones the staleness sweep has to look at.
func (r *gormPolicyRepository) ListForStaleness(ctx context.Context) ([]db.Policy, error) {
	var policies []db.Policy
	if err := r.db.WithContext(ctx).
		Where("stale_after_hours <> ? OR stale_since IS NOT NULL", db.StaleOff).
		Order("created_at ASC").
		Find(&policies).Error; err != nil {
		return nil, fmt.Errorf("policies: list for staleness: %w", err)
	}
	return policies, nil
}

// SetStaleSince records or clears the policy's staleness breach, see
// PolicyRepository.SetStaleSince.
func (r *gormPolicyRepository) SetStaleSince(ctx context.Context, id uuid.UUID, since *time.Time) (bool, error) {
	changed, err := setStaleSince(r.db.WithContext(ctx), "policies", "stale_since", id, since)
	if err != nil {
		return false, fmt.Errorf("policies: set stale since: %w", err)
	}
	return changed, nil
}

// ListForStaleness returns the live destinations with a retention or check
// staleness alert, or a recorded breach of either.
func (r *gormDestinationRepository) ListForStaleness(ctx context.Context) ([]db.Destination, error) {
	var destinations []db.Destination
	if err := r.db.WithContext(ctx).
		Where("retention_stale_after_hours <> ? OR check_stale_after_hours <> ? OR "+
			"retention_stale_since IS NOT NULL OR check_stale_since IS NOT NULL", db.StaleOff, db.StaleOff).
		Order("created_at ASC").
		Find(&destinations).Error; err != nil {
		return nil, fmt.Errorf("destinations: list for staleness: %w", err)
	}
	return destinations, nil
}

// SetStaleSince records or clears the destination's retention or check
// staleness breach, see DestinationRepository.SetStaleSince.
func (r *gormDestinationRepository) SetStaleSince(ctx context.Context, id uuid.UUID, kind string, since *time.Time) (bool, error) {
	var column string
	switch kind {
	case db.StaleKindRetention:
		column = "retention_stale_since"
	case db.StaleKindCheck:
		column = "check_stale_since"
	default:
		return false, fmt.Errorf("destinations: set stale since: unknown kind %q", kind)
	}
	changed, err := setStaleSince(r.db.WithContext(ctx), "destinations", column, id, since)
	if err != nil {
		return false, fmt.Errorf("destinations: set stale since: %w", err)
	}
	return changed, nil
}

// setStaleSince sets column of the live row id of table to since, only where
// it is not set yet (or, to clear it, only where it is), so that concurrent
// sweeps cannot both report the same change. The column is read-only for GORM
// (so that Save on a stale copy never touches it) and written here only, with
// plain SQL that also leaves updated_at alone: a breach is not an edit.
// table and column are constants of this package, never user input.
func setStaleSince(gdb *gorm.DB, table, column string, id uuid.UUID, since *time.Time) (bool, error) {
	var result *gorm.DB
	if since != nil {
		result = gdb.Exec("UPDATE "+table+" SET "+column+" = ? WHERE id = ? AND deleted_at IS NULL AND "+column+" IS NULL",
			since.UTC(), id)
	} else {
		result = gdb.Exec("UPDATE "+table+" SET "+column+" = NULL WHERE id = ? AND "+column+" IS NOT NULL", id)
	}
	if result.Error != nil {
		return false, result.Error
	}
	return result.RowsAffected > 0, nil
}
