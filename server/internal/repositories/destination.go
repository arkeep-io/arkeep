package repositories

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// gormDestinationRepository is the GORM implementation of DestinationRepository.
type gormDestinationRepository struct {
	db *gorm.DB
}

// NewDestinationRepository returns a DestinationRepository backed by the provided *gorm.DB.
func NewDestinationRepository(db *gorm.DB) DestinationRepository {
	return &gormDestinationRepository{db: db}
}

// Create inserts a new destination record into the database.
func (r *gormDestinationRepository) Create(ctx context.Context, destination *db.Destination) error {
	if err := r.db.WithContext(ctx).Create(destination).Error; err != nil {
		return fmt.Errorf("destinations: create: %w", err)
	}
	return nil
}

// GetByID retrieves a destination by its UUID.
// Returns ErrNotFound if no record exists.
func (r *gormDestinationRepository) GetByID(ctx context.Context, id uuid.UUID) (*db.Destination, error) {
	var destination db.Destination
	err := r.db.WithContext(ctx).First(&destination, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("destinations: get by id: %w", err)
	}
	return &destination, nil
}

// GetByIDIncludingDeleted retrieves a destination by its UUID, soft-deleted
// rows included. Used where a deleted destination's non-sensitive fields
// (type, config) are still needed, e.g. restoring a snapshot with
// caller-supplied credentials. Returns ErrNotFound if no record exists.
func (r *gormDestinationRepository) GetByIDIncludingDeleted(ctx context.Context, id uuid.UUID) (*db.Destination, error) {
	var destination db.Destination
	err := r.db.WithContext(ctx).Unscoped().First(&destination, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("destinations: get by id including deleted: %w", err)
	}
	return &destination, nil
}

