package retentionscheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc/metadata"

	"github.com/arkeep-io/arkeep/server/internal/agentmanager"
	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/db/dbtest"
	"github.com/arkeep-io/arkeep/server/internal/destqueue"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// mockStream is a minimal proto.AgentService_StreamJobsServer — enough for
// agentmanager.Manager.Register to consider an agent connected and for
// Dispatch to succeed, without a real gRPC connection.
type mockStream struct{}

func (m *mockStream) Send(_ *proto.JobAssignment) error { return nil }
func (m *mockStream) SetHeader(_ metadata.MD) error     { return nil }
func (m *mockStream) SendHeader(_ metadata.MD) error    { return nil }
func (m *mockStream) SetTrailer(_ metadata.MD)          {}
func (m *mockStream) Context() context.Context          { return context.Background() }
func (m *mockStream) SendMsg(_ any) error               { return nil }
func (m *mockStream) RecvMsg(_ any) error               { return nil }

// recordingStream is a mockStream that keeps the assignments it was sent.
type recordingStream struct {
	mockStream
	sent []*proto.JobAssignment
}

func (r *recordingStream) Send(a *proto.JobAssignment) error {
	r.sent = append(r.sent, a)
	return nil
}

// testEnv bundles everything a test needs: a fresh in-memory DB with all
// migrations applied, real repositories, and an agentmanager.Manager.
type testEnv struct {
	dests    repositories.DestinationRepository
	policies repositories.PolicyRepository
	agents   repositories.AgentRepository
	jobs     repositories.JobRepository
	agentMgr *agentmanager.Manager
	queue    *destqueue.Dispatcher
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	if err := db.InitEncryption(bytes.Repeat([]byte("k"), 32)); err != nil {
		t.Fatalf("db.InitEncryption: %v", err)
	}
	gormDB := dbtest.New(t)
	e := &testEnv{
		dests:    repositories.NewDestinationRepository(gormDB),
		policies: repositories.NewPolicyRepository(gormDB),
		agents:   repositories.NewAgentRepository(gormDB),
		jobs:     repositories.NewJobRepository(gormDB),
		agentMgr: agentmanager.New(zap.NewNop()),
	}
	e.queue = destqueue.New(e.jobs, e.dests, repositories.NewSettingsRepository(gormDB), e.agentMgr, zap.NewNop())
	return e
}

// newScheduler builds a RetentionScheduler wired to the env's destination
// queue, registered as its retention starter.
func (e *testEnv) newScheduler(t *testing.T) *RetentionScheduler {
	t.Helper()
	s, err := New(e.dests, e.jobs, e.agents, e.agentMgr, zap.NewNop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.SetQueue(e.queue)
	e.queue.RegisterStarter("retention", s)
	return s
}

func (e *testEnv) createAgent(t *testing.T, name string) *db.Agent {
	t.Helper()
	a := &db.Agent{Name: name, Status: "offline"}
	if err := e.agents.Create(context.Background(), a); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	return a
}

func (e *testEnv) createDestination(t *testing.T, name string, mutate func(*db.Destination)) *db.Destination {
	t.Helper()
	d := &db.Destination{Name: name, Type: "local", Config: `{"path":"/tmp/r"}`, Enabled: true}
	if mutate != nil {
		mutate(d)
	}
	if err := e.dests.Create(context.Background(), d); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	return d
}

func TestRetentionScheduler_New(t *testing.T) {
	e := newTestEnv(t)
	s := e.newScheduler(t)
	if s.IsRunning() {
		t.Error("IsRunning() = true before Start")
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !s.IsRunning() {
		t.Error("IsRunning() = false after Start")
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if s.IsRunning() {
		t.Error("IsRunning() = true after Stop")
	}
}

func TestTriggerNow_AgentOffline_NoJobCreated(t *testing.T) {
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionSchedule = "0 3 * * *"
		d.RetentionAgentID = &agent.ID
	})
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "policy-pass"}
	if err := e.policies.Create(context.Background(), policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(context.Background(), &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	s := e.newScheduler(t)

	// Agent never registered — IsConnected is false.
	if _, err := s.TriggerNow(context.Background(), dest.ID); err == nil {
		t.Fatal("TriggerNow with an offline retention agent returned nil error, want one")
	}

	jobs, total, err := e.jobs.List(context.Background(), repositories.ListOptions{Limit: 10})
	if err != nil {
		t.Fatalf("List jobs: %v", err)
	}
	if total != 0 || len(jobs) != 0 {
		t.Errorf("jobs created while agent offline = %d, want 0 (no queueing — see package doc)", total)
	}
}

func TestTriggerNow_AppendOnly_Fails(t *testing.T) {
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.AppendOnly = true
		d.RetentionAgentID = &agent.ID
	})

	s := e.newScheduler(t)
	if _, err := s.TriggerNow(context.Background(), dest.ID); err == nil {
		t.Fatal("TriggerNow on an append-only destination returned nil error, want one")
	}
}

