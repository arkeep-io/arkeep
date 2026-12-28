package agentmanager

import (
	"context"
	"testing"
	"time"

	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// startVolumeList registers agent-1 and starts a RequestVolumeList, returning
// the correlation ID the agent was sent and the request's result.
func startVolumeList(t *testing.T, mgr *Manager) (string, <-chan VolumeListResult) {
	t.Helper()
	stream := &captureStream{sent: make(chan *proto.JobAssignment, 1)}
	mgr.Register("agent-1", "host1", false, stream)

	results := make(chan VolumeListResult, 1)
	go func() {
		res, err := mgr.RequestVolumeList(context.Background(), "agent-1", "corr-1")
		if err != nil {
			t.Errorf("RequestVolumeList: %v", err)
		}
		results <- res
	}()

	select {
	case a := <-stream.sent:
		return a.JobId, results
	case <-time.After(time.Second):
		t.Fatal("no volume list assignment was sent to the agent")
		return "", nil
	}
}

// TestDeliverVolumeList_DuplicateDoesNotBlock guards against a repeated report
// blocking the gRPC handler forever on the waiter's one-slot channel.
func TestDeliverVolumeList_DuplicateDoesNotBlock(t *testing.T) {
	mgr := newTestManager()
	corrID, results := startVolumeList(t, mgr)

	report := &proto.VolumeListReport{AgentId: "agent-1", CorrelationId: corrID, Error: "first"}
	done := make(chan struct{})
	go func() {
		mgr.DeliverVolumeList(report)
		mgr.DeliverVolumeList(report)
		mgr.DeliverVolumeList(report)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("DeliverVolumeList blocked on a duplicate report")
	}

	if got := <-results; got.Err != "first" {
		t.Errorf("result Err = %q, want %q", got.Err, "first")
	}
}

// TestDeliverVolumeList_IgnoresOtherAgent guards against an agent answering a
// request that was sent to a different agent.
func TestDeliverVolumeList_IgnoresOtherAgent(t *testing.T) {
	mgr := newTestManager()
	corrID, results := startVolumeList(t, mgr)

	mgr.DeliverVolumeList(&proto.VolumeListReport{AgentId: "agent-2", CorrelationId: corrID, Error: "spoofed"})
	mgr.DeliverVolumeList(&proto.VolumeListReport{AgentId: "agent-1", CorrelationId: corrID, Error: "genuine"})

	if got := <-results; got.Err != "genuine" {
		t.Errorf("result Err = %q, want %q: the report from agent-2 was accepted", got.Err, "genuine")
	}
}

// TestDeliverSnapshotBrowseAndImport_IgnoreOtherAgent checks the same rule on
// the other two request kinds, with a pending entry registered directly.
func TestDeliverSnapshotBrowseAndImport_IgnoreOtherAgent(t *testing.T) {
	mgr := newTestManager()

	browse := make(chan SnapshotBrowseResult, 1)
	imp := make(chan SnapshotImportResult, 1)
	mgr.pendingSnapshotBrowses["b"] = pendingCall[SnapshotBrowseResult]{agentID: "agent-1", ch: browse}
	mgr.pendingSnapshotImports["i"] = pendingCall[SnapshotImportResult]{agentID: "agent-1", ch: imp}

	mgr.DeliverSnapshotBrowse(&proto.SnapshotBrowseReport{AgentId: "agent-2", CorrelationId: "b"})
	mgr.DeliverSnapshotImport(&proto.SnapshotImportReport{AgentId: "agent-2", CorrelationId: "i"})

	if len(browse) != 0 || len(imp) != 0 {
		t.Fatalf("a report from agent-2 was delivered to agent-1's waiter (browse=%d, import=%d)", len(browse), len(imp))
	}

	mgr.DeliverSnapshotBrowse(&proto.SnapshotBrowseReport{AgentId: "agent-1", CorrelationId: "b"})
	mgr.DeliverSnapshotBrowse(&proto.SnapshotBrowseReport{AgentId: "agent-1", CorrelationId: "b"})
	mgr.DeliverSnapshotImport(&proto.SnapshotImportReport{AgentId: "agent-1", CorrelationId: "i"})
	mgr.DeliverSnapshotImport(&proto.SnapshotImportReport{AgentId: "agent-1", CorrelationId: "i"})

	if len(browse) != 1 || len(imp) != 1 {
		t.Errorf("genuine reports delivered: browse=%d, import=%d, want 1 each", len(browse), len(imp))
	}
}

// TestRequestForgetPreview sends the preview request on the agent's stream and
// returns the report the same agent delivers for it, ignoring one from
// another agent.
func TestRequestForgetPreview(t *testing.T) {
	mgr := newTestManager()
	stream := &captureStream{sent: make(chan *proto.JobAssignment, 1)}
	mgr.Register("agent-1", "host1", false, stream)

	results := make(chan ForgetPreviewResult, 1)
	go func() {
		res, err := mgr.RequestForgetPreview(context.Background(), "agent-1", "corr-1", []byte(`{}`))
		if err != nil {
			t.Errorf("RequestForgetPreview: %v", err)
		}
		results <- res
	}()

	var a *proto.JobAssignment
	select {
	case a = <-stream.sent:
	case <-time.After(time.Second):
		t.Fatal("no forget preview assignment was sent to the agent")
	}
	if a.Type != proto.JobType_JOB_TYPE_FORGET_PREVIEW || a.JobId != "corr-1" || string(a.Payload) != `{}` {
		t.Fatalf("assignment = %v %q %q, want FORGET_PREVIEW corr-1 {}", a.Type, a.JobId, a.Payload)
	}

	mgr.DeliverForgetPreview(&proto.ForgetPreviewReport{AgentId: "agent-2", CorrelationId: "corr-1", Error: "spoofed"})
	group := &proto.ForgetPreviewGroup{Host: "helios", KeepCount: 1, RemoveCount: 2}
	mgr.DeliverForgetPreview(&proto.ForgetPreviewReport{AgentId: "agent-1", CorrelationId: "corr-1",
		Groups: []*proto.ForgetPreviewGroup{group}, Truncated: true})
	mgr.DeliverForgetPreview(&proto.ForgetPreviewReport{AgentId: "agent-1", CorrelationId: "corr-1", Error: "duplicate"})

	got := <-results
	if got.Err != "" || !got.Truncated || len(got.Groups) != 1 || got.Groups[0].Host != "helios" {
		t.Errorf("result = %+v, want the genuine report", got)
	}
}

func TestRequestForgetPreview_AgentNotConnected(t *testing.T) {
	mgr := newTestManager()
	if _, err := mgr.RequestForgetPreview(context.Background(), "nobody", "corr", nil); err != ErrAgentNotConnected {
		t.Fatalf("err = %v, want ErrAgentNotConnected", err)
	}
}