// Update persists all fields of an existing destination record.
// Credentials are automatically re-encrypted by EncryptedString.Value()
// before being written to the database.
func (r *gormDestinationRepository) Update(ctx context.Context, destination *db.Destination) error {
	result := r.db.WithContext(ctx).Save(destination)
	if result.Error != nil {
		return fmt.Errorf("destinations: update: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateRepoSize updates only the cached restic repository size and its
// timestamp for a destination, without touching other fields (credentials,
// config, etc.). Used to refresh per-destination usage after a backup.
func (r *gormDestinationRepository) UpdateRepoSize(ctx context.Context, id uuid.UUID, sizeBytes int64, at time.Time) error {
	result := r.db.WithContext(ctx).
		Model(&db.Destination{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"repo_size_bytes":      sizeBytes,
			"repo_size_updated_at": at,
		})
	if result.Error != nil {
		return fmt.Errorf("destinations: update repo size: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkRepoInitialized sets repo_initialized_at only if it is not set yet, so
// it keeps the first time the repository was known to exist.
func (r *gormDestinationRepository) MarkRepoInitialized(ctx context.Context, id uuid.UUID, at time.Time) error {
	result := r.db.WithContext(ctx).Exec(
		`UPDATE destinations SET repo_initialized_at = ? WHERE id = ? AND repo_initialized_at IS NULL`, at, id,
	)
	if result.Error != nil {
		return fmt.Errorf("destinations: mark repo initialized: %w", result.Error)
	}
	return nil
}

// ResetRepoInitialized clears repo_initialized_at and what the integrity
// checks read of the old repository, which says nothing about a new one.
// Returns ErrNotFound if the destination does not exist.
func (r *gormDestinationRepository) ResetRepoInitialized(ctx context.Context, id uuid.UUID) error {
	result := r.db.WithContext(ctx).Exec(
		`UPDATE destinations SET repo_initialized_at = NULL, check_rolling_next = 1, last_full_coverage_at = NULL,
		        repo_epoch = repo_epoch + 1
		 WHERE id = ? AND deleted_at IS NULL`, id,
	)
	if result.Error != nil {
		return fmt.Errorf("destinations: reset repo initialized: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete soft-deletes a destination by ID and wipes its stored secrets
// (backup and maintenance credentials, repository password) in the same
// transaction. The row itself is kept so snapshots and job history keep
// resolving the destination's name, type and config, but nothing sensitive
// outlives the deletion: restoring
// a snapshot of a deleted destination requires the caller to supply the
// credentials again.
// Returns ErrNotFound if no live record exists.
func (r *gormDestinationRepository) Delete(ctx context.Context, id uuid.UUID) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&db.Destination{}).
			Where("id = ?", id).
			Updates(map[string]any{
				"credentials":             "",
				"maintenance_credentials": "",
				"repo_password":           "",
			})
		if result.Error != nil {
			return fmt.Errorf("destinations: delete: wipe secrets: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return ErrNotFound
		}
		if err := tx.Delete(&db.Destination{}, "id = ?", id).Error; err != nil {
			return fmt.Errorf("destinations: delete: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	emptyWAL(ctx, r.db)
	return nil
}

// destinationSortColumns are the sortable columns of the destinations list.
var destinationSortColumns = map[string]sortColumn{
	"usage":   {exprs: []string{"repo_size_bytes"}},
	"name":    {exprs: []string{"name"}},
	"created": {exprs: []string{"created_at"}},
	"type":    {exprs: []string{"type"}},
}

// destinationOrderClause maps ListOptions.SortBy to a safe ORDER BY clause (see
// orderClause). Unknown or empty SortBy falls back to the historical default
// (created_at ASC).
func destinationOrderClause(opts ListOptions) string {
	return orderClause(opts, destinationSortColumns, "created_at ASC", "id ASC")
}

// ListFiltered returns a paginated list of destinations matching the given filter.
// If filter.Search is non-empty, only destinations whose name contains the search
// string (case-insensitive) are returned.
func (r *gormDestinationRepository) ListFiltered(ctx context.Context, filter DestinationFilter, opts ListOptions) ([]db.Destination, int64, error) {
	countQ := r.db.WithContext(ctx).Model(&db.Destination{})
	if filter.Search != "" {
		countQ = countQ.Where("name LIKE ?", "%"+filter.Search+"%")
	}
	var total int64
	if err := countQ.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("destinations: list filtered count: %w", err)
	}

	listQ := r.db.WithContext(ctx).
		Limit(opts.Limit).
		Offset(opts.Offset).
		Order(destinationOrderClause(opts))
	if filter.Search != "" {
		listQ = listQ.Where("name LIKE ?", "%"+filter.Search+"%")
	}
	var destinations []db.Destination
	if err := listQ.Find(&destinations).Error; err != nil {
		return nil, 0, fmt.Errorf("destinations: list filtered: %w", err)
	}
	return destinations, total, nil
}

// ListPoliciesByDestination returns every live policy attached to a
// destination via policy_destinations, ordered by attachment time (earliest
// first) — used both by the retention scheduler (to know which restic tags
// to sweep) and by the one-time migration backfill (which treats the
// earliest-attached policy as the source of truth when a destination is
// shared).
func (r *gormDestinationRepository) ListByMaintenanceAgent(ctx context.Context, agentID uuid.UUID) ([]db.Destination, error) {
	var destinations []db.Destination
	if err := r.db.WithContext(ctx).
		Where("retention_agent_id = ?", agentID).
		Order("name ASC").
		Find(&destinations).Error; err != nil {
		return nil, fmt.Errorf("destinations: list by maintenance agent: %w", err)
	}
	return destinations, nil
}

func (r *gormDestinationRepository) ListPoliciesByDestination(ctx context.Context, destinationID uuid.UUID) ([]db.Policy, error) {
	var policies []db.Policy
	err := r.db.WithContext(ctx).
		Table("policies p").
		Select("p.*").
		Joins("INNER JOIN policy_destinations pd ON pd.policy_id = p.id").
		Where("pd.destination_id = ? AND p.deleted_at IS NULL", destinationID).
		Order("pd.created_at ASC").
		Scan(&policies).Error
	if err != nil {
		return nil, fmt.Errorf("destinations: list policies by destination: %w", err)
	}
	return policies, nil
}

// PolicyCountsByDestination returns, for every destination with at least one
// live policy attached, how many such policies there are.
func (r *gormDestinationRepository) PolicyCountsByDestination(ctx context.Context) (map[uuid.UUID]int64, error) {
	var rows []struct {
		DestinationID uuid.UUID
		Count         int64
	}
	err := r.db.WithContext(ctx).
		Table("policy_destinations pd").
		Select("pd.destination_id AS destination_id, COUNT(DISTINCT pd.policy_id) AS count").
		Joins("INNER JOIN policies p ON p.id = pd.policy_id").
		Where("p.deleted_at IS NULL").
		Group("pd.destination_id").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("destinations: policy counts by destination: %w", err)
	}
	counts := make(map[uuid.UUID]int64, len(rows))
	for _, row := range rows {
		counts[row.DestinationID] = row.Count
	}
	return counts, nil
}

// ListWithRetentionSchedule returns every enabled, non-append-only
// destination with retention enabled and a configured retention schedule —
// the set the retention scheduler registers a gocron job for on Start.
func (r *gormDestinationRepository) ListWithRetentionSchedule(ctx context.Context) ([]db.Destination, error) {
	var destinations []db.Destination
	err := r.db.WithContext(ctx).
		Where("enabled = ? AND retention_enabled = ? AND append_only = ? AND retention_schedule != ''", true, true, false).
		Find(&destinations).Error
	if err != nil {
		return nil, fmt.Errorf("destinations: list with retention schedule: %w", err)
	}
	return destinations, nil
}

// ListWithCheckSchedule returns every enabled destination with integrity
// checks enabled and a configured schedule — the set the check scheduler
// registers a gocron job for on Start. Append-only destinations are included:
// restic check only reads the repository.
func (r *gormDestinationRepository) ListWithCheckSchedule(ctx context.Context) ([]db.Destination, error) {
	var destinations []db.Destination
	err := r.db.WithContext(ctx).
		Where("enabled = ? AND check_enabled = ? AND check_schedule != ''", true, true).
		Find(&destinations).Error
	if err != nil {
		return nil, fmt.Errorf("destinations: list with check schedule: %w", err)
	}
	return destinations, nil
}

// UpdateLastCheck records the outcome of a destination's most recent
// integrity check job. A missing (e.g. deleted) destination is not an error:
// there is nothing left to record the outcome on.
func (r *gormDestinationRepository) UpdateLastCheck(ctx context.Context, destinationID, jobID uuid.UUID, status string, at time.Time) error {
	err := r.db.WithContext(ctx).
		Model(&db.Destination{}).
		Where("id = ?", destinationID).
		Updates(map[string]interface{}{
			"last_check_at":     at,
			"last_check_status": status,
			"last_check_job_id": jobID,
		}).Error
	if err != nil {
		return fmt.Errorf("destinations: update last check: %w", err)
	}
	return nil
}

// RecordCheckCoverage records the pack data a successful integrity check
// read (see the interface). The rolling advance is a single conditional
// UPDATE, so it never races a settings change or a second outcome report.
// Raw SQL, since last_full_coverage_at is read-only for GORM.
func (r *gormDestinationRepository) RecordCheckCoverage(ctx context.Context, destinationID uuid.UUID, repoEpoch, part, parts int, at time.Time) error {
	var err error
	switch {
	case parts == 0:
		err = r.db.WithContext(ctx).Exec(
			`UPDATE destinations SET last_full_coverage_at = ? WHERE id = ? AND repo_epoch = ?`, at, destinationID, repoEpoch,
		).Error
	case part < 1 || part > parts:
		return fmt.Errorf("destinations: record check coverage: part %d of %d out of range", part, parts)
	case part == parts:
		// The last part completes the cycle.
		err = r.db.WithContext(ctx).Exec(
			`UPDATE destinations SET check_rolling_next = 1, last_full_coverage_at = ?
			 WHERE id = ? AND repo_epoch = ? AND check_mode = 'rolling' AND check_rolling_parts = ? AND check_rolling_next = ?`,
			at, destinationID, repoEpoch, parts, part,
		).Error
	default:
		err = r.db.WithContext(ctx).Exec(
			`UPDATE destinations SET check_rolling_next = ?
			 WHERE id = ? AND repo_epoch = ? AND check_mode = 'rolling' AND check_rolling_parts = ? AND check_rolling_next = ?`,
			part+1, destinationID, repoEpoch, parts, part,
		).Error
	}
	if err != nil {
		return fmt.Errorf("destinations: record check coverage: %w", err)
	}
	return nil
}

// lockHolderActive matches a destination_locks row whose job can still release
// it: pending, waiting or running. The hold of a job that finished, was
// cancelled or was interrupted without its release reaching the lock is stale
// (issue #290): it is ignored, and cleared by the next claim on the destination.
//
// A waiting job counts as active: the queue dispatcher claims a queued job's
// destinations just before moving it back to pending (issue #285), and a hold
// caught between the two must not be taken over. Should the move never happen,
// the job still re-claims its own hold on the next drain (TryAcquireBusyAll is
// idempotent for the holder), and the queue timeout ends it otherwise.
const lockHolderActive = `EXISTS (SELECT 1 FROM jobs WHERE jobs.id = destination_locks.job_id AND jobs.status IN ('pending', 'waiting', 'running'))`

// TryAcquireBusyAll claims every destination in destinationIDs for jobID in
// mode (db.LockShared or db.LockExclusive), or none of them: a job that needs
// several destinations must never hold some while waiting for the rest,
// otherwise two jobs each holding what the other needs would wait forever
// (issue #285). A shared claim only conflicts with an exclusive hold, an
// exclusive claim with any hold (issue #319). A false, nil-error return means
// at least one destination is held in a conflicting mode and nothing was
// claimed. Idempotent for the holder, so a dispatch retried for the same job —
// DispatchPending re-sending to an agent that just reconnected — never mistakes
// its own hold for contention.
//
// A shared claim takes a destination whose repository is not known to exist
// yet (repo_initialized_at unset) exclusively: every backup of a new
// repository runs `restic init` first, and two inits of one repository at the
// same time damage it for good, whichever agents run them. The first backups
// of a new destination therefore run one at a time until one of them has
// proved the repository exists, and side by side from then on.
func (r *gormDestinationRepository) TryAcquireBusyAll(ctx context.Context, destinationIDs []uuid.UUID, jobID uuid.UUID, mode string) (bool, error) {
	if len(destinationIDs) == 0 {
		return true, nil
	}
	ids := slices.Clone(destinationIDs)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	ids = slices.Compact(ids)

	errBusy := errors.New("destination busy")
	now := time.Now().UTC()
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the destination rows, in ID order, so concurrent claims on the
		// same destinations take turns (PostgreSQL; SQLite has a single
		// connection and serialises them anyway).
		var locked []uuid.UUID
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Model(&db.Destination{}).
			Where("id IN ?", ids).
			Order("id").
			Pluck("id", &locked).Error; err != nil {
			return err
		}
		if err := tx.Where("destination_id IN ? AND NOT "+lockHolderActive, ids).
			Delete(&db.DestinationLock{}).Error; err != nil {
			return err
		}

		// A destination in maintenance cannot be claimed at all (ADR 0026):
		// the job waits in the queue until the maintenance ends.
		var inMaintenance int64
		if err := tx.Model(&db.Destination{}).
			Where("id IN ? AND "+maintenanceActive, ids).
			Limit(1).Count(&inMaintenance).Error; err != nil {
			return err
		}
		if inMaintenance > 0 {
			return errBusy
		}

		// exclusive are the destinations claimed alone: all of them for an
		// exclusive claim, the ones whose repository may not exist yet for a
		// shared one (see above).
		exclusive := ids
		if mode == db.LockShared {
			exclusive = nil
			if err := tx.Model(&db.Destination{}).
				Where("id IN ? AND repo_initialized_at IS NULL", ids).
				Pluck("id", &exclusive).Error; err != nil {
				return err
			}
		}

		// An exclusive claim conflicts with any other hold, a shared one only
		// with an exclusive hold.
		conflicts := tx.Model(&db.DestinationLock{}).Where("destination_id IN ? AND job_id <> ?", ids, jobID)
		if len(exclusive) < len(ids) {
			conflicts = conflicts.Where("(destination_id IN ? OR mode = ?)", exclusive, db.LockExclusive)
		}
		var n int64
		if err := conflicts.Limit(1).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return errBusy
		}

		locks := make([]db.DestinationLock, 0, len(ids))
		for _, id := range ids {
			m := db.LockShared
			if slices.Contains(exclusive, id) {
				m = db.LockExclusive
			}
			locks = append(locks, db.DestinationLock{DestinationID: id, JobID: jobID, Mode: m, AcquiredAt: now})
		}
		return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&locks).Error
	})
	if errors.Is(err, errBusy) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("destinations: try acquire busy all: %w", err)
	}
	return true, nil
}

// maintenanceActive is true for a destination in maintenance (ADR 0026): one
// put in maintenance by an admin, or by a repair job that is still pending or
// running. A maintenance a repair started ends with that job, however the job
// ends, without anything having to clear it.
const maintenanceActive = `destinations.maintenance_since IS NOT NULL AND (destinations.maintenance_job_id IS NULL OR EXISTS (SELECT 1 FROM jobs WHERE jobs.id = destinations.maintenance_job_id AND jobs.status IN ('pending', 'waiting', 'running')))`

// repairActive is true when a repair job against the destination is pending
// or running. It reads job_destinations, which a repair job has one row in.
const repairActive = `EXISTS (SELECT 1 FROM jobs INNER JOIN job_destinations ON job_destinations.job_id = jobs.id WHERE job_destinations.destination_id = destinations.id AND jobs.type = 'repair' AND jobs.status IN ('pending', 'waiting', 'running') AND jobs.id <> ?)`

// lockDestinationRow locks one destination row for the rest of tx
// (PostgreSQL; SQLite serialises transactions anyway), so maintenance changes
// and claims on it take turns. It returns ErrNotFound for a missing or
// deleted destination.
func lockDestinationRow(tx *gorm.DB, id uuid.UUID) error {
	var found []uuid.UUID
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Model(&db.Destination{}).
		Where("id = ?", id).
		Pluck("id", &found).Error; err != nil {
		return err
	}
	if len(found) == 0 {
		return ErrNotFound
	}
	return nil
}

// StartMaintenance puts the destination in maintenance at an admin's
// request, for as long as it takes an admin to end it. A maintenance a
// repair started becomes an indefinite one, keeping its start time. Starting
// a maintenance that is already the admin's kind changes nothing.
func (r *gormDestinationRepository) StartMaintenance(ctx context.Context, id uuid.UUID, by string) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockDestinationRow(tx, id); err != nil {
			return err
		}
		var active int64
		if err := tx.Model(&db.Destination{}).Where("id = ? AND "+maintenanceActive, id).Count(&active).Error; err != nil {
			return err
		}
		// The maintenance columns are read-only for GORM: written here only.
		if active > 0 {
			return tx.Exec(`UPDATE destinations SET maintenance_job_id = NULL WHERE id = ?`, id).Error
		}
		return tx.Exec(`UPDATE destinations SET maintenance_since = ?, maintenance_by = ?, maintenance_job_id = NULL WHERE id = ?`,
			time.Now().UTC(), by, id).Error
	})
	if errors.Is(err, ErrNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("destinations: start maintenance: %w", err)
	}
	return nil
}

