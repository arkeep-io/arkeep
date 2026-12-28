package repositories

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// gormPolicyRepository is the GORM implementation of PolicyRepository.
type gormPolicyRepository struct {
	db *gorm.DB
}

// NewPolicyRepository returns a PolicyRepository backed by the provided *gorm.DB.
func NewPolicyRepository(db *gorm.DB) PolicyRepository {
	return &gormPolicyRepository{db: db}
}

// Create inserts a new policy record into the database.
// RepoPassword is automatically encrypted by EncryptedString.Value()
// before being written to the database.
func (r *gormPolicyRepository) Create(ctx context.Context, policy *db.Policy) error {
	if err := r.db.WithContext(ctx).Create(policy).Error; err != nil {
		return fmt.Errorf("policies: create: %w", err)
	}
	return nil
}

// GetByID retrieves a policy by its UUID. Soft-deleted policies are excluded.
// Returns ErrNotFound if no record exists.
func (r *gormPolicyRepository) GetByID(ctx context.Context, id uuid.UUID) (*db.Policy, error) {
	var policy db.Policy
	err := r.db.WithContext(ctx).First(&policy, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("policies: get by id: %w", err)
	}
	return &policy, nil
}

// GetByIDWithDestinations retrieves a policy and its associated PolicyDestination
// records using two separate queries. The destinations are returned as a
// separate slice because GORM cannot auto-resolve UUID-typed foreign keys —
// embedding association fields in the Policy struct causes a startup error.
//
// The caller iterates the destinations slice directly:
//
//	policy, destinations, err := repo.GetByIDWithDestinations(ctx, id)
//	for _, pd := range destinations {
//	    // pd.DestinationID, pd.Priority
//	}
func (r *gormPolicyRepository) GetByIDWithDestinations(ctx context.Context, id uuid.UUID) (*db.Policy, []PolicyDestinationWithName, error) {
	var policy db.Policy
	err := r.db.WithContext(ctx).First(&policy, "id = ?", id).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, fmt.Errorf("policies: get by id with destinations: %w", err)
	}

	destinations, err := r.GetDestinations(ctx, id)
	if err != nil {
		return nil, nil, err
	}

	return &policy, destinations, nil
}

// CreateWithDestinations inserts a policy and its destination associations in
// one transaction: if one association fails, no policy is created.
func (r *gormPolicyRepository) CreateWithDestinations(ctx context.Context, policy *db.Policy, dests []db.PolicyDestination) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(policy).Error; err != nil {
			return fmt.Errorf("policies: create: %w", err)
		}
		return addDestinations(tx, policy.ID, dests)
	})
}

// UpdateWithDestinations persists all fields of a policy and, when dests is
// not nil, replaces its destination associations, in one transaction: if one
// association fails, the policy keeps its previous fields and destinations.
// Returns ErrNotFound if no live record exists.
func (r *gormPolicyRepository) UpdateWithDestinations(ctx context.Context, policy *db.Policy, dests []db.PolicyDestination) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Save(policy)
		if result.Error != nil {
			return fmt.Errorf("policies: update: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return ErrNotFound
		}
		if dests == nil {
			return nil
		}
		if err := tx.Where("policy_id = ?", policy.ID).Delete(&db.PolicyDestination{}).Error; err != nil {
			return fmt.Errorf("policies: remove destinations: %w", err)
		}
		return addDestinations(tx, policy.ID, dests)
	})
}

// addDestinations inserts the destination associations of a policy within tx.
func addDestinations(tx *gorm.DB, policyID uuid.UUID, dests []db.PolicyDestination) error {
	for i := range dests {
		dests[i].PolicyID = policyID
		if err := tx.Create(&dests[i]).Error; err != nil {
			return fmt.Errorf("policies: add destination: %w", err)
		}
	}
	return nil
}

