package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/notification"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
)

func TestSettingsHandler_ListOIDC(t *testing.T) {
	t.Run("admin can list OIDC providers", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/oidc", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data []any
		decodeData(t, resp, &data)
		if data == nil {
			t.Error("data is nil, want empty array")
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/oidc", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/oidc", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestSettingsHandler_CreateOIDC(t *testing.T) {
	validOIDC := map[string]any{
		"name":          "Test IdP",
		"issuer":        "https://idp.example.com",
		"client_id":     "my-client-id",
		"client_secret": "super-secret",
		"enabled":       false,
	}

	t.Run("admin creates OIDC provider", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), validOIDC)
		assertStatus(t, resp, http.StatusCreated)

		var data struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Issuer  string `json:"issuer"`
			Enabled bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.Name != "Test IdP" {
			t.Errorf("name = %q, want Test IdP", data.Name)
		}
		if data.Issuer != "https://idp.example.com" {
			t.Errorf("issuer = %q, want https://idp.example.com", data.Issuer)
		}
	})

	t.Run("returns 400 when name is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"issuer":        "https://idp.example.com",
			"client_id":     "id",
			"client_secret": "secret",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when issuer is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":          "Provider",
			"client_id":     "id",
			"client_secret": "secret",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when client_id is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":          "Provider",
			"issuer":        "https://idp.example.com",
			"client_secret": "secret",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when client_secret is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":      "Provider",
			"issuer":    "https://idp.example.com",
			"client_id": "id",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/oidc", e.userToken(t), validOIDC)
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestSettingsHandler_GetOIDCByID(t *testing.T) {
	t.Run("returns OIDC provider by ID", func(t *testing.T) {
		e := newTestEnv(t)
		// First create one.
		createResp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":          "My IdP",
			"issuer":        "https://idp.example.com",
			"client_id":     "cid",
			"client_secret": "sec",
		})
		assertStatus(t, createResp, http.StatusCreated)
		var created struct {
			ID string `json:"id"`
		}
		decodeData(t, createResp, &created)

		resp := e.get(t, "/api/v1/settings/oidc/"+created.ID, e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			ID string `json:"id"`
		}
		decodeData(t, resp, &data)
		if data.ID != created.ID {
			t.Errorf("id = %q, want %q", data.ID, created.ID)
		}
	})

	t.Run("returns 404 for non-existent provider", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestSettingsHandler_UpdateOIDC(t *testing.T) {
	t.Run("updates OIDC provider", func(t *testing.T) {
		e := newTestEnv(t)
		createResp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":          "Old Name",
			"issuer":        "https://idp.example.com",
			"client_id":     "cid",
			"client_secret": "sec",
		})
		assertStatus(t, createResp, http.StatusCreated)
		var created struct {
			ID string `json:"id"`
		}
		decodeData(t, createResp, &created)

		// Use doJSON for PUT.
		req := map[string]any{
			"name":      "New Name",
			"issuer":    "https://idp.example.com",
			"client_id": "cid",
			"enabled":   true,
		}
		resp := e.doJSON(t, "PUT", "/api/v1/settings/oidc/"+created.ID, e.adminToken(t), req)
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Name string `json:"name"`
		}
		decodeData(t, resp, &data)
		if data.Name != "New Name" {
			t.Errorf("name = %q, want New Name", data.Name)
		}
	})

	t.Run("returns 404 for non-existent provider", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001",
			e.adminToken(t), map[string]any{
				"name":      "Name",
				"issuer":    "https://idp.example.com",
				"client_id": "cid",
			})
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001",
			e.userToken(t), map[string]any{
				"name":      "Name",
				"issuer":    "https://idp.example.com",
				"client_id": "cid",
			})
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestSettingsHandler_DeleteOIDC(t *testing.T) {
	t.Run("deletes OIDC provider", func(t *testing.T) {
		e := newTestEnv(t)
		createResp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), map[string]any{
			"name":          "To Delete",
			"issuer":        "https://idp.example.com",
			"client_id":     "cid",
			"client_secret": "sec",
		})
		assertStatus(t, createResp, http.StatusCreated)
		var created struct {
			ID string `json:"id"`
		}
		decodeData(t, createResp, &created)

		resp := e.del(t, "/api/v1/settings/oidc/"+created.ID, e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)
	})

	t.Run("returns 404 for non-existent provider", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/settings/oidc/00000000-0000-0000-0000-000000000001", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestSettingsHandler_GetSMTP(t *testing.T) {
	t.Run("returns empty settings when no SMTP configured", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/smtp", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Configured *bool    `json:"configured"`
			Host       string   `json:"host"`
			Password   string   `json:"password"`
			Recipients []string `json:"recipients"`
		}
		decodeData(t, resp, &data)
		if data.Configured == nil || *data.Configured {
			t.Errorf("configured = %v, want false", data.Configured)
		}
		if data.Host != "" || data.Password != "" {
			t.Errorf("host = %q, password = %q, want both empty", data.Host, data.Password)
		}
		if data.Recipients == nil || len(data.Recipients) != 0 {
			t.Errorf("recipients = %v, want []", data.Recipients)
		}
	})

	t.Run("reports configured once saved", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), map[string]any{
			"host": "smtp.example.com", "port": 587, "from": "noreply@example.com",
		})
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/smtp", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Configured bool `json:"configured"`
		}
		decodeData(t, resp, &data)
		if !data.Configured {
			t.Error("configured = false after saving SMTP settings")
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/smtp", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/smtp", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestSettingsHandler_UpsertSMTP(t *testing.T) {
	validSMTP := map[string]any{
		"host":       "smtp.example.com",
		"port":       587,
		"username":   "user@example.com",
		"password":   "pass",
		"from":       "noreply@example.com",
		"from_name":  "My Backups",
		"tls":        true,
		"recipients": []string{"admin@example.com"},
	}

	t.Run("admin can upsert SMTP settings", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), validSMTP)
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Host     string `json:"host"`
			Port     int    `json:"port"`
			Password string `json:"password"`
		}
		decodeData(t, resp, &data)
		if data.Host != "smtp.example.com" {
			t.Errorf("host = %q, want smtp.example.com", data.Host)
		}
		if data.Port != 587 {
			t.Errorf("port = %d, want 587", data.Port)
		}
		// Password must be masked.
		if data.Password != "***" {
			t.Errorf("password = %q, want ***", data.Password)
		}
	})

	t.Run("persists from_name and returns it via GET", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), validSMTP)
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/smtp", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			FromName string `json:"from_name"`
		}
		decodeData(t, resp, &data)
		if data.FromName != "My Backups" {
			t.Errorf("from_name = %q, want %q", data.FromName, "My Backups")
		}
	})

	t.Run("returns 400 when host is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), map[string]any{
			"port": 587,
			"from": "noreply@example.com",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when port is out of range", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), map[string]any{
			"host": "smtp.example.com",
			"port": 0,
			"from": "noreply@example.com",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when from is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.adminToken(t), map[string]any{
			"host": "smtp.example.com",
			"port": 587,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", e.userToken(t), validSMTP)
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/smtp", "", validSMTP)
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestSettingsHandler_GetWebhook(t *testing.T) {
	t.Run("returns empty settings when no webhook configured", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/webhook", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Configured *bool  `json:"configured"`
			URL        string `json:"url"`
			Secret     string `json:"secret"`
			Enabled    bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.Configured == nil || *data.Configured {
			t.Errorf("configured = %v, want false", data.Configured)
		}
		if data.URL != "" || data.Secret != "" || data.Enabled {
			t.Errorf("webhook = %+v, want empty and disabled", data)
		}
	})

	t.Run("reports configured once saved", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), map[string]any{
			"url": "https://hooks.example.com/arkeep", "secret": "s3cret", "enabled": true,
		})
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/webhook", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Configured bool `json:"configured"`
		}
		decodeData(t, resp, &data)
		if !data.Configured {
			t.Error("configured = false after saving the webhook")
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/webhook", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/webhook", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestSettingsHandler_UpsertWebhook(t *testing.T) {
	validWebhook := map[string]any{
		"url":     "https://hooks.example.com/arkeep",
		"secret":  "hmac-secret",
		"enabled": true,
	}

	t.Run("admin can upsert webhook settings", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), validWebhook)
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			URL     string `json:"url"`
			Secret  string `json:"secret"`
			Enabled bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.URL != "https://hooks.example.com/arkeep" {
			t.Errorf("url = %q, want https://hooks.example.com/arkeep", data.URL)
		}
		if !data.Enabled {
			t.Error("enabled = false, want true")
		}
		// Secret must be masked.
		if data.Secret != "***" {
			t.Errorf("secret = %q, want ***", data.Secret)
		}
	})

	t.Run("persists url and returns it via GET", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), validWebhook)
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/webhook", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			URL     string `json:"url"`
			Enabled bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.URL != "https://hooks.example.com/arkeep" {
			t.Errorf("url = %q, want https://hooks.example.com/arkeep", data.URL)
		}
		if !data.Enabled {
			t.Error("enabled = false, want true")
		}
	})

	t.Run("blank secret keeps the existing one", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), validWebhook)
		assertStatus(t, resp, http.StatusOK)

		resp = e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), map[string]any{
			"url":     "https://hooks.example.com/arkeep",
			"secret":  "",
			"enabled": true,
		})
		assertStatus(t, resp, http.StatusOK)

		settings, err := e.deps.settings.GetMany(context.Background(), "webhook.")
		if err != nil {
			t.Fatalf("GetMany: %v", err)
		}
		idx := settingsToMap(settings)
		if idx[notification.KeyWebhookSecret] != "hmac-secret" {
			t.Errorf("stored secret = %q, want it unchanged (hmac-secret)", idx[notification.KeyWebhookSecret])
		}
	})

	t.Run("returns 400 when enabled with a blank url", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), map[string]any{
			"url":     "",
			"enabled": true,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 for a malformed url", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.adminToken(t), map[string]any{
			"url":     "not-a-url",
			"enabled": true,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", e.userToken(t), validWebhook)
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/webhook", "", validWebhook)
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestSettingsHandler_NotificationEmailSwitch(t *testing.T) {
	events := map[string]any{"job_success": true, "job_failure": true, "agent_offline": true, "agent_online": false}
	type settingsData struct {
		EmailEnabled bool `json:"email_enabled"`
	}
	getEmailEnabled := func(t *testing.T, e *testEnv) bool {
		t.Helper()
		resp := e.get(t, "/api/v1/settings/notifications", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data settingsData
		decodeData(t, resp, &data)
		return data.EmailEnabled
	}

	t.Run("email notifications are on by default", func(t *testing.T) {
		e := newTestEnv(t)
		if !getEmailEnabled(t, e) {
			t.Error("email_enabled = false, want true")
		}
	})

	t.Run("admin can turn email notifications off", func(t *testing.T) {
		e := newTestEnv(t)
		body := map[string]any{"email_enabled": false}
		maps.Copy(body, events)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusOK)
		var data settingsData
		decodeData(t, resp, &data)
		if data.EmailEnabled {
			t.Error("PUT answered email_enabled = true, want false")
		}
		if getEmailEnabled(t, e) {
			t.Error("GET email_enabled = true after turning it off, want false")
		}
	})

	t.Run("a request without email_enabled keeps the stored value", func(t *testing.T) {
		e := newTestEnv(t)
		off := map[string]any{"email_enabled": false}
		maps.Copy(off, events)
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), off), http.StatusOK)

		resp := e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), events)
		assertStatus(t, resp, http.StatusOK)
		var data settingsData
		decodeData(t, resp, &data)
		if data.EmailEnabled {
			t.Error("PUT answered email_enabled = true, want the stored false")
		}
		if getEmailEnabled(t, e) {
			t.Error("email_enabled = true, want it left off")
		}
	})
}

