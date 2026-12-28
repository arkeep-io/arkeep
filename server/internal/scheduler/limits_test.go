package scheduler

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"google.golang.org/grpc"

	"github.com/arkeep-io/arkeep/server/internal/db"
	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// payloadStream is the StreamJobs stream of an in-process agent that keeps
// the payload of every job it is sent.
type payloadStream struct {
	grpc.ServerStream
	mu       sync.Mutex
	payloads [][]byte
}

func (p *payloadStream) Send(a *proto.JobAssignment) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.payloads = append(p.payloads, a.Payload)
	return nil
}

func (p *payloadStream) sent() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte(nil), p.payloads...)
}

// TestBackupPayload_RateLimits verifies a policy's transfer rate limits are
// sent to the agent in the backup payload, and left out of it when unset so
// the agent keeps its own default.
func TestBackupPayload_RateLimits(t *testing.T) {
	tests := []struct {
		name     string
		up, down int
		wantUp   int
		wantDown int
		inJSON   bool // whether the keys appear in the payload at all
	}{
		{name: "unset"},
		{name: "set", up: 512, down: 10240, wantUp: 512, wantDown: 10240, inJSON: true},
		{name: "negative value from outside the API is dropped", up: -1, down: 64, wantDown: 64},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, gdb, policies, jobs := newTestScheduler(t)
			f := newResumeFixture(t, gdb, policies, jobs)
			ctx := context.Background()
			if err := gdb.Model(f.policy).Updates(map[string]any{
				"sources":            `[{"type":"directory","path":"/data"}]`,
				"limit_upload_kib":   tt.up,
				"limit_download_kib": tt.down,
			}).Error; err != nil {
				t.Fatalf("update policy: %v", err)
			}
			dest := &db.Destination{Name: "dest", Type: "s3", Config: `{"endpoint":"s3.example.com","bucket":"b"}`, Enabled: true}
			if err := s.dests.Create(ctx, dest); err != nil {
				t.Fatalf("create destination: %v", err)
			}
			if err := policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: f.policy.ID, DestinationID: dest.ID}); err != nil {
				t.Fatalf("attach destination: %v", err)
			}
			stream := &payloadStream{}
			s.agentMgr.Register(f.agentID.String(), "test-host", false, stream)

			if _, err := s.TriggerNow(ctx, f.policy.ID); err != nil {
				t.Fatalf("TriggerNow: %v", err)
			}

			sent := stream.sent()
			if len(sent) != 1 {
				t.Fatalf("agent was sent %d jobs, want 1", len(sent))
			}
			raw := map[string]json.RawMessage{}
			if err := json.Unmarshal(sent[0], &raw); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			if _, ok := raw["limit_upload_kib"]; ok != tt.inJSON {
				t.Errorf("payload has limit_upload_kib: %v, want %v", ok, tt.inJSON)
			}
			var got backupPayload
			if err := json.Unmarshal(sent[0], &got); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			if got.LimitUploadKiB != tt.wantUp || got.LimitDownloadKiB != tt.wantDown {
				t.Errorf("payload limits = %d/%d, want %d/%d",
					got.LimitUploadKiB, got.LimitDownloadKiB, tt.wantUp, tt.wantDown)
			}
		})
	}
}
