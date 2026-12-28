// Package staleness tells the admins when backups, retention sweeps or
// integrity checks silently stop succeeding.
//
// A failed job is notified when it ends, but a job that never runs ends
// nothing: an agent that stays offline, a scheduler tick skipped because the
// maintenance agent is offline (which only logs a line), a destination that
// stays busy. This service is the server side dead man's switch for those
// cases. Every runInterval it compares, for each policy with a staleness
// limit, the end of its last successful backup with the limit, and does the
// same for the retention sweeps and integrity checks of each destination.
//
// A breach is notified once, when it starts, and its end once, when a
// successful run brings the subject back within its limit. The start of the
// breach is stored (stale_since), so a restart of the server neither repeats
// nor loses it. When the subject stops being watched (policy or destination
// disabled, retention or check turned off, limit turned off), or its limit or
// schedule changes, a recorded breach is cleared without a notification:
// nothing recovered. The count then restarts from that change
// (stale_watched_from), so that turning an alert on, or a policy back on, does
// not report the time before it.
package staleness

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

const (
	// runInterval is how often the sweep runs. Limits are whole hours, so a
	// breach is reported at most this late.
	runInterval = 5 * time.Minute

	// autoSampleRuns is how many consecutive runs of a schedule are looked at
	// to find its longest interval: enough to cover a weekday-only schedule's
	// weekend, or a monthly one's longest month.
	autoSampleRuns = 16
	// autoMinimum is the shortest automatic limit, so that a schedule that
	// fires every few minutes does not alert while one long backup runs.
	autoMinimum = 2 * time.Hour
)

// Limit returns the staleness limit of a subject whose limit setting is
// setting (db.StaleOff, db.StaleAuto or hours) and whose runs are scheduled by
// schedule, or 0 when it has none.
//
// The automatic limit is twice the longest interval between two consecutive
// runs of the schedule from now on, rounded up to the hour and at least
// autoMinimum: one missed run is tolerated (an agent off for a night, a
// backup that ran long), two are not. Using the longest interval keeps a
// weekday-only schedule from alerting every weekend. A schedule that cannot
// be parsed, or never fires, has no automatic limit.
func Limit(setting int, schedule string, location *time.Location, now time.Time) time.Duration {
	switch {
	case setting > 0:
		return time.Duration(setting) * time.Hour
	case setting != db.StaleAuto:
		return 0
	}
	sched, err := cron.ParseStandard(schedule)
	if err != nil {
		return 0
	}
	var longest time.Duration
	prev := sched.Next(now.In(location))
	for i := 0; i < autoSampleRuns && !prev.IsZero(); i++ {
		next := sched.Next(prev)
		if next.IsZero() {
			break
		}
		longest = max(longest, next.Sub(prev))
		prev = next
	}
	if longest == 0 {
		return 0
	}
	limit := (2 * longest).Truncate(time.Hour)
	if limit < 2*longest {
		limit += time.Hour
	}
	return max(limit, autoMinimum)
}

// policyStore is the subset of repositories.PolicyRepository the service needs.
type policyStore interface {
	ListForStaleness(ctx context.Context) ([]db.Policy, error)
	SetStaleSince(ctx context.Context, id uuid.UUID, since *time.Time) (bool, error)
}

// destinationStore is the subset of repositories.DestinationRepository the
// service needs.
type destinationStore interface {
	ListForStaleness(ctx context.Context) ([]db.Destination, error)
	SetStaleSince(ctx context.Context, id uuid.UUID, kind string, since *time.Time) (bool, error)
}

// jobStore is the subset of repositories.JobRepository the service needs.
type jobStore interface {
	LastSucceededBackups(ctx context.Context) (map[uuid.UUID]repositories.LastRun, error)
	LastSucceededByDestination(ctx context.Context, jobType string) (map[uuid.UUID]repositories.LastRun, error)
}

// notifier sends the staleness notifications. Implemented by
// *notification.NotificationService.
type notifier interface {
	NotifyStale(ctx context.Context, subject notification.StaleSubject) error
	NotifyStaleResolved(ctx context.Context, subject notification.StaleSubject) error
}

