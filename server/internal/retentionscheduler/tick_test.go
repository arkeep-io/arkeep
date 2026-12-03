package retentionscheduler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/healthcheck"
)

// TestTick_SkippedRunPingsFail checks that a scheduled retention that cannot run
// pings /fail on the destination's Healthchecks check at once, and that one
// skipped because the same work is already queued or running does not.
func TestTick_SkippedRunPingsFail(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)

	var mu sync.Mutex
	var pings []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		pings = append(pings, r.URL.Path+" "+string(body))
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := pings
		pings = nil
		return out
	}

	agent := e.createAgent(t, "maintenance-agent")
	dest := e.createDestination(t, "nas", func(d *db.Destination) {
		d.RetentionEnabled = true
		d.RetentionSchedule = "0 4 * * *"
		d.RetentionDaily = 7
		d.RetentionAgentID = &agent.ID
		d.RetentionHealthcheckURL = srv.URL + "/hc"
	})
	policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "policy-pass"}
	if err := e.policies.Create(ctx, policy); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	if err := e.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
		t.Fatalf("attach policy: %v", err)
	}

	s := e.newScheduler(t)
	s.SetPinger(healthcheck.NewPinger(e.jobs, e.policies, e.dests, zap.NewNop()))

	// The maintenance agent is offline: nothing runs, the check is told.
	s.tick(ctx, dest.ID)
	got := take()
	if len(got) != 1 || !strings.HasPrefix(got[0], "/hc/fail Arkeep retention skipped\ndestination: nas\nreason: ") ||
		!strings.Contains(got[0], "is not connected") {
		t.Fatalf("pings after a tick with the agent offline = %q, want one /fail naming the reason", got)
	}

	// Online: the first tick starts a job (its own pings come from its
	// status reports), the second finds it in flight, which is no failure.
	e.agentMgr.Register(agent.ID.String(), "host", false, &mockStream{})
	s.tick(ctx, dest.ID)
	s.tick(ctx, dest.ID)
	if got := take(); len(got) != 0 {
		t.Errorf("pings with a retention in flight = %q, want none", got)
	}
}
