package notification

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// TestNotifyStale checks the staleness notifications as every channel gets
// them: the in-app notification, the webhook (type, text and payload) and a
// provider, which sends a breach with the job_failure priority and its end
// with the job_success one.
func TestNotifyStale(t *testing.T) {
	ctx := context.Background()
	policyID := uuid.Must(uuid.NewV7())
	destID := uuid.Must(uuid.NewV7())
	last := time.Date(2026, 12, 1, 3, 4, 5, 0, time.UTC)

	tests := []struct {
		name         string
		subject      StaleSubject
		resolved     bool
		wantType     string
		wantTitle    string
		wantInBody   string
		wantPayload  map[string]any
		wantPriority float64
	}{
		{
			name:       "policy breach",
			subject:    StaleSubject{Kind: db.StaleKindBackup, ID: policyID, Name: "nightly", Limit: 48 * time.Hour, LastSuccessAt: &last},
			wantType:   EventPolicyStale,
			wantTitle:  "Backup overdue: nightly",
			wantInBody: `The backup of policy "nightly" has not succeeded for more than 48 hours: the last success was at 2026-12-01T03:04:05Z.`,
			wantPayload: map[string]any{
				"policy_id": policyID.String(), "policy_name": "nightly",
				"stale_after_hours": float64(48), "last_success_at": "2026-12-01T03:04:05Z",
			},
			wantPriority: 9,
		},
		{
			name:       "retention breach, never succeeded",
			subject:    StaleSubject{Kind: db.StaleKindRetention, ID: destID, Name: "nas", Limit: 30 * time.Hour},
			wantType:   EventDestinationMaintenanceStale,
			wantTitle:  "Retention overdue: nas",
			wantInBody: "it has never succeeded",
			wantPayload: map[string]any{
				"destination_id": destID.String(), "destination_name": "nas", "operation": "retention",
				"stale_after_hours": float64(30), "last_success_at": "",
			},
			wantPriority: 9,
		},
		{
			name:       "check recovered",
			subject:    StaleSubject{Kind: db.StaleKindCheck, ID: destID, Name: "nas", Limit: 336 * time.Hour, LastSuccessAt: &last},
			resolved:   true,
			wantType:   EventDestinationMaintenanceStaleResolved,
			wantTitle:  "Integrity check back on schedule: nas",
			wantInBody: "is no longer overdue: it last succeeded at 2026-12-01T03:04:05Z.",
			wantPayload: map[string]any{
				"destination_id": destID.String(), "destination_name": "nas", "operation": "check",
				"stale_after_hours": float64(336), "last_success_at": "2026-12-01T03:04:05Z",
			},
			wantPriority: 2,
		},
		{
			name:         "policy recovered",
			subject:      StaleSubject{Kind: db.StaleKindBackup, ID: policyID, Name: "nightly", Limit: 48 * time.Hour, LastSuccessAt: &last},
			resolved:     true,
			wantType:     EventPolicyStaleResolved,
			wantTitle:    "Backup back on schedule: nightly",
			wantInBody:   `The backup of policy "nightly" is no longer overdue`,
			wantPriority: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, gdb := newTestService(t)
			users := repositories.NewUserRepository(gdb)
			notifs := repositories.NewNotificationRepository(gdb)

			var mu sync.Mutex
			var webhooks []webhookPayload
			hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p webhookPayload
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				webhooks = append(webhooks, p)
				mu.Unlock()
			}))
			t.Cleanup(hook.Close)
			var priorities []float64
			gotify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Priority float64 `json:"priority"`
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &body)
				mu.Lock()
				priorities = append(priorities, body.Priority)
				mu.Unlock()
				_, _ = w.Write([]byte(`{"id":1}`))
			}))
			t.Cleanup(gotify.Close)

			admin := &db.User{Email: "admin@test.local", DisplayName: "Admin", Role: "admin", IsActive: true}
			if err := users.Create(ctx, admin); err != nil {
				t.Fatalf("create admin: %v", err)
			}
			setSettings(t, repositories.NewSettingsRepository(gdb), map[string]string{
				KeyWebhookURL: hook.URL, KeyWebhookEnabled: "true", KeyEmailEnabled: "false",
			})
			provider := gotifyProvider(t, gotify.URL, true)
			provider.PriorityJobFailure, provider.PriorityJobSuccess = "9", "2"
			if err := repositories.NewNotificationProviderRepository(gdb).Create(ctx, provider); err != nil {
				t.Fatalf("create provider: %v", err)
			}

			notify := svc.NotifyStale
			if tt.resolved {
				notify = svc.NotifyStaleResolved
			}
			if err := notify(ctx, tt.subject); err != nil {
				t.Fatalf("notify: %v", err)
			}

			list, _, err := notifs.ListByUser(ctx, admin.ID, repositories.ListOptions{Limit: 10})
			if err != nil || len(list) != 1 {
				t.Fatalf("in-app notifications = %v, %v; want one", list, err)
			}
			n := list[0]
			if n.Type != tt.wantType || n.Title != tt.wantTitle || !strings.Contains(n.Body, tt.wantInBody) {
				t.Errorf("notification = %q %q %q; want type %q, title %q, body containing %q",
					n.Type, n.Title, n.Body, tt.wantType, tt.wantTitle, tt.wantInBody)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(webhooks) != 1 {
				t.Fatalf("webhook requests = %d, want 1", len(webhooks))
			}
			if wh := webhooks[0]; wh.Type != tt.wantType || wh.Title != tt.wantTitle || wh.Body != n.Body {
				t.Errorf("webhook = %+v; want type %q and the notification's title and text", wh, tt.wantType)
			}
			for k, want := range tt.wantPayload {
				if got := webhooks[0].Payload[k]; got != want {
					t.Errorf("webhook payload[%s] = %v, want %v", k, got, want)
				}
			}
			if len(priorities) != 1 || priorities[0] != tt.wantPriority {
				t.Errorf("provider priorities = %v, want [%v]", priorities, tt.wantPriority)
			}
		})
	}
}