// Service runs the staleness sweep.
type Service struct {
	policies     policyStore
	destinations destinationStore
	jobs         jobStore
	notif        notifier // may be nil: breaches are then only recorded
	// location is where schedules without a CRON_TZ= prefix are evaluated:
	// the schedulers' own location.
	location *time.Location
	logger   *zap.Logger
}

// NewService returns a staleness Service. Schedules are evaluated in
// time.Local, as the schedulers evaluate them.
func NewService(policies policyStore, destinations destinationStore, jobs jobStore, notif notifier, logger *zap.Logger) *Service {
	return &Service{
		policies:     policies,
		destinations: destinations,
		jobs:         jobs,
		notif:        notif,
		location:     time.Local,
		logger:       logger.Named("staleness"),
	}
}

// Start runs a sweep, then one every runInterval until ctx is cancelled.
// Launch it as a goroutine:
//
//	go svc.Start(ctx)
func (s *Service) Start(ctx context.Context) {
	ticker := time.NewTicker(runInterval)
	defer ticker.Stop()

	s.RunOnce(ctx, time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.RunOnce(ctx, time.Now())
		}
	}
}

// RunOnce checks every watched policy and destination against its limits at
// now, and records and notifies each breach that starts or ends. Safe to call
// directly (e.g. from tests).
func (s *Service) RunOnce(ctx context.Context, now time.Time) {
	s.sweepPolicies(ctx, now)
	s.sweepDestinations(ctx, now)
}

func (s *Service) sweepPolicies(ctx context.Context, now time.Time) {
	policies, err := s.policies.ListForStaleness(ctx)
	if err != nil {
		s.logger.Error("failed to list policies", zap.Error(err))
		return
	}
	if len(policies) == 0 {
		return
	}
	last, err := s.jobs.LastSucceededBackups(ctx)
	if err != nil {
		s.logger.Error("failed to load the last successful backups", zap.Error(err))
		return
	}
	for i := range policies {
		p := &policies[i]
		var limit time.Duration
		if p.Enabled {
			limit = Limit(p.StaleAfterHours, p.Schedule, s.location, now)
		}
		s.check(ctx, now, watch{
			kind:       db.StaleKindBackup,
			id:         p.ID,
			name:       p.Name,
			limit:      limit,
			since:      watchedSince(p.CreatedAt, p.StaleWatchedFrom),
			last:       lastSuccess(last, p.ID),
			staleSince: p.StaleSince,
			set: func(ctx context.Context, since *time.Time) (bool, error) {
				return s.policies.SetStaleSince(ctx, p.ID, since)
			},
		})
	}
}

func (s *Service) sweepDestinations(ctx context.Context, now time.Time) {
	destinations, err := s.destinations.ListForStaleness(ctx)
	if err != nil {
		s.logger.Error("failed to list destinations", zap.Error(err))
		return
	}
	if len(destinations) == 0 {
		return
	}
	lastRetention, err := s.jobs.LastSucceededByDestination(ctx, "retention")
	if err != nil {
		s.logger.Error("failed to load the last successful retention sweeps", zap.Error(err))
		return
	}
	lastCheck, err := s.jobs.LastSucceededByDestination(ctx, "check")
	if err != nil {
		s.logger.Error("failed to load the last successful integrity checks", zap.Error(err))
		return
	}
	for i := range destinations {
		d := &destinations[i]

		// The conditions under which the retention and check schedulers
		// register the destination at all.
		var retentionLimit, checkLimit time.Duration
		if d.Enabled && d.RetentionEnabled && !d.AppendOnly && d.RetentionSchedule != "" {
			retentionLimit = Limit(d.RetentionStaleAfterHours, d.RetentionSchedule, s.location, now)
		}
		if d.Enabled && d.CheckEnabled && d.CheckSchedule != "" {
			checkLimit = Limit(d.CheckStaleAfterHours, d.CheckSchedule, s.location, now)
		}

		for _, w := range []watch{
			{kind: db.StaleKindRetention, limit: retentionLimit, since: watchedSince(d.CreatedAt, d.RetentionStaleWatchedFrom), last: lastSuccess(lastRetention, d.ID), staleSince: d.RetentionStaleSince},
			{kind: db.StaleKindCheck, limit: checkLimit, since: watchedSince(d.CreatedAt, d.CheckStaleWatchedFrom), last: lastSuccess(lastCheck, d.ID), staleSince: d.CheckStaleSince},
		} {
			kind := w.kind
			w.id, w.name = d.ID, d.Name
			w.set = func(ctx context.Context, since *time.Time) (bool, error) {
				return s.destinations.SetStaleSince(ctx, d.ID, kind, since)
			}
			s.check(ctx, now, w)
		}
	}
}