// EndMaintenance takes the destination out of maintenance. Refused with
// ErrRepairInProgress while a repair of it is pending or running: the queue
// would otherwise start jobs against the repository being repaired.
func (r *gormDestinationRepository) EndMaintenance(ctx context.Context, id uuid.UUID) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockDestinationRow(tx, id); err != nil {
			return err
		}
		var repairing int64
		if err := tx.Model(&db.Destination{}).Where("id = ? AND "+repairActive, id, uuid.Nil).Count(&repairing).Error; err != nil {
			return err
		}
		if repairing > 0 {
			return ErrRepairInProgress
		}
		return tx.Exec(`UPDATE destinations SET `+clearMaintenanceColumns+` WHERE id = ?`, id).Error
	})
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRepairInProgress) {
		return err
	}
	if err != nil {
		return fmt.Errorf("destinations: end maintenance: %w", err)
	}
	return nil
}

// clearMaintenanceColumns is the SET clause that ends a maintenance.
const clearMaintenanceColumns = `maintenance_since = NULL, maintenance_by = '', maintenance_job_id = NULL`

// ClaimForRepair admits repair job jobID on the destination (ADR 0026). The
// job record must exist already, so that a maintenance this call starts is
// active from the moment it is committed. A repair is refused, not queued:
// with ErrDestinationBusy while another job holds the destination, and with
// ErrRepairInProgress while another repair of it is pending or running. On a
// destination that is not in maintenance, the repair puts it in maintenance
// for its own duration, and auto is true.
func (r *gormDestinationRepository) ClaimForRepair(ctx context.Context, destinationID, jobID uuid.UUID, by string) (auto bool, err error) {
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockDestinationRow(tx, destinationID); err != nil {
			return err
		}
		if err := tx.Where("destination_id = ? AND NOT "+lockHolderActive, destinationID).
			Delete(&db.DestinationLock{}).Error; err != nil {
			return err
		}
		var held int64
		if err := tx.Model(&db.DestinationLock{}).Where("destination_id = ?", destinationID).Count(&held).Error; err != nil {
			return err
		}
		if held > 0 {
			return ErrDestinationBusy
		}
		var repairing int64
		if err := tx.Model(&db.Destination{}).Where("id = ? AND "+repairActive, destinationID, jobID).Count(&repairing).Error; err != nil {
			return err
		}
		if repairing > 0 {
			return ErrRepairInProgress
		}
		var active int64
		if err := tx.Model(&db.Destination{}).Where("id = ? AND "+maintenanceActive, destinationID).Count(&active).Error; err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		auto = true
		return tx.Exec(`UPDATE destinations SET maintenance_since = ?, maintenance_by = ?, maintenance_job_id = ? WHERE id = ?`,
			time.Now().UTC(), by, jobID, destinationID).Error
	})
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrDestinationBusy), errors.Is(err, ErrRepairInProgress):
		return false, err
	case err != nil:
		return false, fmt.Errorf("destinations: claim for repair: %w", err)
	}
	return auto, nil
}