func TestSettingsHandler_JobReport(t *testing.T) {
	type reportData struct {
		JobSuccess      bool   `json:"job_success"`
		ReportFrequency string `json:"report_frequency"`
		ReportTime      string `json:"report_time"`
		ReportMinute    int    `json:"report_minute"`
		ReportWeekday   int    `json:"report_weekday"`
		ReportDay       int    `json:"report_day"`
		ServerTimezone  string `json:"server_timezone"`
	}
	get := func(t *testing.T, e *testEnv) reportData {
		t.Helper()
		resp := e.get(t, "/api/v1/settings/notifications", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data reportData
		decodeData(t, resp, &data)
		return data
	}
	events := map[string]any{"job_success": true, "job_failure": true, "agent_offline": true, "agent_online": false}

	t.Run("off by default, with the server time zone", func(t *testing.T) {
		e := newTestEnv(t)
		data := get(t, e)
		if data.ReportFrequency != "off" || data.ReportTime != "07:00" || data.ReportMinute != 0 ||
			data.ReportWeekday != 1 || data.ReportDay != 1 {
			t.Errorf("got %+v, want off at 07:00, minute 0, Monday, day 1", data)
		}
		if data.ServerTimezone == "" {
			t.Error("server_timezone is empty")
		}
	})

	t.Run("saves the schedule and reschedules the report", func(t *testing.T) {
		e := newTestEnv(t)
		body := map[string]any{"report_frequency": "daily", "report_time": "18:30", "report_minute": 30}
		maps.Copy(body, events)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusOK)
		var data reportData
		decodeData(t, resp, &data)
		if data.ReportFrequency != "daily" || data.ReportTime != "18:30" || data.ReportMinute != 30 {
			t.Errorf("PUT answered %+v, want daily at 18:30, minute 30", data)
		}
		if got := get(t, e); got.ReportFrequency != "daily" || got.ReportTime != "18:30" || got.ReportMinute != 30 {
			t.Errorf("GET %+v, want daily at 18:30, minute 30", got)
		}
		if n := e.jobReport.reloads.Load(); n != 1 {
			t.Errorf("job report rescheduled %d times, want 1", n)
		}
	})

	for _, tt := range []struct {
		name string
		body map[string]any
		want func(reportData) bool
	}{
		{"weekly", map[string]any{"report_frequency": "weekly", "report_weekday": 0, "report_time": "18:30"},
			func(d reportData) bool {
				return d.ReportFrequency == "weekly" && d.ReportWeekday == 0 && d.ReportTime == "18:30"
			}},
		{"monthly", map[string]any{"report_frequency": "monthly", "report_day": 28, "report_time": "18:30"},
			func(d reportData) bool {
				return d.ReportFrequency == "monthly" && d.ReportDay == 28 && d.ReportTime == "18:30"
			}},
	} {
		t.Run("saves a "+tt.name+" schedule", func(t *testing.T) {
			e := newTestEnv(t)
			maps.Copy(tt.body, events)
			resp := e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), tt.body)
			assertStatus(t, resp, http.StatusOK)
			var data reportData
			decodeData(t, resp, &data)
			if !tt.want(data) {
				t.Errorf("PUT answered %+v, want %v", data, tt.body)
			}
			if got := get(t, e); !tt.want(got) {
				t.Errorf("GET %+v, want %v", got, tt.body)
			}
			if n := e.jobReport.reloads.Load(); n != 1 {
				t.Errorf("job report rescheduled %d times, want 1", n)
			}
		})
	}

	t.Run("a changed day reschedules the report", func(t *testing.T) {
		e := newTestEnv(t)
		body := map[string]any{"report_frequency": "monthly", "report_day": 5}
		maps.Copy(body, events)
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)
		body["report_day"] = 6
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)
		body["report_weekday"] = 3
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)
		if n := e.jobReport.reloads.Load(); n != 3 {
			t.Errorf("job report rescheduled %d times, want 3", n)
		}
	})

	t.Run("a request without the report fields keeps them", func(t *testing.T) {
		e := newTestEnv(t)
		body := map[string]any{"report_frequency": "hourly"}
		maps.Copy(body, events)
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)

		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), events), http.StatusOK)
		if got := get(t, e); got.ReportFrequency != "hourly" {
			t.Errorf("report_frequency = %q, want the stored hourly", got.ReportFrequency)
		}
		if n := e.jobReport.reloads.Load(); n != 1 {
			t.Errorf("job report rescheduled %d times, want only for the request that changed it", n)
		}
	})

	t.Run("an unchanged schedule is not rescheduled", func(t *testing.T) {
		e := newTestEnv(t)
		// The defaults as the GUI sends them with every save.
		body := map[string]any{"report_frequency": "off", "report_time": "07:00", "report_minute": 0}
		maps.Copy(body, events)
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)

		body["report_frequency"] = "daily"
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)

		body["job_success"] = false
		assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body), http.StatusOK)

		if n := e.jobReport.reloads.Load(); n != 1 {
			t.Errorf("job report rescheduled %d times, want only for the request that changed it", n)
		}
	})

	t.Run("a failed reschedule still answers with the saved settings", func(t *testing.T) {
		e := newTestEnv(t)
		e.jobReport.err = errors.New("scheduler unavailable")
		body := map[string]any{"report_frequency": "daily", "report_time": "18:30"}
		maps.Copy(body, events)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusOK)
		var data reportData
		decodeData(t, resp, &data)
		if data.ReportFrequency != "daily" || data.ReportTime != "18:30" {
			t.Errorf("PUT answered %+v, want the saved daily at 18:30", data)
		}
		if got := get(t, e); got.ReportFrequency != "daily" || got.ReportTime != "18:30" {
			t.Errorf("GET %+v, want daily at 18:30", got)
		}
	})

	for _, tt := range []struct {
		name string
		body map[string]any
	}{
		{"unknown frequency", map[string]any{"report_frequency": "yearly"}},
		{"invalid time", map[string]any{"report_time": "7:00"}},
		{"time out of range", map[string]any{"report_time": "24:00"}},
		{"minute out of range", map[string]any{"report_minute": 60}},
		{"weekday out of range", map[string]any{"report_weekday": 7}},
		{"negative weekday", map[string]any{"report_weekday": -1}},
		{"day 29", map[string]any{"report_day": 29}},
		{"day 0", map[string]any{"report_day": 0}},
	} {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			maps.Copy(tt.body, events)
			assertStatus(t, e.doJSON(t, "PUT", "/api/v1/settings/notifications", e.adminToken(t), tt.body), http.StatusBadRequest)
			if got := get(t, e); got.ReportFrequency != "off" || got.ReportTime != "07:00" || got.ReportMinute != 0 ||
				got.ReportWeekday != 1 || got.ReportDay != 1 || !got.JobSuccess {
				t.Errorf("settings changed by a rejected request: %+v", got)
			}
		})
	}
}

