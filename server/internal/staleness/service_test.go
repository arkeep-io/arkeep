package staleness

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

func TestLimit(t *testing.T) {
	// A Wednesday at noon, so a weekday schedule has its weekend ahead.
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		setting  int
		schedule string
		want     time.Duration
	}{
		{"off", db.StaleOff, "0 2 * * *", 0},
		{"explicit hours", 30, "0 2 * * *", 30 * time.Hour},
		{"explicit ignores schedule", 5, "not a schedule", 5 * time.Hour},
		{"invalid value", -7, "0 2 * * *", 0},
		{"auto daily", db.StaleAuto, "0 2 * * *", 48 * time.Hour},
		{"auto hourly", db.StaleAuto, "@hourly", 2 * time.Hour},
		{"auto every 5 minutes is floored", db.StaleAuto, "*/5 * * * *", autoMinimum},
		{"auto every 90 minutes rounds up", db.StaleAuto, "@every 90m", 3 * time.Hour},
		{"auto weekdays covers the weekend", db.StaleAuto, "0 2 * * 1-5", 6 * 24 * time.Hour},
		{"auto weekly", db.StaleAuto, "0 3 * * 0", 14 * 24 * time.Hour},
		{"auto with time zone", db.StaleAuto, "CRON_TZ=Europe/Rome 0 2 * * *", 48 * time.Hour},
		{"auto invalid schedule", db.StaleAuto, "not a schedule", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Limit(tt.setting, tt.schedule, time.UTC, now); got != tt.want {
				t.Errorf("Limit(%d, %q) = %s, want %s", tt.setting, tt.schedule, got, tt.want)
			}
		})
	}
}

func TestDecide(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	limit := 10 * time.Hour
	fresh := now.Add(-time.Hour)
	old := now.Add(-11 * time.Hour)
	tests := []struct {
		name      string
		limit     time.Duration
		reference time.Time
		recorded  bool
		want      transition
	}{
		{"fresh", limit, fresh, false, keep},
		{"exactly at the limit is not stale", limit, now.Add(-limit), false, keep},
		{"breach starts", limit, old, false, breach},
		{"breach goes on", limit, old, true, keep},
		{"breach ends", limit, fresh, true, resolve},
		{"not watched", 0, old, false, keep},
		{"no longer watched during a breach", 0, old, true, forget},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := decide(tt.limit, tt.reference, now, tt.recorded); got != tt.want {
				t.Errorf("decide = %v, want %v", got, tt.want)
			}
		})
	}
}

// fakeStore keeps the policies and destinations in memory and implements the
// stores the service reads and writes.
type fakeStore struct {
	policies      []db.Policy
	destinations  []db.Destination
	lastBackups   map[uuid.UUID]repositories.LastRun
	lastRetention map[uuid.UUID]repositories.LastRun
	lastCheck     map[uuid.UUID]repositories.LastRun
	setErr        error
}

func (f *fakeStore) ListForStaleness(context.Context) ([]db.Policy, error) {
	return append([]db.Policy(nil), f.policies...), nil
}

func (f *fakeStore) SetStaleSince(_ context.Context, id uuid.UUID, since *time.Time) (bool, error) {
	if f.setErr != nil {
		return false, f.setErr
	}
	for i := range f.policies {
		if f.policies[i].ID == id {
			return swap(&f.policies[i].StaleSince, since), nil
		}
	}
	return false, nil
}

func (f *fakeStore) LastSucceededBackups(context.Context) (map[uuid.UUID]repositories.LastRun, error) {
	return f.lastBackups, nil
}

func (f *fakeStore) LastSucceededByDestination(_ context.Context, jobType string) (map[uuid.UUID]repositories.LastRun, error) {
	if jobType == "retention" {
		return f.lastRetention, nil
	}
	return f.lastCheck, nil
}

// fakeDestinations is fakeStore seen as a destinationStore.
type fakeDestinations struct{ *fakeStore }

func (f fakeDestinations) ListForStaleness(context.Context) ([]db.Destination, error) {
	return append([]db.Destination(nil), f.destinations...), nil
}