// ClearEndedMaintenance clears the maintenance of every destination whose
// maintenance was started by a repair that has ended. The admission rule
// already ignores such a maintenance (maintenanceActive): this only keeps the
// columns, and what the API shows, in line with it.
func (r *gormDestinationRepository) ClearEndedMaintenance(ctx context.Context) (int64, error) {
	result := r.db.WithContext(ctx).Exec(
		`UPDATE destinations SET ` + clearMaintenanceColumns + ` WHERE maintenance_job_id IS NOT NULL AND NOT (` + maintenanceActive + `)`)
	if result.Error != nil {
		return 0, fmt.Errorf("destinations: clear ended maintenance: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// ReleaseBusy releases jobID's hold on the destination. Releasing a hold the
// job does not have is a no-op, so a stale or duplicate release can never free
// another job's hold.
func (r *gormDestinationRepository) ReleaseBusy(ctx context.Context, destinationID, jobID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Where("destination_id = ? AND job_id = ?", destinationID, jobID).
		Delete(&db.DestinationLock{}).Error; err != nil {
		return fmt.Errorf("destinations: release busy: %w", err)
	}
	return nil
}

// ReleaseBusyForJobs releases every hold of a set of jobs, so a job that ends
// without reporting each destination can never leave one locked.
func (r *gormDestinationRepository) ReleaseBusyForJobs(ctx context.Context, jobIDs []uuid.UUID) error {
	if len(jobIDs) == 0 {
		return nil
	}
	if err := r.db.WithContext(ctx).
		Where("job_id IN ?", jobIDs).
		Delete(&db.DestinationLock{}).Error; err != nil {
		return fmt.Errorf("destinations: release busy for jobs: %w", err)
	}
	return nil
}

// ReleaseStaleBusy clears every hold of an inactive job (see lockHolderActive).
// Called once at server startup, after jobs left running by the previous
// process have been marked interrupted, so the busy state the GUI shows reflects
// only operations actually in flight. Returns the number of holds released.
func (r *gormDestinationRepository) ReleaseStaleBusy(ctx context.Context) (int64, error) {
	result := r.db.WithContext(ctx).
		Where("NOT " + lockHolderActive).
		Delete(&db.DestinationLock{})
	if result.Error != nil {
		return 0, fmt.Errorf("destinations: release stale busy: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// ListLocks returns the holds of active jobs on the given destinations, oldest
// first.
func (r *gormDestinationRepository) ListLocks(ctx context.Context, destinationIDs []uuid.UUID) ([]db.DestinationLock, error) {
	if len(destinationIDs) == 0 {
		return nil, nil
	}
	var locks []db.DestinationLock
	if err := r.db.WithContext(ctx).
		Where("destination_id IN ? AND "+lockHolderActive, destinationIDs).
		Order("acquired_at ASC, job_id ASC").
		Find(&locks).Error; err != nil {
		return nil, fmt.Errorf("destinations: list locks: %w", err)
	}
	return locks, nil
}

// List returns a paginated list of destinations and the total count.
func (r *gormDestinationRepository) List(ctx context.Context, opts ListOptions) ([]db.Destination, int64, error) {
	var destinations []db.Destination
	var total int64

	if err := r.db.WithContext(ctx).Model(&db.Destination{}).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("destinations: list count: %w", err)
	}

	if err := r.db.WithContext(ctx).
		Limit(opts.Limit).
		Offset(opts.Offset).
		Order(destinationOrderClause(opts)).
		Find(&destinations).Error; err != nil {
		return nil, 0, fmt.Errorf("destinations: list: %w", err)
	}

	return destinations, total, nil
}

// emptyWAL erases the secrets just wiped from the write-ahead log too. A
// failure does not undo the deletion: db.CleanWAL tries again within minutes.
func emptyWAL(ctx context.Context, gdb *gorm.DB) {
	_ = db.EmptyWAL(context.WithoutCancel(ctx), gdb)
}
