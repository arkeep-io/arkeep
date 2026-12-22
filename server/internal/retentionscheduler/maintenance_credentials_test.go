package retentionscheduler

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// TestRetentionSweep_MaintenanceCredentials checks which credentials a retention sweep receives
// (ADR 0030): the maintenance credentials when the destination has them,
// otherwise the destination's credentials, exactly as before.
func TestRetentionSweep_MaintenanceCredentials(t *testing.T) {
	const (
		backup      = `{"access_key":"BACKUPKEY","secret_key":"backup-secret"}`
		maintenance = `{"access_key":"MAINTENANCEKEY","secret_key":"maintenance-secret"}`
	)
	tests := []struct {
		name        string
		maintenance string
		wantKey     string
		wantSecret  string
		wantCreds   string
	}{
		{"without maintenance credentials", "", "BACKUPKEY", "backup-secret", backup},
		{"with maintenance credentials", maintenance, "MAINTENANCEKEY", "maintenance-secret", maintenance},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			e := newTestEnv(t)
			agent := e.createAgent(t, "maintenance-agent")
			stream := &recordingStream{}
			e.agentMgr.Register(agent.ID.String(), "host", false, stream)

			dest := e.createDestination(t, "d", func(d *db.Destination) {
				d.Type = "s3"
				d.Config = `{"bucket":"b","endpoint":"s3.example.com"}`
				d.Credentials = backup
				d.MaintenanceCredentials = db.EncryptedString(tt.maintenance)
				d.RetentionAgentID = &agent.ID
				d.RetentionEnabled = true
				d.RetentionDaily = 7
			})
			policy := &db.Policy{Name: "p", AgentID: agent.ID, Schedule: "@daily", Sources: `[{"type":"directory","path":"/data"}]`, RepoPassword: "policy-pass"}
			if err := e.policies.Create(ctx, policy); err != nil {
				t.Fatalf("create policy: %v", err)
			}
			if err := e.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
				t.Fatalf("attach policy: %v", err)
			}

			if _, err := e.newScheduler(t).TriggerNow(ctx, dest.ID); err != nil {
				t.Fatalf("TriggerNow: %v", err)
			}
			if len(stream.sent) != 1 {
				t.Fatalf("assignments sent = %d, want 1", len(stream.sent))
			}
			var p retentionSweepPayload
			if err := json.Unmarshal(stream.sent[0].Payload, &p); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			env := p.Destination.Env
			if env["AWS_ACCESS_KEY_ID"] != tt.wantKey || env["AWS_SECRET_ACCESS_KEY"] != tt.wantSecret {
				t.Errorf("env = %v, want key %s", env, tt.wantKey)
			}
			if p.Destination.Credentials != tt.wantCreds {
				t.Errorf("credentials = %q, want %q", p.Destination.Credentials, tt.wantCreds)
			}
		})
	}
}
