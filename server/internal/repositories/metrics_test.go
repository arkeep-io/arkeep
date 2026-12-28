package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// TestMetricsRepository checks the state behind the per-policy and
// per-destination gauges: the last succeeded run and what it added, snapshot
// counts, repository size and open staleness breaches, for live rows only.
func TestMetricsRepository(t *testing.T) {
	gormDB := newTestDB(t)
	ctx := context.Background()
	f := newJobFixture(t, gormDB)
	jobs := NewJobRepository(gormDB)
	policies := NewPolicyRepository(gormDB)
	destinations := NewDestinationRepository(gormDB)
	snapshots := NewSnapshotRepository(gormDB)
	repo := NewMetricsRepository(gormDB)

	second := &db.Destination{Name: "offsite", Type: "local", RepoSizeBytes: 5000}
	if err := gormDB.WithContext(ctx).Create(second).Error; err != nil {
		t.Fatalf("Create destination: %v", err)
	}
	gone := &db.Policy{AgentID: f.agentID, Name: "gone", Schedule: "0 * * * *", Sources: `["/"]`}
	if err := policies.Create(ctx, gone); err != nil {
		t.Fatalf("Create policy: %v", err)
	}
	if err := policies.Delete(ctx, gone.ID); err != nil {
		t.Fatalf("Delete policy: %v", err)
	}

	base := time.Now().UTC().Add(-10 * time.Hour).Truncate(time.Second)
	job := func(policyID *uuid.UUID, jobType, status string, ended time.Duration, dest uuid.UUID) *db.Job {
		t.Helper()
		started, end := base.Add(ended-2*time.Minute), base.Add(ended)
		j := &db.Job{PolicyID: policyID, AgentID: f.agentID, Type: jobType, Status: status, StartedAt: &started, EndedAt: &end}
		if err := jobs.Create(ctx, j); err != nil {
			t.Fatalf("Create job: %v", err)
		}
		if err := jobs.CreateDestination(ctx, &db.JobDestination{JobID: j.ID, DestinationID: dest, Status: status}); err != nil {
			t.Fatalf("CreateDestination: %v", err)
		}
		return j
	}
	snapshot := func(policyID *uuid.UUID, jobID *uuid.UUID, dest uuid.UUID, size int64) {
		t.Helper()
		s := &db.Snapshot{PolicyID: policyID, JobID: jobID, DestinationID: dest, SnapshotID: uuid.NewString(),
			SizeBytes: size, SnapshotAt: base, IsImported: policyID == nil}
		if err := snapshots.Create(ctx, s); err != nil {
			t.Fatalf("Create snapshot: %v", err)
		}
	}

	older := job(&f.policyID, "backup", "succeeded", time.Hour, f.destID)
	snapshot(&f.policyID, &older.ID, f.destID, 7000)
	last := job(&f.policyID, "backup", "succeeded", 2*time.Hour, f.destID)
	snapshot(&f.policyID, &last.ID, f.destID, 100)
	snapshot(&f.policyID, &last.ID, second.ID, 200)
	job(&f.policyID, "backup", "failed", 3*time.Hour, f.destID)
	snapshot(nil, nil, f.destID, 0) // imported
	retention := job(nil, "retention", "succeeded", 4*time.Hour, f.destID)
	job(nil, "check", "succeeded", 5*time.Hour, second.ID)

	since := base
	if _, err := policies.SetStaleSince(ctx, f.policyID, &since); err != nil {
		t.Fatalf("SetStaleSince: %v", err)
	}
	if _, err := destinations.SetStaleSince(ctx, second.ID, db.StaleKindRetention, &since); err != nil {
		t.Fatalf("SetStaleSince: %v", err)
	}

	gotPolicies, err := repo.PolicyMetrics(ctx)
	if err != nil {
		t.Fatalf("PolicyMetrics: %v", err)
	}
	if len(gotPolicies) != 1 {
		t.Fatalf("PolicyMetrics returned %d policies, want only the live one", len(gotPolicies))
	}
	p := gotPolicies[0]
	if p.ID != f.policyID || p.Name != "p" || !p.Stale || p.Snapshots != 3 || p.LastAddedBytes != 300 {
		t.Errorf("policy = %+v, want stale, 3 snapshots, 300 bytes added", p)
	}
	if p.LastSuccess == nil || p.LastSuccess.JobID != last.ID || p.LastSuccess.StartedAt == nil {
		t.Errorf("policy last success = %+v, want job %s with its start", p.LastSuccess, last.ID)
	}

	gotDests, err := repo.DestinationMetrics(ctx)
	if err != nil {
		t.Fatalf("DestinationMetrics: %v", err)
	}
	if len(gotDests) != 2 {
		t.Fatalf("DestinationMetrics returned %d destinations, want 2", len(gotDests))
	}
	first, other := gotDests[0], gotDests[1]
	if first.ID != f.destID || first.Snapshots != 3 || first.RetentionStale || first.CheckStale ||
		first.LastRetention == nil || first.LastRetention.JobID != retention.ID || first.LastCheck != nil {
		t.Errorf("first destination = %+v", first)
	}
	if other.ID != second.ID || other.Snapshots != 1 || other.RepoSizeBytes != 5000 || !other.RetentionStale ||
		other.LastRetention != nil || other.LastCheck == nil {
		t.Errorf("second destination = %+v", other)
	}
}
