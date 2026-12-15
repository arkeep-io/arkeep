package integration_test

import (
	"context"
	"testing"
	"time"

	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// TestStaleConnection_StreamClosedAndNotShownOnline covers an agent the
// watchdog declared stale while its stream was still open (a stall rather
// than a lost connection). Before the fix the stream stayed open, the
// agent's next heartbeat marked it online again, and every dispatch to it
// failed with "not connected" until the agent was restarted.
func TestStaleConnection_StreamClosedAndNotShownOnline(t *testing.T) {
	ts := newTestServer(t)
	agent := newFakeAgent(t, ts.addr)
	agentID := agent.register(t)
	id := mustParseUUID(t, agentID)

	received, cancelStream := agent.openStream(t)
	defer cancelStream()
	pollUntil(t, 3*time.Second, func() bool { return ts.agentMgr.IsConnected(agentID) })

	// What the watchdog does: mark the agent offline, then remove it from the
	// registry.
	if err := ts.agentRepo.UpdateStatus(context.Background(), id, "offline", time.Now().UTC()); err != nil {
		t.Fatalf("mark offline: %v", err)
	}
	if !ts.agentMgr.DeregisterStale(agentID, time.Now().Add(time.Second)) {
		t.Fatal("DeregisterStale did not remove the connection")
	}

	// The server ends the stream, so a real agent reconnects.
	select {
	case _, open := <-received:
		if open {
			t.Fatal("received a job instead of the end of the stream")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream of the stale connection is still open")
	}

	// A heartbeat without a stream does not show the agent online again.
	if _, err := agent.client.Heartbeat(context.Background(), &proto.HeartbeatRequest{AgentId: agentID}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	record, err := ts.agentRepo.GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if record.Status != "offline" {
		t.Errorf("status after a heartbeat without a stream = %q, want offline", record.Status)
	}

	// Reconnecting brings it back, in the registry and in the database.
	_, cancelNew := agent.openStream(t)
	defer cancelNew()
	waitForAgentStatus(t, ts.agentRepo, agentID, "online")
	pollUntil(t, 3*time.Second, func() bool { return ts.agentMgr.IsConnected(agentID) })
}
