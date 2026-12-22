package repairs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/shared/repair"
)

// TestStart_MaintenanceCredentials checks that a repair receives the
// destination's maintenance credentials when it has them, otherwise its
// credentials, exactly as before (ADR 0030).
func TestStart_MaintenanceCredentials(t *testing.T) {
	const (
		backup      = `{"user":"backup","password":"backup-pass"}`
		maintenance = `{"user":"admin","password":"admin-pass","url":"https://rest.example.com:8001/repo"}`
	)
	tests := []struct {
		name        string
		maintenance string
		wantUser    string
		wantRepoURL string
	}{
		{"without maintenance credentials", "", "backup", "rest:https://rest.example.com:8000/repo"},
		{"with maintenance credentials", maintenance, "admin", "rest:https://rest.example.com:8001/repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.dest.Type = "rest"
			e.dest.Config = `{"url":"https://rest.example.com:8000/repo"}`
			e.dest.Credentials = backup
			e.dest.MaintenanceCredentials = db.EncryptedString(tt.maintenance)
			if err := e.dests.Update(context.Background(), e.dest); err != nil {
				t.Fatal(err)
			}

			if _, err := e.svc.Start(context.Background(), e.dest.ID, repair.Params{Action: repair.Unlock}, "admin@example.com"); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if len(e.agents.sent) != 1 {
				t.Fatalf("sent = %d assignments, want 1", len(e.agents.sent))
			}
			var payload repairPayload
			if err := json.Unmarshal(e.agents.sent[0].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if got := payload.Destination.Env["RESTIC_REST_USERNAME"]; got != tt.wantUser {
				t.Errorf("rest user = %q, want %q", got, tt.wantUser)
			}
			if payload.Destination.RepoURL != tt.wantRepoURL {
				t.Errorf("repo URL = %q, want %q", payload.Destination.RepoURL, tt.wantRepoURL)
			}
		})
	}
}
