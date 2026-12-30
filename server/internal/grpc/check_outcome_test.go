package grpc

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/checkscheduler"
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

// TestRecordCheckOutcome_RepositoryReplacedMeanwhile checks that a check
// started before the destination got a new repository says nothing about it,
// while one started after counts.
func TestRecordCheckOutcome_RepositoryReplacedMeanwhile(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("InitEncryption: %v", err)
	}
	for _, tt := range []struct {
		mode     string
		wantNext int // after a check of the new repository
	}{
		{checkscheduler.ModeFull, 1},
		{checkscheduler.ModeRolling, 2},
	} {
		t.Run(tt.mode, func(t *testing.T) {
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
				CheckMode: tt.mode, CheckRollingParts: 3, CheckRollingNext: 1}
			if err := dests.Create(ctx, dest); err != nil {
				t.Fatalf("create destination: %v", err)
			}
			load := func() *db.Destination {
				t.Helper()
				got, err := dests.GetByID(ctx, dest.ID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				return got
			}
			start := func() *db.Job {
				t.Helper()
				params, err := json.Marshal(checkscheduler.ParamsFor(load()))
				if err != nil {
					t.Fatalf("encode params: %v", err)
				}
				job := &db.Job{AgentID: agent.ID, Type: "check", Status: "running", Params: string(params)}
				if err := jobs.Create(ctx, job); err != nil {
					t.Fatalf("create job: %v", err)
				}
				if err := jobs.CreateDestination(ctx, &db.JobDestination{JobID: job.ID, DestinationID: dest.ID, Status: "running"}); err != nil {
					t.Fatalf("create job destination: %v", err)
				}
				return job
			}

			old := start()
			if err := dests.ResetRepoInitialized(ctx, dest.ID); err != nil {
				t.Fatalf("ResetRepoInitialized: %v", err)
			}
			s.recordCheckOutcome(ctx, old.ID, "succeeded", time.Now().UTC())
			if got := load(); got.CheckRollingNext != 1 || got.LastFullCoverageAt != nil {
				t.Errorf("after a check of the old repository: next %d, coverage %v; want 1, nil", got.CheckRollingNext, got.LastFullCoverageAt)
			}

			// Saving a copy loaded before the reset must not bring the old
			// repository back.
			if err := dests.Update(ctx, dest); err != nil {
				t.Fatalf("Update: %v", err)
			}
			s.recordCheckOutcome(ctx, old.ID, "succeeded", time.Now().UTC())
			if got := load(); got.CheckRollingNext != 1 || got.LastFullCoverageAt != nil {
				t.Errorf("after saving a stale copy: next %d, coverage %v; want 1, nil", got.CheckRollingNext, got.LastFullCoverageAt)
			}

			s.recordCheckOutcome(ctx, start().ID, "succeeded", time.Now().UTC())
			got := load()
			if got.CheckRollingNext != tt.wantNext || (got.LastFullCoverageAt != nil) != (tt.mode == checkscheduler.ModeFull) {
				t.Errorf("after a check of the new repository: next %d, coverage %v; want next %d", got.CheckRollingNext, got.LastFullCoverageAt, tt.wantNext)
			}
		})
	}
}