// Update persists all fields of an existing policy record.
func (r *gormPolicyRepository) Update(ctx context.Context, policy *db.Policy) error {
	result := r.db.WithContext(ctx).Save(policy)
	if result.Error != nil {
		return fmt.Errorf("policies: update: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete soft-deletes a policy by setting deleted_at and wipes its stored
// repository password in the same transaction, so no secret outlives the
// deletion. Its policy_destinations rows are kept: the ON DELETE CASCADE only
// fires on a hard delete, and nothing reads the rows of a deleted policy.
// Returns ErrNotFound if no live record exists.
func (r *gormPolicyRepository) Delete(ctx context.Context, id uuid.UUID) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&db.Policy{}).
			Where("id = ?", id).
			Update("repo_password", "")
		if result.Error != nil {
			return fmt.Errorf("policies: delete: wipe secrets: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return ErrNotFound
		}
		if err := tx.Delete(&db.Policy{}, "id = ?", id).Error; err != nil {
			return fmt.Errorf("policies: delete: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	emptyWAL(ctx, r.db)
	return nil
}

// policySortColumns are the sortable columns of the policies list (issue
// #320). "agent" sorts by the agent's name, from the agents table List joins
// for it. Text columns sort case-insensitively.
var policySortColumns = map[string]sortColumn{
	"name":   {exprs: []string{"LOWER(policies.name)"}},
	"agent":  {exprs: []string{"LOWER(agents.name)"}},
	"status": {exprs: []string{"policies.enabled"}},
}

// List returns a paginated list of policies and the total count, ordered by
// opts.SortBy (see policySortColumns), by name when unset or unknown.
// Soft-deleted policies are excluded from results.
func (r *gormPolicyRepository) List(ctx context.Context, opts ListOptions) ([]db.Policy, int64, error) {
	var policies []db.Policy
	var total int64

	if err := r.db.WithContext(ctx).Model(&db.Policy{}).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("policies: list count: %w", err)
	}

	listQ := r.db.WithContext(ctx).
		Limit(opts.Limit).
		Offset(opts.Offset).
		Order(orderClause(opts, policySortColumns, "LOWER(policies.name) ASC", "policies.id ASC"))
	if opts.SortBy == "agent" {
		// LEFT JOIN on the raw table: a policy of a soft-deleted agent is
		// still listed.
		listQ = listQ.Select("policies.*").Joins("LEFT JOIN agents ON agents.id = policies.agent_id")
	}
	if err := listQ.Find(&policies).Error; err != nil {
		return nil, 0, fmt.Errorf("policies: list: %w", err)
	}

	return policies, total, nil
}

// ListByAgent returns all non-deleted policies associated with a given agent.
// Used by the scheduler to load policies for a specific agent.
func (r *gormPolicyRepository) ListByAgent(ctx context.Context, agentID uuid.UUID) ([]db.Policy, error) {
	var policies []db.Policy
	if err := r.db.WithContext(ctx).
		Where("agent_id = ?", agentID).
		Order("created_at ASC").
		Find(&policies).Error; err != nil {
		return nil, fmt.Errorf("policies: list by agent: %w", err)
	}
	return policies, nil
}

// ActivePoliciesCount returns the count of enabled, non-deleted policies.
// Returns 0 on any database error so that a transient failure does not
// break the telemetry ping.
func (r *gormPolicyRepository) ActivePoliciesCount(ctx context.Context) int {
	var count int64
	r.db.WithContext(ctx).
		Model(&db.Policy{}).
		Where("enabled = ? AND deleted_at IS NULL", true).
		Count(&count)
	return int(count)
}

// ListEnabled returns all non-deleted, enabled policies.
// Used by the scheduler at startup to register all active cron jobs.
func (r *gormPolicyRepository) ListEnabled(ctx context.Context) ([]db.Policy, error) {
	var policies []db.Policy
	if err := r.db.WithContext(ctx).
		Where("enabled = ?", true).
		Order("created_at ASC").
		Find(&policies).Error; err != nil {
		return nil, fmt.Errorf("policies: list enabled: %w", err)
	}
	return policies, nil
}

// UpdateNextRunAt updates next_run_at alone: the schedule was (re)registered,
// or a firing passed without a run, so there is no last run to record.
func (r *gormPolicyRepository) UpdateNextRunAt(ctx context.Context, id uuid.UUID, nextRunAt time.Time) error {
	result := r.db.WithContext(ctx).
		Model(&db.Policy{}).
		Where("id = ?", id).
		Update("next_run_at", nextRunAt)
	if result.Error != nil {
		return fmt.Errorf("policies: update next run: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateSchedule updates last_run_at and next_run_at for a policy.
// Called by the scheduler after each job execution to keep schedule
// metadata in sync without updating the full policy record.
func (r *gormPolicyRepository) UpdateSchedule(ctx context.Context, id uuid.UUID, lastRunAt, nextRunAt time.Time) error {
	result := r.db.WithContext(ctx).
		Model(&db.Policy{}).
		Where("id = ?", id).
		Updates(map[string]interface{}{
			"last_run_at": lastRunAt,
			"next_run_at": nextRunAt,
		})
	if result.Error != nil {
		return fmt.Errorf("policies: update schedule: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// -----------------------------------------------------------------------------
// PolicyDestination
// -----------------------------------------------------------------------------

// AddDestination adds a destination to a policy with the given priority.
// Returns an error wrapping the underlying DB error if the insert fails
// (e.g. duplicate policy+destination combination violates a unique constraint).
func (r *gormPolicyRepository) AddDestination(ctx context.Context, pd *db.PolicyDestination) error {
	if err := r.db.WithContext(ctx).Create(pd).Error; err != nil {
		return fmt.Errorf("policies: add destination: %w", err)
	}
	return nil
}

// RemoveDestination removes a destination from a policy.
// Returns ErrNotFound if the association does not exist.
func (r *gormPolicyRepository) RemoveDestination(ctx context.Context, policyID, destinationID uuid.UUID) error {
	result := r.db.WithContext(ctx).
		Where("policy_id = ? AND destination_id = ?", policyID, destinationID).
		Delete(&db.PolicyDestination{})
	if result.Error != nil {
		return fmt.Errorf("policies: remove destination: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteDestinationAssociations removes all policy_destinations rows for a given
// destination. Called when a destination is deleted to prevent orphaned associations.
func (r *gormPolicyRepository) DeleteDestinationAssociations(ctx context.Context, destinationID uuid.UUID) error {
	return r.db.WithContext(ctx).
		Where("destination_id = ?", destinationID).
		Delete(&db.PolicyDestination{}).Error
}

// GetDestinations returns the destination associations of a policy ordered by
// priority. The INNER JOIN does not filter soft-deleted destinations: deleting
// one removes its associations (DeleteDestinationAssociations).
func (r *gormPolicyRepository) GetDestinations(ctx context.Context, policyID uuid.UUID) ([]PolicyDestinationWithName, error) {
	var dests []PolicyDestinationWithName
	err := r.db.WithContext(ctx).
		Table("policy_destinations pd").
		Select("pd.*, d.name AS destination_name, d.enabled AS destination_enabled").
		Joins("INNER JOIN destinations d ON d.id = pd.destination_id").
		Where("pd.policy_id = ?", policyID).
		Order("pd.priority ASC").
		Scan(&dests).Error
	return dests, err
}
