package grpc

import (
	"bytes"
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/db/dbtest"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// TestRecordCheckOutcome_Coverage checks that a successful rolling check
// moves the destination's cycle on and that the last part completes it,
// while a failed one leaves the part to be read again.
func TestRecordCheckOutcome_Coverage(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("InitEncryption: %v", err)
	}
	ctx := context.Background()
	gdb := dbtest.New(t)
	agents := repositories.NewAgentRepository(gdb)
	jobs := repositories.NewJobRepository(gdb)
	dests := repositories.NewDestinationRepository(gdb)
	s := New(Config{}, nil, agents, jobs, nil, nil, dests, nil, zap.NewNop())

	agent := &db.Agent{Name: "a"}
	if err := agents.Create(ctx, agent); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	dest := &db.Destination{Name: "d", Type: "local", Config: "{}", Enabled: true,
		CheckMode: "rolling", CheckRollingParts: 2, CheckRollingNext: 1}
	if err := dests.Create(ctx, dest); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	check := func(params, status string) {
		t.Helper()
		job := &db.Job{AgentID: agent.ID, Type: "check", Status: status, Params: params}
		if err := jobs.Create(ctx, job); err != nil {
			t.Fatalf("create job: %v", err)
		}
		if err := jobs.CreateDestination(ctx, &db.JobDestination{JobID: job.ID, DestinationID: dest.ID, Status: status}); err != nil {
			t.Fatalf("create job destination: %v", err)
		}
		s.recordCheckOutcome(ctx, job.ID, status, time.Now().UTC())
	}
	load := func() *db.Destination {
		t.Helper()
		got, err := dests.GetByID(ctx, dest.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return got
	}

	check(`{"mode":"rolling","part":1,"parts":2}`, "failed")
	if got := load(); got.CheckRollingNext != 1 || got.LastCheckStatus != "failed" {
		t.Fatalf("after a failed part 1: next %d, last status %q; want 1, failed", got.CheckRollingNext, got.LastCheckStatus)
	}
	check(`{"mode":"rolling","part":1,"parts":2}`, "succeeded")
	if got := load(); got.CheckRollingNext != 2 || got.LastFullCoverageAt != nil {
		t.Fatalf("after part 1: next %d, coverage %v; want 2, nil", got.CheckRollingNext, got.LastFullCoverageAt)
	}
	check(`{"mode":"rolling","part":2,"parts":2}`, "succeeded")
	if got := load(); got.CheckRollingNext != 1 || got.LastFullCoverageAt == nil {
		t.Fatalf("after part 2: next %d, coverage %v; want 1, set", got.CheckRollingNext, got.LastFullCoverageAt)
	}

	// A subset check reads a random sample: no coverage. A check queued by
	// an older server has no params: nothing either.
	before := load().LastFullCoverageAt
	check(`{"mode":"subset","subset_percent":5}`, "succeeded")
	check(``, "succeeded")
	if got := load(); !got.LastFullCoverageAt.Equal(*before) || got.CheckRollingNext != 1 {
		t.Errorf("after subset and legacy checks: coverage %v, next %d; want %v, 1", got.LastFullCoverageAt, got.CheckRollingNext, before)
	}
}
