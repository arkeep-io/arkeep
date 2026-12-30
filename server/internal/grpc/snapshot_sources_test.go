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

// TestCreateSnapshotRecord_Sources checks that the snapshot of a policy's
// paths and the one of its command source each record what they hold, not the
// whole policy: a restore checks its target folder against these paths.
func TestCreateSnapshotRecord_Sources(t *testing.T) {
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("InitEncryption: %v", err)
	}
	ctx := context.Background()
	gdb := dbtest.New(t)
	agents := repositories.NewAgentRepository(gdb)
	jobs := repositories.NewJobRepository(gdb)
	snaps := repositories.NewSnapshotRepository(gdb)
	policies := repositories.NewPolicyRepository(gdb)
	dests := repositories.NewDestinationRepository(gdb)
	s := New(Config{}, nil, agents, jobs, snaps, policies, dests, nil, zap.NewNop())

	agent := &db.Agent{Name: "a"}
	if err := agents.Create(ctx, agent); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	dest := &db.Destination{Name: "d", Type: "local", Config: "{}", Enabled: true}
	if err := dests.Create(ctx, dest); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", RepoPassword: "pw",
		Sources: `[{"type":"directory","path":"/srv/app"},{"type":"command","path":"pg_dump db","label":"db"}]`}
	if err := policies.Create(ctx, policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	job := &db.Job{AgentID: agent.ID, PolicyID: &policy.ID, Type: "backup", Status: "running"}
	if err := jobs.Create(ctx, job); err != nil {
		t.Fatalf("create job: %v", err)
	}

	now := time.Now().UTC()
	s.createSnapshotRecord(ctx, job.ID, dest.ID, "", "aaaa", 1, nil, now)
	s.createSnapshotRecord(ctx, job.ID, dest.ID, "db", "bbbb", 1, nil, now)

	want := map[string]string{
		"aaaa": `[{"type":"directory","path":"/srv/app"}]`,
		"bbbb": `[{"type":"command","path":"","label":"db"}]`,
	}
	var got []db.Snapshot
	if err := gdb.Find(&got).Error; err != nil {
		t.Fatalf("list snapshots: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("recorded %d snapshots, want %d", len(got), len(want))
	}
	for _, snap := range got {
		if snap.Sources != want[snap.SnapshotID] {
			t.Errorf("snapshot %s sources = %s, want %s", snap.SnapshotID, snap.Sources, want[snap.SnapshotID])
		}
	}
}