func TestSettingsHandler_LogRetention(t *testing.T) {
	t.Run("defaults to zero (disabled)", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/logs", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			InfoDays      int `json:"info_days"`
			WarnErrorDays int `json:"warn_error_days"`
		}
		decodeData(t, resp, &data)
		if data.InfoDays != 0 || data.WarnErrorDays != 0 {
			t.Errorf("got %+v, want both 0", data)
		}
	})

	t.Run("persists and returns via GET", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/logs", e.adminToken(t), map[string]any{
			"info_days":       30,
			"warn_error_days": 365,
		})
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/logs", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			InfoDays      int `json:"info_days"`
			WarnErrorDays int `json:"warn_error_days"`
		}
		decodeData(t, resp, &data)
		if data.InfoDays != 30 || data.WarnErrorDays != 365 {
			t.Errorf("got %+v, want {30 365}", data)
		}
	})

	t.Run("returns 400 for negative days", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/logs", e.adminToken(t), map[string]any{
			"info_days": -1,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/logs", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("manual prune returns deleted count", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/settings/logs/prune", e.adminToken(t), nil)
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Deleted int64 `json:"deleted"`
		}
		decodeData(t, resp, &data)
		if data.Deleted != 0 {
			t.Errorf("deleted = %d, want 0 (no logs, retention disabled)", data.Deleted)
		}
	})
}

