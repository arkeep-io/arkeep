package api

import (
	"fmt"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// validateStaleAfterHours checks a staleness alert setting: db.StaleAuto,
// db.StaleOff or a number of hours up to db.StaleMaxHours.
func validateStaleAfterHours(v int) error {
	if v == db.StaleAuto || (v >= db.StaleOff && v <= db.StaleMaxHours) {
		return nil
	}
	return fmt.Errorf("must be %d (automatic), %d (off) or between 1 and %d hours", db.StaleAuto, db.StaleOff, db.StaleMaxHours)
}

// hours returns d in whole hours, as staleness limits are configured.
func hours(d time.Duration) int {
	return int(d.Round(time.Hour) / time.Hour)
}

// formatTimeOrEmpty formats t as RFC 3339 in UTC, "" when it is nil, as the
// destination responses render their optional times.
func formatTimeOrEmpty(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// staleWatch is what a staleness alert counts against. When an update changes
// it, the count restarts (StaleWatchedFrom): the time the subject was disabled,
// or ran on another schedule, must not raise an alert.
type staleWatch struct {
	active     bool // the subject is scheduled at all
	schedule   string
	afterHours int
}

func policyStaleWatch(p *db.Policy) staleWatch {
	return staleWatch{p.Enabled, p.Schedule, p.StaleAfterHours}
}

func destinationStaleWatches(d *db.Destination) (retention, check staleWatch) {
	return staleWatch{d.Enabled && d.RetentionEnabled && !d.AppendOnly, d.RetentionSchedule, d.RetentionStaleAfterHours},
		staleWatch{d.Enabled && d.CheckEnabled, d.CheckSchedule, d.CheckStaleAfterHours}
}