func (f fakeDestinations) SetStaleSince(_ context.Context, id uuid.UUID, kind string, since *time.Time) (bool, error) {
	for i := range f.destinations {
		d := &f.destinations[i]
		if d.ID != id {
			continue
		}
		if kind == db.StaleKindRetention {
			return swap(&d.RetentionStaleSince, since), nil
		}
		return swap(&d.CheckStaleSince, since), nil
	}
	return false, nil
}

// swap applies a SetStaleSince write to field: it changes only a field that
// is not already in the asked state.
func swap(field **time.Time, since *time.Time) bool {
	if (*field == nil) == (since == nil) {
		return false
	}
	*field = since
	return true
}

type sent struct {
	resolved bool
	subject  notification.StaleSubject
}

type fakeNotifier struct{ sent []sent }

func (n *fakeNotifier) NotifyStale(_ context.Context, s notification.StaleSubject) error {
	n.sent = append(n.sent, sent{false, s})
	return nil
}

func (n *fakeNotifier) NotifyStaleResolved(_ context.Context, s notification.StaleSubject) error {
	n.sent = append(n.sent, sent{true, s})
	return nil
}

func (n *fakeNotifier) take() []sent {
	out := n.sent
	n.sent = nil
	return out
}

func newTestService(store *fakeStore, notif *fakeNotifier) *Service {
	s := NewService(store, fakeDestinations{store}, store, notif, zap.NewNop())
	s.location = time.UTC
	return s
}

