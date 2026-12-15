package agentmanager

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc/metadata"

	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// mockStream is a minimal proto.AgentService_StreamJobsServer that satisfies
// the interface for tests that only exercise registration and counting —
// no job dispatching takes place.
type mockStream struct{}

func (m *mockStream) Send(_ *proto.JobAssignment) error { return nil }
func (m *mockStream) SetHeader(_ metadata.MD) error     { return nil }
func (m *mockStream) SendHeader(_ metadata.MD) error    { return nil }
func (m *mockStream) SetTrailer(_ metadata.MD)          {}
func (m *mockStream) Context() context.Context          { return context.Background() }
func (m *mockStream) SendMsg(_ any) error               { return nil }
func (m *mockStream) RecvMsg(_ any) error               { return nil }

func newTestManager() *Manager {
	return New(zap.NewNop())
}

func TestRegister_AddsAgent(t *testing.T) {
	mgr := newTestManager()
	mgr.Register("agent-1", "host1", false, &mockStream{})

	if !mgr.IsConnected("agent-1") {
		t.Error("expected agent-1 to be connected")
	}
	if got := mgr.ConnectedAgentsCount(); got != 1 {
		t.Errorf("ConnectedAgentsCount() = %d, want 1", got)
	}
}

func TestDeregister_RemovesAgent(t *testing.T) {
	mgr := newTestManager()
	session := mgr.Register("agent-1", "host1", false, &mockStream{})

	if !mgr.Deregister("agent-1", session) {
		t.Error("Deregister returned false for the current session, want true")
	}
	if mgr.IsConnected("agent-1") {
		t.Error("expected agent-1 to be disconnected after Deregister")
	}
	if got := mgr.ConnectedAgentsCount(); got != 0 {
		t.Errorf("ConnectedAgentsCount() = %d, want 0", got)
	}
}

func TestRegister_ReplacesExistingConnection(t *testing.T) {
	mgr := newTestManager()
	mgr.Register("agent-1", "host1", false, &mockStream{})
	mgr.Register("agent-1", "host1", true, &mockStream{})

	if got := mgr.ConnectedAgentsCount(); got != 1 {
		t.Errorf("ConnectedAgentsCount() = %d after duplicate register, want 1", got)
	}
}

// TestDeregister_IgnoresSupersededSession covers the laptop-wake ordering: the
// agent has already reconnected when the previous stream's context finally
// expires. That late teardown must not remove the live connection.
func TestDeregister_IgnoresSupersededSession(t *testing.T) {
	mgr := newTestManager()
	stale := mgr.Register("agent-1", "host1", false, &mockStream{})
	live := mgr.Register("agent-1", "host1", false, &mockStream{})

	if stale == live {
		t.Fatalf("Register handed out the same token twice (%d): sessions cannot be told apart", stale)
	}
	if mgr.Deregister("agent-1", stale) {
		t.Error("Deregister returned true for a superseded session, want false")
	}
	if !mgr.IsConnected("agent-1") {
		t.Error("the live agent was removed by the teardown of a superseded session")
	}

	// The live session can still deregister itself.
	if !mgr.Deregister("agent-1", live) {
		t.Error("Deregister returned false for the live session, want true")
	}
	if mgr.IsConnected("agent-1") {
		t.Error("expected agent-1 to be disconnected after the live session tore down")
	}
}

// TestDeregister_UnknownAgent guards the branch where nothing is registered.
func TestDeregister_UnknownAgent(t *testing.T) {
	mgr := newTestManager()
	if mgr.Deregister("agent-does-not-exist", 1) {
		t.Error("Deregister returned true for an unregistered agent, want false")
	}
}

// TestDeregisterStale_RemovesGenuinelyStaleAgent covers the heartbeat
// watchdog's normal case: the connection already existed when the sweep
// started deciding to remove it.
func TestDeregisterStale_RemovesGenuinelyStaleAgent(t *testing.T) {
	mgr := newTestManager()
	mgr.Register("agent-1", "host1", false, &mockStream{})

	sweepStart := time.Now().UTC()
	if !mgr.DeregisterStale("agent-1", sweepStart) {
		t.Error("DeregisterStale returned false for a connection older than sweepStart, want true")
	}
	if mgr.IsConnected("agent-1") {
		t.Error("expected agent-1 to be disconnected after DeregisterStale")
	}
}

