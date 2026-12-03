package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// TestLastSucceededBackups checks that each policy's last run is its most
// recently ended succeeded backup: a later failed backup, a restore and a
// running backup do not count, and a policy without a success is absent.
func TestLastSucceededBackups(t *testing.T) {
	gormDB := newTestDB(t)
	repo := NewJobRepository(gormDB)
	f := newJobFixture(t, gormDB)
	ctx := context.Background()

	idle := &db.Policy{AgentID: f.agentID, Name: "idle", Schedule: "0 * * * *", Sources: `["/"]`}
	if err := NewPolicyRepository(gormDB).Create(ctx, idle); err != nil {
		t.Fatalf("Create policy: %v", err)
	}

	base := time.Now().UTC().Add(-10 * time.Hour).Truncate(time.Second)
	create := func(policyID uuid.UUID, jobType, status string, ended time.Duration) *db.Job {
		t.Helper()
		job := &db.Job{PolicyID: &policyID, AgentID: f.agentID, Type: jobType, Status: status}
		if err := repo.Create(ctx, job); err != nil {
			t.Fatalf("Create job: %v", err)
		}
		if status != "running" {
			started, end := base.Add(ended-time.Minute), base.Add(ended)
			job.StartedAt, job.EndedAt = &started, &end
			if err := repo.Update(ctx, job); err != nil {
				t.Fatalf("Update job: %v", err)
			}
		}
		return job
	}

	create(f.policyID, "backup", "succeeded", time.Hour)
	want := create(f.policyID, "backup", "succeeded", 2*time.Hour)
	create(f.policyID, "backup", "failed", 3*time.Hour)
	create(f.policyID, "restore", "succeeded", 4*time.Hour)
	create(f.policyID, "backup", "running", 0)
	create(idle.ID, "backup", "failed", time.Hour)

	got, err := repo.LastSucceededBackups(ctx)
	if err != nil {
		t.Fatalf("LastSucceededBackups: %v", err)
	}
	run, ok := got[f.policyID]
	if !ok {
		t.Fatalf("policy missing from %v", got)
	}
	if run.JobID != want.ID || !run.EndedAt.Equal(*want.EndedAt) || run.StartedAt == nil || !run.StartedAt.Equal(*want.StartedAt) {
		t.Errorf("last run = %+v, want job %s ended %s", run, want.ID, want.EndedAt)
	}
	if _, ok := got[idle.ID]; ok {
		t.Errorf("policy without a succeeded backup present in result")
	}
}

// TestLastSucceededByDestination checks that the last run of a destination is
// its most recent succeeded job of the asked type only.
func TestLastSucceededByDestination(t *testing.T) {
	gormDB := newTestDB(t)
	repo := NewJobRepository(gormDB)
	f := newJobFixture(t, gormDB)
	ctx := context.Background()

	base := time.Now().UTC().Add(-10 * time.Hour).Truncate(time.Second)
	create := func(jobType, status string, ended time.Duration) *db.Job {
		t.Helper()
		end := base.Add(ended)
		job := &db.Job{AgentID: f.agentID, Type: jobType, Status: status, EndedAt: &end}
		if err := repo.Create(ctx, job); err != nil {
			t.Fatalf("Create job: %v", err)
		}
		if err := repo.CreateDestination(ctx, &db.JobDestination{JobID: job.ID, DestinationID: f.destID, Status: status}); err != nil {
			t.Fatalf("CreateDestination: %v", err)
		}
		return job
	}

	retention := create("retention", "succeeded", time.Hour)
	create("retention", "failed", 2*time.Hour)
	check := create("check", "succeeded", 3*time.Hour)

	got, err := repo.LastSucceededByDestination(ctx, "retention")
	if err != nil {
		t.Fatalf("LastSucceededByDestination: %v", err)
	}
	if run := got[f.destID]; run.JobID != retention.ID || !run.EndedAt.Equal(*retention.EndedAt) {
		t.Errorf("last retention = %+v, want job %s", run, retention.ID)
	}
	got, err = repo.LastSucceededByDestination(ctx, "check")
	if err != nil {
		t.Fatalf("LastSucceededByDestination: %v", err)
	}
	if run := got[f.destID]; run.JobID != check.ID {
		t.Errorf("last check = %+v, want job %s", run, check.ID)
	}
	got, err = repo.LastSucceededByDestination(ctx, "repair")
	if err != nil || len(got) != 0 {
		t.Errorf("repair: got %v, %v; want empty map, nil", got, err)
	}
}