// watchedSince returns when a subject created at created started to be expected
// to succeed: watchedFrom once its alert has been restarted.
func watchedSince(created time.Time, watchedFrom *time.Time) time.Time {
	if watchedFrom != nil {
		return *watchedFrom
	}
	return created
}

// lastSuccess returns the end of id's last successful run, nil if none.
func lastSuccess(runs map[uuid.UUID]repositories.LastRun, id uuid.UUID) *time.Time {
	run, ok := runs[id]
	if !ok {
		return nil
	}
	return &run.EndedAt
}

// watch is one subject the sweep checks: a policy's backups, or a
// destination's retention sweeps or integrity checks.
type watch struct {
	kind string
	id   uuid.UUID
	name string
	// limit is the staleness limit, 0 when the subject is not watched.
	limit time.Duration
	// since is when the subject started to be expected to succeed: the
	// reference while it has not succeeded after it.
	since time.Time
	// last is the end of the last successful run, nil if none.
	last *time.Time
	// staleSince is the breach recorded, nil if none.
	staleSince *time.Time
	// set records or clears the breach (see SetStaleSince).
	set func(ctx context.Context, since *time.Time) (bool, error)
}

// Transitions of a subject's breach, see decide.
type transition int

const (
	keep    transition = iota // nothing changes
	breach                    // a breach starts: record and notify it
	resolve                   // the breach ends: clear and notify it
	forget                    // no longer watched: clear the breach, no notification
)

// decide is the breach state machine: the transition of a subject whose
// limit is limit (0 = not watched), which last succeeded (or, if never, was
// expected to start succeeding) at reference, and which has a breach recorded
// or not.
func decide(limit time.Duration, reference, now time.Time, recorded bool) transition {
	if limit <= 0 {
		if recorded {
			return forget
		}
		return keep
	}
	stale := now.Sub(reference) > limit
	switch {
	case stale && !recorded:
		return breach
	case !stale && recorded:
		return resolve
	}
	return keep
}

// check applies decide to w, then records and notifies the transition. The
// record is written first and only notified when it changed, so a sweep that
// races another (or a write that fails) never notifies twice.
func (s *Service) check(ctx context.Context, now time.Time, w watch) {
	reference := w.since
	if w.last != nil && w.last.After(reference) {
		reference = *w.last
	}
	fields := []zap.Field{
		zap.String("kind", w.kind),
		zap.String("id", w.id.String()),
		zap.String("name", w.name),
	}

	var since *time.Time
	switch decide(w.limit, reference, now, w.staleSince != nil) {
	case keep:
		return
	case breach:
		since = &now
	}
	changed, err := w.set(ctx, since)
	if err != nil {
		s.logger.Error("failed to record the staleness state", append(fields, zap.Error(err))...)
		return
	}
	if !changed {
		return
	}
	// Only a success after the breach is a recovery. Otherwise the subject is
	// no longer watched, or its limit or schedule changed.
	if since == nil && (w.limit <= 0 || w.last == nil || !w.last.After(*w.staleSince)) {
		s.logger.Info("staleness breach cleared without a new success", fields...)
		return
	}

	subject := notification.StaleSubject{
		Kind:          w.kind,
		ID:            w.id,
		Name:          w.name,
		Limit:         w.limit,
		LastSuccessAt: w.last,
	}
	if since != nil {
		s.logger.Warn("staleness limit crossed", append(fields, zap.Duration("limit", w.limit))...)
		if s.notif != nil {
			if err := s.notif.NotifyStale(ctx, subject); err != nil {
				s.logger.Warn("failed to send the staleness notification", append(fields, zap.Error(err))...)
			}
		}
		return
	}
	s.logger.Info("back within the staleness limit", fields...)
	if s.notif != nil {
		if err := s.notif.NotifyStaleResolved(ctx, subject); err != nil {
			s.logger.Warn("failed to send the staleness recovery notification", append(fields, zap.Error(err))...)
		}
	}
}