// TestDeregisterStale_IgnoresReconnectedAgent is the race this method exists
// for: the agent reconnects after the watchdog captured sweepStart but before
// it calls DeregisterStale. That fresh connection must survive.
func TestDeregisterStale_IgnoresReconnectedAgent(t *testing.T) {
	mgr := newTestManager()
	sweepStart := time.Now().UTC()
	mgr.Register("agent-1", "host1", false, &mockStream{})

	if mgr.DeregisterStale("agent-1", sweepStart) {
		t.Error("DeregisterStale returned true for a connection newer than sweepStart, want false")
	}
	if !mgr.IsConnected("agent-1") {
		t.Error("the freshly reconnected agent was removed by a stale sweep decision")
	}
}

// TestDeregisterStale_UnknownAgent guards the branch where nothing is registered.
func TestDeregisterStale_UnknownAgent(t *testing.T) {
	mgr := newTestManager()
	if mgr.DeregisterStale("agent-does-not-exist", time.Now().UTC()) {
		t.Error("DeregisterStale returned true for an unregistered agent, want false")
	}
}

func TestConnectedAgents_ReturnsSnapshot(t *testing.T) {
	mgr := newTestManager()
	mgr.Register("agent-1", "host1", false, &mockStream{})
	mgr.Register("agent-2", "host2", true, &mockStream{})

	agents := mgr.ConnectedAgents()
	if len(agents) != 2 {
		t.Fatalf("ConnectedAgents() returned %d agents, want 2", len(agents))
	}

	// Mutating the returned slice must not affect the registry.
	agents[0] = nil
	if got := mgr.ConnectedAgentsCount(); got != 2 {
		t.Errorf("mutating the snapshot changed registry count to %d, want 2", got)
	}
}

// TestDeregisterStale_ClosesStream: the watchdog's removal must end the
// stream it removes, or the agent keeps a stream nothing is dispatched to
// while its heartbeats show it online.
func TestDeregisterStale_ClosesStream(t *testing.T) {
	mgr := newTestManager()
	closed := false
	mgr.RegisterStream("agent-1", "host1", false, &mockStream{}, func() { closed = true })

	if !mgr.DeregisterStale("agent-1", time.Now().Add(time.Second)) {
		t.Fatal("DeregisterStale returned false for a connection older than the sweep")
	}
	if !closed {
		t.Error("the stale connection's stream was not closed")
	}
}

// TestDeregisterStale_KeepsNewerStreamOpen: a connection made after the sweep
// started is left alone, stream included.
func TestDeregisterStale_KeepsNewerStreamOpen(t *testing.T) {
	mgr := newTestManager()
	closed := false
	before := time.Now().Add(-time.Second)
	mgr.RegisterStream("agent-1", "host1", false, &mockStream{}, func() { closed = true })

	if mgr.DeregisterStale("agent-1", before) {
		t.Fatal("DeregisterStale removed a connection made after the sweep started")
	}
	if closed {
		t.Error("the live connection's stream was closed")
	}
}

// TestRegisterStream_ClosesReplacedStream: a newer connection from the same
// agent ends the stream of the one it replaces, and only that one.
func TestRegisterStream_ClosesReplacedStream(t *testing.T) {
	mgr := newTestManager()
	oldClosed, newClosed := false, false
	mgr.RegisterStream("agent-1", "host1", false, &mockStream{}, func() { oldClosed = true })
	mgr.RegisterStream("agent-1", "host1", false, &mockStream{}, func() { newClosed = true })

	if !oldClosed {
		t.Error("the replaced connection's stream was not closed")
	}
	if newClosed {
		t.Error("the new connection's stream was closed")
	}
	if !mgr.IsConnected("agent-1") {
		t.Error("the new connection is not registered")
	}
}
