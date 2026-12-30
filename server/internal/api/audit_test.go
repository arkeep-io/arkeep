package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/arkeep-io/arkeep/server/internal/auth"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

// TestLogAudit_ClientWentAway checks that an action already carried out is
// still recorded when the client disconnects before its audit entry is written.
func TestLogAudit_ClientWentAway(t *testing.T) {
	userID := uuid.New()
	claims := &auth.Claims{UserID: userID.String(), Email: "admin@example.com"}

	for _, tt := range []struct {
		name string
		log  func(r *http.Request, repo repositories.AuditRepository)
	}{
		{"logAudit", func(r *http.Request, repo repositories.AuditRepository) {
			logAudit(r, repo, zap.NewNop(), "policy.delete", "policy", "p1", nil)
		}},
		{"logAuditDirect", func(r *http.Request, repo repositories.AuditRepository) {
			logAuditDirect(r, repo, zap.NewNop(), userID, claims.Email, "policy.delete", "policy", "p1", nil)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps := newTestDeps(t)
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), contextKeyUser, claims))
			cancel()

			tt.log(httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/policies/p1", nil), deps.audit)

			entries, _, err := deps.audit.List(context.Background(), repositories.AuditFilter{}, repositories.ListOptions{Limit: 10})
			if err != nil {
				t.Fatalf("audit list: %v", err)
			}
			if len(entries) != 1 || entries[0].Action != "policy.delete" || entries[0].UserID != userID {
				t.Errorf("audit entries = %+v, want one policy.delete by %s", entries, userID)
			}
		})
	}
}

func TestAuditHandler_List(t *testing.T) {
	t.Run("admin can list audit log", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/audit", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Items []any `json:"items"`
			Total int64 `json:"total"`
		}
		decodeData(t, resp, &data)
		if data.Total != 0 {
			t.Errorf("total = %d, want 0 (fresh DB)", data.Total)
		}
	})

	t.Run("audit log reflects admin actions", func(t *testing.T) {
		e := newTestEnv(t)
		// Creating a destination generates an audit record.
		e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":   "local-for-audit",
			"type":   "local",
			"config": `{"path":"/backups"}`,
		})

		resp := e.get(t, "/api/v1/audit", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Items []any `json:"items"`
			Total int64 `json:"total"`
		}
		decodeData(t, resp, &data)
		if data.Total == 0 {
			t.Error("total = 0, want > 0 after creating a destination")
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/audit", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/audit", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestVersionHandler_Get(t *testing.T) {
	t.Run("returns server version for authenticated user", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/version", e.userToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			ServerVersion   string `json:"server_version"`
			LatestVersion   string `json:"latest_version"`
			UpdateAvailable bool   `json:"update_available"`
		}
		decodeData(t, resp, &data)
		if data.ServerVersion != "0.0.0-test" {
			t.Errorf("server_version = %q, want 0.0.0-test", data.ServerVersion)
		}
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/version", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}
