package notification

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// Staleness event types (see internal/staleness). Each breach is notified
// once, and its end once.
const (
	// EventPolicyStale: a policy has had no successful backup for longer
	// than its staleness limit.
	EventPolicyStale = "policy_stale"
	// EventPolicyStaleResolved: a policy reported by EventPolicyStale is
	// within its limit again.
	EventPolicyStaleResolved = "policy_stale_resolved"
	// EventDestinationMaintenanceStale: a destination's retention sweep or
	// integrity check (payload "operation") has not succeeded for longer
	// than its staleness limit.
	EventDestinationMaintenanceStale = "destination_maintenance_stale"
	// EventDestinationMaintenanceStaleResolved: the end of an
	// EventDestinationMaintenanceStale breach.
	EventDestinationMaintenanceStaleResolved = "destination_maintenance_stale_resolved"
)

// StaleSubject identifies what a staleness notification is about: the
// backups of a policy (Kind db.StaleKindBackup) or the retention sweeps or
// integrity checks of a destination (db.StaleKindRetention,
// db.StaleKindCheck).
type StaleSubject struct {
	Kind string
	// ID and Name are the policy's for backups, the destination's otherwise.
	ID   uuid.UUID
	Name string
	// Limit is the staleness limit that was crossed.
	Limit time.Duration
	// LastSuccessAt is the end of the last successful run, nil when there
	// has never been one.
	LastSuccessAt *time.Time
}

// describe returns the operation, as the title names it, and the subject of
// the body sentence.
func (s StaleSubject) describe() (operation, subject string) {
	name := sanitizeHeader(s.Name)
	switch s.Kind {
	case db.StaleKindRetention:
		return "Retention", fmt.Sprintf("The retention of destination \"%s\"", name)
	case db.StaleKindCheck:
		return "Integrity check", fmt.Sprintf("The integrity check of destination \"%s\"", name)
	default:
		return "Backup", fmt.Sprintf("The backup of policy \"%s\"", name)
	}
}

// eventTypes returns the breach and recovery event types of the subject.
func (s StaleSubject) eventTypes() (stale, resolved string) {
	if s.Kind == db.StaleKindBackup {
		return EventPolicyStale, EventPolicyStaleResolved
	}
	return EventDestinationMaintenanceStale, EventDestinationMaintenanceStaleResolved
}

// limitHours is the limit in whole hours, as it is configured.
func (s StaleSubject) limitHours() int {
	return int(s.Limit.Round(time.Hour) / time.Hour)
}

// lastSuccess renders LastSuccessAt for the body and the payload: RFC 3339,
// or "" when there has been no successful run.
func (s StaleSubject) lastSuccess() string {
	if s.LastSuccessAt == nil {
		return ""
	}
	return s.LastSuccessAt.UTC().Format(time.RFC3339)
}

func (s StaleSubject) payload() map[string]any {
	p := map[string]any{
		"stale_after_hours": s.limitHours(),
		"last_success_at":   s.lastSuccess(),
	}
	name := sanitizeHeader(s.Name)
	if s.Kind == db.StaleKindBackup {
		p["policy_id"] = s.ID.String()
		p["policy_name"] = name
	} else {
		p["destination_id"] = s.ID.String()
		p["destination_name"] = name
		p["operation"] = s.Kind
	}
	return p
}

// NotifyStale reports that the subject has had no successful run for longer
// than its staleness limit.
func (s *NotificationService) NotifyStale(ctx context.Context, subject StaleSubject) error {
	operation, sentence := subject.describe()
	eventType, _ := subject.eventTypes()
	last := "it has never succeeded"
	if at := subject.lastSuccess(); at != "" {
		last = "the last success was at " + at
	}
	return s.notify(ctx, event{
		notifType: eventType,
		title:     fmt.Sprintf("%s overdue: %s", operation, sanitizeHeader(subject.Name)),
		body: fmt.Sprintf("%s has not succeeded for more than %d hours: %s.",
			sentence, subject.limitHours(), last),
		payload: subject.payload(),
	})
}

// NotifyStaleResolved reports that a subject reported by NotifyStale is
// within its staleness limit again.
func (s *NotificationService) NotifyStaleResolved(ctx context.Context, subject StaleSubject) error {
	operation, sentence := subject.describe()
	_, eventType := subject.eventTypes()
	body := fmt.Sprintf("%s is no longer overdue.", sentence)
	if at := subject.lastSuccess(); at != "" {
		body = fmt.Sprintf("%s is no longer overdue: it last succeeded at %s.", sentence, at)
	}
	return s.notify(ctx, event{
		notifType: eventType,
		title:     fmt.Sprintf("%s back on schedule: %s", operation, sanitizeHeader(subject.Name)),
		body:      body,
		payload:   subject.payload(),
	})
}