func TestSettingsHandler_SnapshotSync(t *testing.T) {
	type snapshotSync struct {
		IntervalHours int `json:"interval_hours"`
	}

	t.Run("defaults to zero (disabled)", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/snapshot-sync", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data snapshotSync
		decodeData(t, resp, &data)
		if data.IntervalHours != 0 {
			t.Errorf("interval_hours = %d, want 0", data.IntervalHours)
		}
	})

	t.Run("persists and returns via GET", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.doJSON(t, "PUT", "/api/v1/settings/snapshot-sync", e.adminToken(t), map[string]any{
			"interval_hours": 24,
		})
		assertStatus(t, resp, http.StatusOK)

		resp = e.get(t, "/api/v1/settings/snapshot-sync", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data snapshotSync
		decodeData(t, resp, &data)
		if data.IntervalHours != 24 {
			t.Errorf("interval_hours = %d, want 24", data.IntervalHours)
		}
	})

	t.Run("returns 400 for an out-of-range interval", func(t *testing.T) {
		e := newTestEnv(t)
		for _, hours := range []int{-1, maxSnapshotSyncIntervalHours + 1} {
			resp := e.doJSON(t, "PUT", "/api/v1/settings/snapshot-sync", e.adminToken(t), map[string]any{
				"interval_hours": hours,
			})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/snapshot-sync", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestSettingsHandler_JobQueue(t *testing.T) {
	type queueSettings struct {
		TimeoutMinutes int `json:"timeout_minutes"`
	}

	t.Run("defaults to 24 hours", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/jobs-queue", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data queueSettings
		decodeData(t, resp, &data)
		if data.TimeoutMinutes != 1440 {
			t.Errorf("timeout_minutes = %d, want 1440", data.TimeoutMinutes)
		}
	})

	t.Run("persists and returns via GET, including 0", func(t *testing.T) {
		e := newTestEnv(t)
		for _, v := range []int{90, 0} {
			resp := e.doJSON(t, "PUT", "/api/v1/settings/jobs-queue", e.adminToken(t), map[string]any{"timeout_minutes": v})
			assertStatus(t, resp, http.StatusOK)

			resp = e.get(t, "/api/v1/settings/jobs-queue", e.adminToken(t))
			assertStatus(t, resp, http.StatusOK)
			var data queueSettings
			decodeData(t, resp, &data)
			if data.TimeoutMinutes != v {
				t.Errorf("timeout_minutes = %d, want %d", data.TimeoutMinutes, v)
			}
		}
	})

	t.Run("returns 400 out of range", func(t *testing.T) {
		e := newTestEnv(t)
		for _, v := range []int{-1, 30*24*60 + 1} {
			resp := e.doJSON(t, "PUT", "/api/v1/settings/jobs-queue", e.adminToken(t), map[string]any{"timeout_minutes": v})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/settings/jobs-queue", e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})
}

// TestSettingsHandler_OIDCAccessFields covers the group restrictions and
// session cap of an OIDC provider (issue #277): normalisation of the group
// lists, the groups claim required by any group, the session cap bounds and
// its default, and an update that omits the cap keeping the stored one.
// The subtests share one server, since a test server is slow to start.
func TestSettingsHandler_OIDCAccessFields(t *testing.T) {
	e := newTestEnv(t)
	base := func(extra map[string]any) map[string]any {
		body := map[string]any{
			"name":          "IdP",
			"issuer":        "https://idp.example.com",
			"client_id":     "cid",
			"client_secret": "sec",
		}
		for k, v := range extra {
			body[k] = v
		}
		return body
	}
	type accessData struct {
		ID              string `json:"id"`
		GroupsClaim     string `json:"groups_claim"`
		AllowedGroups   string `json:"allowed_groups"`
		AdminGroups     string `json:"admin_groups"`
		SessionMaxHours int    `json:"session_max_hours"`
	}

	t.Run("create normalises the fields and defaults the session cap", func(t *testing.T) {
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), base(map[string]any{
			"groups_claim":   " groups ",
			"allowed_groups": " arkeep-users ,, Arkeep Ops ",
			"admin_groups":   "arkeep-admins,",
		}))
		assertStatus(t, resp, http.StatusCreated)
		var got accessData
		decodeData(t, resp, &got)
		want := accessData{ID: got.ID, GroupsClaim: "groups", AllowedGroups: "arkeep-users, Arkeep Ops", AdminGroups: "arkeep-admins", SessionMaxHours: 12}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	invalid := []struct {
		name  string
		extra map[string]any
	}{
		{"allowed groups without groups claim", map[string]any{"allowed_groups": "arkeep-users"}},
		{"admin groups without groups claim", map[string]any{"groups_claim": "  ", "admin_groups": "arkeep-admins"}},
		{"session cap below 1", map[string]any{"session_max_hours": 0}},
		{"session cap above the refresh token lifetime", map[string]any{"session_max_hours": 169}},
	}
	for _, tt := range invalid {
		t.Run("create rejects "+tt.name, func(t *testing.T) {
			resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), base(tt.extra))
			assertStatus(t, resp, http.StatusBadRequest)
		})
	}

	t.Run("blank group entries need no groups claim", func(t *testing.T) {
		resp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), base(map[string]any{"allowed_groups": " , "}))
		assertStatus(t, resp, http.StatusCreated)
	})

	t.Run("update sets the fields and an omitted cap keeps the stored one", func(t *testing.T) {
		createResp := e.post(t, "/api/v1/settings/oidc", e.adminToken(t), base(map[string]any{"session_max_hours": 8}))
		assertStatus(t, createResp, http.StatusCreated)
		var created accessData
		decodeData(t, createResp, &created)

		update := base(map[string]any{"groups_claim": "roles", "admin_groups": "admins"})
		delete(update, "client_secret")
		resp := e.doJSON(t, "PUT", "/api/v1/settings/oidc/"+created.ID, e.adminToken(t), update)
		assertStatus(t, resp, http.StatusOK)
		var got accessData
		decodeData(t, resp, &got)
		want := accessData{ID: created.ID, GroupsClaim: "roles", AdminGroups: "admins", SessionMaxHours: 8}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}

		update["session_max_hours"] = 200
		resp = e.doJSON(t, "PUT", "/api/v1/settings/oidc/"+created.ID, e.adminToken(t), update)
		assertStatus(t, resp, http.StatusBadRequest)

		// The audit entry records who can sign in and for how long.
		entries, _, err := e.deps.audit.List(context.Background(),
			repositories.AuditFilter{Action: "settings.oidc.update"}, repositories.ListOptions{Limit: 10})
		if err != nil || len(entries) != 1 {
			t.Fatalf("audit List = %d entries, %v; want 1", len(entries), err)
		}
		var details map[string]any
		if err := json.Unmarshal([]byte(entries[0].Details), &details); err != nil {
			t.Fatalf("audit details: %v", err)
		}
		if details["groups_claim"] != "roles" || details["admin_groups"] != "admins" ||
			details["allowed_groups"] != "" || details["session_max_hours"] != float64(8) {
			t.Errorf("audit details = %v, want the group settings and session cap", details)
		}
	})
}

func TestValidateUpsertSMTPRejectsInjection(t *testing.T) {
	base := upsertSMTPRequest{Host: "smtp.example.com", Port: 587, From: "noreply@example.com", FromName: "Arkeep"}
	if err := validateUpsertSMTP(&base); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	cases := map[string]func(r *upsertSMTPRequest){
		"CRLF in host":      func(r *upsertSMTPRequest) { r.Host = "smtp.example.com\r\nX: y" },
		"space in host":     func(r *upsertSMTPRequest) { r.Host = "smtp example.com" },
		"CRLF in from":      func(r *upsertSMTPRequest) { r.From = "a@example.com\r\nBcc: x@evil.com" },
		"display in from":   func(r *upsertSMTPRequest) { r.From = "Evil <a@example.com>" },
		"CRLF in from_name": func(r *upsertSMTPRequest) { r.FromName = "Evil\r\nBcc: x@evil.com" },
	}
	for name, mutate := range cases {
		r := base
		mutate(&r)
		if err := validateUpsertSMTP(&r); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
	}
}