func TestTriggerNow_NoRetentionAgent_Fails(t *testing.T) {
	e := newTestEnv(t)
	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
	})

	s := e.newScheduler(t)
	if _, err := s.TriggerNow(context.Background(), dest.ID); err == nil {
		t.Fatal("TriggerNow with no retention agent assigned returned nil error, want one")
	}
}

func TestTriggerNow_NoPolicies_Fails(t *testing.T) {
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionAgentID = &agent.ID
	})

	s := e.newScheduler(t)
	if _, err := s.TriggerNow(context.Background(), dest.ID); err == nil {
		t.Fatal("TriggerNow on a destination with no attached policies returned nil error, want one")
	}
}

func TestTriggerNow_NoRepoPassword_Fails(t *testing.T) {
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	e.agentMgr.Register(agent.ID.String(), "host", false, &mockStream{})
	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionAgentID = &agent.ID
	})
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`}
	if err := e.policies.Create(context.Background(), policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(context.Background(), &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	s := e.newScheduler(t)
	if _, err := s.TriggerNow(context.Background(), dest.ID); err == nil {
		t.Fatal("TriggerNow with no known repository password returned nil error, want one")
	}
	if _, total, _ := e.jobs.List(context.Background(), repositories.ListOptions{Limit: 10}); total != 0 {
		t.Errorf("jobs created without a repository password = %d, want 0", total)
	}
}

func TestTriggerNow_Success(t *testing.T) {
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	stream := &recordingStream{}
	e.agentMgr.Register(agent.ID.String(), "host", false, stream)

	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionAgentID = &agent.ID
		d.RetentionDaily = 7
	})
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "policy-pass"}
	if err := e.policies.Create(context.Background(), policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(context.Background(), &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	s := e.newScheduler(t)

	job, err := s.TriggerNow(context.Background(), dest.ID)
	if err != nil {
		t.Fatalf("TriggerNow: %v", err)
	}
	if job.Type != "retention" {
		t.Errorf("job.Type = %q, want %q", job.Type, "retention")
	}
	if job.PolicyID != nil {
		t.Errorf("job.PolicyID = %v, want nil", job.PolicyID)
	}

	tags, err := e.jobs.ListRetentionTagsByJob(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("ListRetentionTagsByJob: %v", err)
	}
	if len(tags) != 1 || tags[0].Tag != "policy:"+policy.ID.String() {
		t.Errorf("retention tags = %+v, want one tag %q", tags, "policy:"+policy.ID.String())
	}

	// A destination created without importing a repository only has the
	// password on its policies: the sweep must carry that one.
	if len(stream.sent) != 1 {
		t.Fatalf("assignments sent = %d, want 1", len(stream.sent))
	}
	var payload retentionSweepPayload
	if err := json.Unmarshal(stream.sent[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.RepoPassword != "policy-pass" {
		t.Errorf("payload repo password = %q, want the attached policy's", payload.RepoPassword)
	}
	// The default "policies" scope sends no repository-wide pass at all, so
	// an agent of any version sweeps exactly the policy tags.
	if payload.Repository != nil || bytes.Contains(stream.sent[0].Payload, []byte(`"repository"`)) {
		t.Errorf("payload carries a repository pass for the policies scope: %s", stream.sent[0].Payload)
	}

	if locks, err := e.dests.ListLocks(context.Background(), []uuid.UUID{dest.ID}); err != nil || len(locks) != 1 || locks[0].JobID != job.ID {
		t.Errorf("destination locks = %+v, %v; want only %s (busy gate should be held by the dispatched job)", locks, err, job.ID)
	}
}

func TestTriggerNow_DestinationBusy_Queues(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	agent := e.createAgent(t, "retention-agent")
	e.agentMgr.Register(agent.ID.String(), "host", false, &mockStream{})

	dest := e.createDestination(t, "d", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionAgentID = &agent.ID
	})
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "policy-pass"}
	if err := e.policies.Create(ctx, policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	// Simulate an in-flight backup already holding the destination (shared).
	holder := &db.Job{AgentID: agent.ID, Type: "backup", Status: "running"}
	if err := e.jobs.Create(ctx, holder); err != nil {
		t.Fatalf("create holder job: %v", err)
	}
	if acquired, err := e.dests.TryAcquireBusyAll(ctx, []uuid.UUID{dest.ID}, holder.ID, db.LockShared); err != nil || !acquired {
		t.Fatalf("TryAcquireBusy (holder): acquired=%v err=%v", acquired, err)
	}

	s := e.newScheduler(t)

	job, err := s.TriggerNow(ctx, dest.ID)
	if err != nil {
		t.Fatalf("TriggerNow on a busy destination: %v (want the sweep queued)", err)
	}
	got, err := e.jobs.GetByID(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Status != "waiting" {
		t.Errorf("job status = %q, want %q", got.Status, "waiting")
	}
	if tags, _ := e.jobs.ListRetentionTagsByJob(ctx, job.ID); len(tags) != 0 {
		t.Errorf("retention tags = %d, want none before the sweep starts", len(tags))
	}
	// The gate must still be held by the original holder, not stolen or cleared.
	if locks, err := e.dests.ListLocks(ctx, []uuid.UUID{dest.ID}); err != nil || len(locks) != 1 || locks[0].JobID != holder.ID {
		t.Errorf("destination locks = %+v, %v; want only %s (the original holder)", locks, err, holder.ID)
	}

	// A second trigger must not queue a duplicate sweep.
	if _, err := s.TriggerNow(ctx, dest.ID); err == nil {
		t.Error("second TriggerNow while a sweep is queued returned nil error, want one")
	}

	// The holder finishes: the queued sweep starts.
	if err := e.jobs.UpdateStatus(ctx, holder.ID, "succeeded", nil, nil, ""); err != nil {
		t.Fatalf("finish holder: %v", err)
	}
	e.queue.Drain(ctx)

	got, err = e.jobs.GetByID(ctx, job.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Status != "pending" {
		t.Errorf("job status after drain = %q, want %q (dispatched)", got.Status, "pending")
	}
	if tags, _ := e.jobs.ListRetentionTagsByJob(ctx, job.ID); len(tags) != 1 {
		t.Errorf("retention tags after drain = %d, want 1", len(tags))
	}
	if locks, err := e.dests.ListLocks(ctx, []uuid.UUID{dest.ID}); err != nil || len(locks) != 1 || locks[0].JobID != job.ID {
		t.Errorf("destination locks = %+v, %v; want only %s (held by the started sweep)", locks, err, job.ID)
	}
}

// TestEligible: a disabled destination is paused, so it gets no scheduled
// sweep; Run Retention Now (TriggerNow) does not go through eligible.
func TestEligible(t *testing.T) {
	base := db.Destination{Enabled: true, RetentionEnabled: true, RetentionSchedule: "0 3 * * *"}
	tests := []struct {
		name   string
		modify func(d *db.Destination)
		want   bool
	}{
		{"scheduled", func(d *db.Destination) {}, true},
		{"destination disabled", func(d *db.Destination) { d.Enabled = false }, false},
		{"retention off", func(d *db.Destination) { d.RetentionEnabled = false }, false},
		{"append-only", func(d *db.Destination) { d.AppendOnly = true }, false},
		{"no schedule", func(d *db.Destination) { d.RetentionSchedule = "" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := base
			tt.modify(&d)
			if got := eligible(&d); got != tt.want {
				t.Errorf("eligible = %v, want %v", got, tt.want)
			}
		})
	}
}

// adoptedDestination creates a destination whose repository was imported
// (its password is on the destination) with the repository retention scope,
// swept by agent.
func (e *testEnv) adoptedDestination(t *testing.T, agent *db.Agent) *db.Destination {
	t.Helper()
	return e.createDestination(t, "adopted", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionAgentID = &agent.ID
		d.RetentionDaily = 7
		d.RepoPassword = "imported-pass"
		d.RetentionScope = retention.ScopeRepository
		d.RetentionGroupBy = retention.GroupByHostPaths
		d.RetentionHosts = `["old-host"]`
		d.RetentionTags = `["legacy"]`
	})
}

// TestTriggerNow_RepositoryScope sweeps a destination adopted from an
// imported repository with no policy attached yet: the sweep is the
// repository-wide pass alone, with its own result row.
func TestTriggerNow_RepositoryScope(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	agent := &db.Agent{Name: "retention-agent", Status: "offline", RepositoryRetentionAvailable: true}
	if err := e.agents.Create(ctx, agent); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	stream := &recordingStream{}
	e.agentMgr.Register(agent.ID.String(), "host", false, stream)
	dest := e.adoptedDestination(t, agent)

	s := e.newScheduler(t)
	job, err := s.TriggerNow(ctx, dest.ID)
	if err != nil {
		t.Fatalf("TriggerNow: %v", err)
	}

	rows, err := e.jobs.ListRetentionTagsByJob(ctx, job.ID)
	if err != nil {
		t.Fatalf("ListRetentionTagsByJob: %v", err)
	}
	if len(rows) != 1 || rows[0].Tag != "repository:host,paths" {
		t.Errorf("retention rows = %+v, want one row %q", rows, "repository:host,paths")
	}

	if len(stream.sent) != 1 {
		t.Fatalf("assignments sent = %d, want 1", len(stream.sent))
	}
	var payload retentionSweepPayload
	if err := json.Unmarshal(stream.sent[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	want := &retention.RepositorySweep{GroupBy: retention.GroupByHostPaths, Hosts: []string{"old-host"}, Tags: []string{"legacy"}}
	if !reflect.DeepEqual(payload.Repository, want) {
		t.Errorf("payload repository = %+v, want %+v", payload.Repository, want)
	}
	if len(payload.Tags) != 0 || payload.RepoPassword != "imported-pass" || payload.Retention.Daily != 7 {
		t.Errorf("payload tags %v, password %q, daily %d; want no tags, the destination's password, daily 7",
			payload.Tags, payload.RepoPassword, payload.Retention.Daily)
	}
}

// TestTriggerNow_RepositoryScope_WithPolicies runs the per-policy tags first
// and the repository-wide pass last, each with its own result row.
func TestTriggerNow_RepositoryScope_WithPolicies(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	agent := &db.Agent{Name: "retention-agent", Status: "offline", RepositoryRetentionAvailable: true}
	if err := e.agents.Create(ctx, agent); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	stream := &recordingStream{}
	e.agentMgr.Register(agent.ID.String(), "host", false, stream)
	dest := e.adoptedDestination(t, agent)
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "imported-pass"}
	if err := e.policies.Create(ctx, policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	job, err := e.newScheduler(t).TriggerNow(ctx, dest.ID)
	if err != nil {
		t.Fatalf("TriggerNow: %v", err)
	}
	rows, _ := e.jobs.ListRetentionTagsByJob(ctx, job.ID)
	got := make([]string, len(rows))
	for i, r := range rows {
		got[i] = r.Tag
	}
	sort.Strings(got)
	if want := []string{"policy:" + policy.ID.String(), "repository:host,paths"}; !reflect.DeepEqual(got, want) {
		t.Errorf("retention rows = %v, want %v", got, want)
	}
	var payload retentionSweepPayload
	if err := json.Unmarshal(stream.sent[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if len(payload.Tags) != 1 || payload.Repository == nil {
		t.Errorf("payload tags %v, repository %+v; want the policy tag and the repository pass", payload.Tags, payload.Repository)
	}
}

// TestTriggerNow_RepositoryScope_AgentWithoutCapability refuses the sweep
// rather than send it to an agent that would skip the repository pass and
// report a success.
func TestTriggerNow_RepositoryScope_AgentWithoutCapability(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	agent := e.createAgent(t, "old-agent")
	stream := &recordingStream{}
	e.agentMgr.Register(agent.ID.String(), "host", false, stream)
	dest := e.adoptedDestination(t, agent)

	_, err := e.newScheduler(t).TriggerNow(ctx, dest.ID)
	if err == nil || !strings.Contains(err.Error(), "does not support it") {
		t.Fatalf("TriggerNow error = %v, want the agent refused", err)
	}
	if _, total, _ := e.jobs.List(ctx, repositories.ListOptions{Limit: 10}); total != 0 || len(stream.sent) != 0 {
		t.Errorf("jobs created = %d, assignments sent = %d; want none", total, len(stream.sent))
	}
}