// TestStaleSince checks the staleness state of policies and destinations:
// only watched (or still breached) rows are listed, a breach is recorded once
// and cleared once, and the record is left alone by a full Update.
func TestStaleSince(t *testing.T) {
	gormDB := newTestDB(t)
	policies := NewPolicyRepository(gormDB)
	destinations := NewDestinationRepository(gormDB)
	f := newJobFixture(t, gormDB)
	ctx := context.Background()

	watched := &db.Policy{AgentID: f.agentID, Name: "watched", Schedule: "0 * * * *", Sources: `["/"]`, StaleAfterHours: db.StaleAuto}
	if err := policies.Create(ctx, watched); err != nil {
		t.Fatalf("Create policy: %v", err)
	}
	listed, err := policies.ListForStaleness(ctx)
	if err != nil || len(listed) != 1 || listed[0].ID != watched.ID {
		t.Fatalf("ListForStaleness = %v, %v; want only the watched policy", listed, err)
	}

	since := time.Now().UTC().Truncate(time.Second)
	for i, want := range []bool{true, false} {
		changed, err := policies.SetStaleSince(ctx, watched.ID, &since)
		if err != nil || changed != want {
			t.Errorf("record breach #%d: changed %v, %v; want %v", i+1, changed, err, want)
		}
	}
	// A full save of a copy loaded before the breach must keep it.
	watched.Name = "renamed"
	if err := policies.Update(ctx, watched); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := policies.GetByID(ctx, watched.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.StaleSince == nil || !got.StaleSince.Equal(since) {
		t.Errorf("stale_since after Update = %v, want %v", got.StaleSince, since)
	}

	// Turned off with a breach recorded: still listed, so it can be cleared.
	got.StaleAfterHours = db.StaleOff
	if err := policies.Update(ctx, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if listed, _ := policies.ListForStaleness(ctx); len(listed) != 1 {
		t.Errorf("ListForStaleness after turning the alert off = %d policies, want 1", len(listed))
	}
	for i, want := range []bool{true, false} {
		changed, err := policies.SetStaleSince(ctx, watched.ID, nil)
		if err != nil || changed != want {
			t.Errorf("clear breach #%d: changed %v, %v; want %v", i+1, changed, err, want)
		}
	}
	if listed, _ := policies.ListForStaleness(ctx); len(listed) != 0 {
		t.Errorf("ListForStaleness after clearing = %d policies, want 0", len(listed))
	}

	// Destinations: the fixture's destination has both alerts off.
	if listed, err := destinations.ListForStaleness(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("ListForStaleness = %v, %v; want none", listed, err)
	}
	if changed, err := destinations.SetStaleSince(ctx, f.destID, db.StaleKindCheck, &since); err != nil || !changed {
		t.Fatalf("record check breach: %v, %v", changed, err)
	}
	dest, err := destinations.GetByID(ctx, f.destID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if dest.CheckStaleSince == nil || dest.RetentionStaleSince != nil {
		t.Errorf("after a check breach: check %v, retention %v; want only check set", dest.CheckStaleSince, dest.RetentionStaleSince)
	}
	if listed, _ := destinations.ListForStaleness(ctx); len(listed) != 1 {
		t.Errorf("ListForStaleness with a check breach = %d, want 1", len(listed))
	}
	if _, err := destinations.SetStaleSince(ctx, f.destID, "backup", &since); err == nil {
		t.Errorf("SetStaleSince with an unknown kind succeeded")
	}
}