// TestRunOnce_PolicyBreachAndRecovery walks a policy through the breach state
// machine: one notification when the limit is crossed, none while the breach
// lasts (restart included), one when a success ends it, and a silent clear
// when the policy stops being watched.
func TestRunOnce_PolicyBreachAndRecovery(t *testing.T) {
	ctx := context.Background()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	policy := db.Policy{Name: "nightly", Schedule: "0 2 * * *", Enabled: true, StaleAfterHours: 24}
	policy.ID = uuid.New()
	policy.CreatedAt = start
	lastEnd := start.Add(3 * time.Hour)
	store := &fakeStore{
		policies:    []db.Policy{policy},
		lastBackups: map[uuid.UUID]repositories.LastRun{policy.ID: {JobID: uuid.New(), EndedAt: lastEnd}},
	}
	notif := &fakeNotifier{}
	svc := newTestService(store, notif)

	// Within the limit: nothing.
	svc.RunOnce(ctx, lastEnd.Add(23*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Fatalf("within the limit: sent %v", got)
	}

	// Crossed: one breach notification, recorded.
	breachAt := lastEnd.Add(25 * time.Hour)
	svc.RunOnce(ctx, breachAt)
	got := notif.take()
	if len(got) != 1 || got[0].resolved {
		t.Fatalf("after the limit: sent %v, want one breach", got)
	}
	s := got[0].subject
	if s.Kind != db.StaleKindBackup || s.ID != policy.ID || s.Name != "nightly" || s.Limit != 24*time.Hour ||
		s.LastSuccessAt == nil || !s.LastSuccessAt.Equal(lastEnd) {
		t.Errorf("breach subject = %+v", s)
	}
	if st := store.policies[0].StaleSince; st == nil || !st.Equal(breachAt) {
		t.Errorf("stale_since = %v, want %v", st, breachAt)
	}

	// Still stale on the next sweeps, and after a restart (a new service
	// reading the recorded state): nothing more.
	svc.RunOnce(ctx, breachAt.Add(time.Hour))
	newTestService(store, notif).RunOnce(ctx, breachAt.Add(2*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Fatalf("breach going on: sent %v", got)
	}

	// A successful backup ends it: one recovery notification.
	recovered := breachAt.Add(3 * time.Hour)
	store.lastBackups[policy.ID] = repositories.LastRun{JobID: uuid.New(), EndedAt: recovered}
	svc.RunOnce(ctx, recovered.Add(time.Minute))
	got = notif.take()
	if len(got) != 1 || !got[0].resolved || !got[0].subject.LastSuccessAt.Equal(recovered) {
		t.Fatalf("after a success: sent %v, want one recovery", got)
	}
	if store.policies[0].StaleSince != nil {
		t.Errorf("stale_since after recovery = %v, want nil", store.policies[0].StaleSince)
	}

	// Breached again, then disabled: the breach is cleared without a
	// notification.
	svc.RunOnce(ctx, recovered.Add(25*time.Hour))
	if got := notif.take(); len(got) != 1 {
		t.Fatalf("second breach: sent %v", got)
	}
	store.policies[0].Enabled = false
	svc.RunOnce(ctx, recovered.Add(26*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Errorf("disabled policy: sent %v, want nothing", got)
	}
	if store.policies[0].StaleSince != nil {
		t.Errorf("disabled policy kept its breach")
	}
}

// TestRunOnce_NeverSucceeded counts from the creation of a policy that has
// never had a successful backup.
func TestRunOnce_NeverSucceeded(t *testing.T) {
	ctx := context.Background()
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	policy := db.Policy{Name: "new", Schedule: "0 2 * * *", Enabled: true, StaleAfterHours: db.StaleAuto}
	policy.ID = uuid.New()
	policy.CreatedAt = created
	store := &fakeStore{policies: []db.Policy{policy}}
	notif := &fakeNotifier{}
	svc := newTestService(store, notif)

	svc.RunOnce(ctx, created.Add(47*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Fatalf("within the automatic limit: sent %v", got)
	}
	svc.RunOnce(ctx, created.Add(49*time.Hour))
	got := notif.take()
	if len(got) != 1 || got[0].subject.LastSuccessAt != nil || got[0].subject.Limit != 48*time.Hour {
		t.Errorf("never succeeded: sent %v, want one breach without a last success and a 48h limit", got)
	}
}

// TestRunOnce_DestinationMaintenance checks retention and check separately:
// each has its own limit and breach, and is only watched while its scheduler
// would run it.
func TestRunOnce_DestinationMaintenance(t *testing.T) {
	ctx := context.Background()
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	dest := db.Destination{
		Name: "nas", Enabled: true,
		RetentionEnabled: true, RetentionSchedule: "0 4 * * *", RetentionStaleAfterHours: 30,
		CheckEnabled: true, CheckSchedule: "0 3 * * 0", CheckStaleAfterHours: db.StaleAuto,
	}
	dest.ID = uuid.New()
	dest.CreatedAt = created
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{
		destinations: []db.Destination{dest},
		// Retention last succeeded 31 hours ago, the check 3 days ago.
		lastRetention: map[uuid.UUID]repositories.LastRun{dest.ID: {EndedAt: now.Add(-31 * time.Hour)}},
		lastCheck:     map[uuid.UUID]repositories.LastRun{dest.ID: {EndedAt: now.Add(-72 * time.Hour)}},
	}
	notif := &fakeNotifier{}
	svc := newTestService(store, notif)

	svc.RunOnce(ctx, now)
	got := notif.take()
	if len(got) != 1 || got[0].resolved || got[0].subject.Kind != db.StaleKindRetention ||
		got[0].subject.ID != dest.ID || got[0].subject.Limit != 30*time.Hour {
		t.Fatalf("sent %v, want one retention breach", got)
	}
	if d := store.destinations[0]; d.RetentionStaleSince == nil || d.CheckStaleSince != nil {
		t.Errorf("recorded retention %v, check %v; want only retention", d.RetentionStaleSince, d.CheckStaleSince)
	}

	// Retention turned off on the destination: cleared silently. The
	// weekly check (automatic limit two weeks) breaches after 15 days.
	store.destinations[0].RetentionEnabled = false
	svc.RunOnce(ctx, now.Add(12*24*time.Hour))
	got = notif.take()
	if len(got) != 1 || got[0].subject.Kind != db.StaleKindCheck || got[0].subject.Limit != 14*24*time.Hour {
		t.Fatalf("sent %v, want only a check breach", got)
	}
	if store.destinations[0].RetentionStaleSince != nil {
		t.Errorf("retention breach kept after retention was turned off")
	}

	// Disabled destination: the check breach is cleared silently too.
	store.destinations[0].Enabled = false
	svc.RunOnce(ctx, now.Add(13*24*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Errorf("disabled destination: sent %v", got)
	}
	if store.destinations[0].CheckStaleSince != nil {
		t.Errorf("check breach kept on a disabled destination")
	}
}

// TestRunOnce_RecordFailureSendsNothing: a breach that cannot be recorded is
// not notified, so it is not notified again on every sweep.
func TestRunOnce_RecordFailureSendsNothing(t *testing.T) {
	policy := db.Policy{Name: "p", Schedule: "@hourly", Enabled: true, StaleAfterHours: 1}
	policy.ID = uuid.New()
	store := &fakeStore{policies: []db.Policy{policy}, setErr: errors.New("db down")}
	notif := &fakeNotifier{}
	newTestService(store, notif).RunOnce(context.Background(), time.Now().Add(48*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Errorf("sent %v while the breach could not be recorded", got)
	}
}

// TestRunOnce_CountsFromWhenWatched: the time before an alert was turned on,
// a policy re-enabled or a schedule changed is not held against the subject.
func TestRunOnce_CountsFromWhenWatched(t *testing.T) {
	ctx := context.Background()
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	watchedFrom := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Enabled again after months: its last backup is old.
	policy := db.Policy{Name: "resumed", Schedule: "0 2 * * *", Enabled: true, StaleAfterHours: db.StaleAuto, StaleWatchedFrom: &watchedFrom}
	policy.ID, policy.CreatedAt = uuid.New(), created
	// An old destination whose check has just been turned on, never run.
	dest := db.Destination{Name: "nas", Enabled: true, CheckEnabled: true, CheckSchedule: "0 2 * * *",
		CheckStaleAfterHours: db.StaleAuto, CheckStaleWatchedFrom: &watchedFrom}
	dest.ID, dest.CreatedAt = uuid.New(), created
	store := &fakeStore{
		policies:     []db.Policy{policy},
		destinations: []db.Destination{dest},
		lastBackups:  map[uuid.UUID]repositories.LastRun{policy.ID: {EndedAt: created.Add(time.Hour)}},
	}
	notif := &fakeNotifier{}
	svc := newTestService(store, notif)

	svc.RunOnce(ctx, watchedFrom.Add(47*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Fatalf("within the limit since it is watched: sent %v", got)
	}
	svc.RunOnce(ctx, watchedFrom.Add(49*time.Hour))
	if got := notif.take(); len(got) != 2 || got[0].resolved || got[1].resolved {
		t.Fatalf("past the limit since it is watched: sent %v, want two breaches", got)
	}
}

// TestRunOnce_LimitChangeIsNoRecovery: a breach that ends because the limit
// or the schedule changed, not because of a success, is cleared silently.
func TestRunOnce_LimitChangeIsNoRecovery(t *testing.T) {
	ctx := context.Background()
	created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	policy := db.Policy{Name: "p", Schedule: "0 2 * * *", Enabled: true, StaleAfterHours: 24}
	policy.ID, policy.CreatedAt = uuid.New(), created
	store := &fakeStore{
		policies:    []db.Policy{policy},
		lastBackups: map[uuid.UUID]repositories.LastRun{policy.ID: {EndedAt: created}},
	}
	notif := &fakeNotifier{}
	svc := newTestService(store, notif)

	svc.RunOnce(ctx, created.Add(25*time.Hour))
	if got := notif.take(); len(got) != 1 {
		t.Fatalf("breach: sent %v, want one", got)
	}
	store.policies[0].StaleAfterHours = 100
	svc.RunOnce(ctx, created.Add(26*time.Hour))
	if got := notif.take(); len(got) != 0 {
		t.Errorf("limit raised: sent %v, want nothing", got)
	}
	if store.policies[0].StaleSince != nil {
		t.Error("the breach was not cleared")
	}
}
