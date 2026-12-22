package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// Secrets of the maintenance credential set, which a backup must never carry
// (ADR 0030). Each one is searched for in the raw payload bytes, so no field,
// present or future, can carry it unnoticed.
var maintenanceSecrets = []string{"MAINTENANCEKEY", "maintenance-secret", "maintenance-user", "maintenance-pass", "maintenance.example.com"}

// TestBackupPayload_NeverCarriesMaintenanceCredentials is the core guarantee of
// ADR 0030: whatever the destination type and whoever the maintenance agent
// is, a backup job's payload holds the backup credentials and nothing of the
// maintenance credentials.
func TestBackupPayload_NeverCarriesMaintenanceCredentials(t *testing.T) {
	tests := []struct {
		name        string
		dest        db.Destination
		wantEnv     map[string]string
		wantRepoURL string
	}{
		{
			name: "s3",
			dest: db.Destination{
				Type:                   "s3",
				Config:                 `{"bucket":"b","endpoint":"s3.example.com"}`,
				Credentials:            `{"access_key":"BACKUPKEY","secret_key":"backup-secret"}`,
				MaintenanceCredentials: `{"access_key":"MAINTENANCEKEY","secret_key":"maintenance-secret"}`,
			},
			wantEnv:     map[string]string{"AWS_ACCESS_KEY_ID": "BACKUPKEY", "AWS_SECRET_ACCESS_KEY": "backup-secret"},
			wantRepoURL: "s3:s3.example.com/b/",
		},
		{
			name: "rest with its own maintenance server",
			dest: db.Destination{
				Type:                   "rest",
				Config:                 `{"url":"https://rest.example.com:8000/repo"}`,
				Credentials:            `{"user":"backup-user","password":"backup-pass"}`,
				MaintenanceCredentials: `{"user":"maintenance-user","password":"maintenance-pass","url":"https://maintenance.example.com/repo"}`,
			},
			wantEnv:     map[string]string{"RESTIC_REST_USERNAME": "backup-user", "RESTIC_REST_PASSWORD": "backup-pass"},
			wantRepoURL: "rest:https://rest.example.com:8000/repo",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := newQueueFixture(t)
			dest := tt.dest
			dest.Name = "dest"
			dest.Enabled = true
			// The backup agent is the maintenance agent too: it still gets the
			// backup credentials for its backups.
			dest.RetentionAgentID = &q.f.agentID
			if err := q.s.dests.Create(context.Background(), &dest); err != nil {
				t.Fatalf("create destination: %v", err)
			}

			q.dispatch(&dest)

			payloads := q.stream.sentPayloads()
			if len(payloads) != 1 {
				t.Fatalf("payloads sent = %d, want 1 backup", len(payloads))
			}
			for _, secret := range maintenanceSecrets {
				if bytes.Contains(payloads[0], []byte(secret)) {
					t.Errorf("backup payload contains %q from the maintenance credentials", secret)
				}
			}
			var payload backupPayload
			if err := json.Unmarshal(payloads[0], &payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if len(payload.Destinations) != 1 {
				t.Fatalf("payload destinations = %d, want 1", len(payload.Destinations))
			}
			got := payload.Destinations[0]
			for k, v := range tt.wantEnv {
				if got.Env[k] != v {
					t.Errorf("env[%s] = %q, want the backup credentials' %q", k, got.Env[k], v)
				}
			}
			if got.Credentials != string(tt.dest.Credentials) {
				t.Errorf("credentials = %q, want the backup credentials", got.Credentials)
			}
			if got.RepoURL != tt.wantRepoURL {
				t.Errorf("repo URL = %q, want %q", got.RepoURL, tt.wantRepoURL)
			}
		})
	}
}
