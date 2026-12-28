package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// TestPolicyHandler_StaleAfterHours checks the policy staleness alert: a new
// policy gets the automatic limit unless it says otherwise, the limit in
// effect is returned, and invalid settings are refused.
func TestPolicyHandler_StaleAfterHours(t *testing.T) {
	type staleView struct {
		StaleAfterHours int     `json:"stale_after_hours"`
		StaleLimitHours int     `json:"stale_limit_hours"`
		StaleSince      *string `json:"stale_since"`
	}
	create := func(t *testing.T, e *testEnv, agentID string, extra map[string]any) (*http.Response, map[string]any) {
		t.Helper()
		body := map[string]any{
			"name":          "nightly",
			"agent_id":      agentID,
			"schedule":      "0 2 * * *",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
		for k, v := range extra {
			body[k] = v
		}
		return e.post(t, "/api/v1/policies", e.adminToken(t), body), body
	}

	t.Run("create defaults to automatic", func(t *testing.T) {
		e := newTestEnv(t)
		resp, _ := create(t, e, createDBAgent(t, e.deps, "agent").ID.String(), nil)
		assertStatus(t, resp, http.StatusCreated)
		var got staleView
		decodeData(t, resp, &got)
		// Daily at 02:00: two days.
		if got.StaleAfterHours != db.StaleAuto || got.StaleLimitHours != 48 || got.StaleSince != nil {
			t.Errorf("stale = %+v, want automatic, 48h limit, no breach", got)
		}
	})

	t.Run("create and update explicit values", func(t *testing.T) {
		e := newTestEnv(t)
		resp, _ := create(t, e, createDBAgent(t, e.deps, "agent").ID.String(), map[string]any{"stale_after_hours": 0})
		assertStatus(t, resp, http.StatusCreated)
		var created struct {
			ID string `json:"id"`
			staleView
		}
		decodeData(t, resp, &created)
		if created.StaleAfterHours != db.StaleOff || created.StaleLimitHours != 0 {
			t.Errorf("created stale = %+v, want off", created.staleView)
		}

		resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{"stale_after_hours": 30})
		assertStatus(t, resp, http.StatusOK)
		var updated staleView
		decodeData(t, resp, &updated)
		if updated.StaleAfterHours != 30 || updated.StaleLimitHours != 30 {
			t.Errorf("updated stale = %+v, want 30h", updated)
		}

		for _, bad := range []int{-2, db.StaleMaxHours + 1} {
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{"stale_after_hours": bad})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("create refuses invalid values", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "agent").ID.String()
		for _, bad := range []int{-5, db.StaleMaxHours + 1} {
			resp, _ := create(t, e, agentID, map[string]any{"stale_after_hours": bad})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})
}

// TestDestinationHandler_MaintenanceAlerts checks a destination's staleness
// alerts and Healthchecks.io ping URLs: defaults on create, validation, the
// limits in effect, and that the ping URLs are hidden from the user role.
func TestDestinationHandler_MaintenanceAlerts(t *testing.T) {
	type alertsView struct {
		ID                       string `json:"id"`
		RetentionStaleAfterHours int    `json:"retention_stale_after_hours"`
		RetentionStaleLimitHours int    `json:"retention_stale_limit_hours"`
		CheckStaleAfterHours     int    `json:"check_stale_after_hours"`
		CheckStaleLimitHours     int    `json:"check_stale_limit_hours"`
		RetentionHealthcheckURL  string `json:"retention_healthcheck_url"`
		CheckHealthcheckURL      string `json:"check_healthcheck_url"`
	}
	const pingURL = "https://hc-ping.com/11111111-2222-3333-4444-555555555555"
	body := func(extra map[string]any) map[string]any {
		b := map[string]any{"name": "local", "type": "local", "config": `{"path":"/backups"}`}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}

	t.Run("create defaults to automatic", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), body(nil))
		assertStatus(t, resp, http.StatusCreated)
		var got alertsView
		decodeData(t, resp, &got)
		// Retention is off, the check weekly by default: two weeks.
		if got.RetentionStaleAfterHours != db.StaleAuto || got.CheckStaleAfterHours != db.StaleAuto ||
			got.RetentionStaleLimitHours != 0 || got.CheckStaleLimitHours != 14*24 {
			t.Errorf("alerts = %+v, want automatic, retention not watched, check 336h", got)
		}
	})

	t.Run("create refuses invalid values", func(t *testing.T) {
		for name, extra := range map[string]map[string]any{
			"retention hours":  {"retention_stale_after_hours": -3},
			"check hours":      {"check_stale_after_hours": db.StaleMaxHours + 1},
			"retention url":    {"retention_healthcheck_url": "ftp://hc-ping.com/abc"},
			"check url":        {"check_healthcheck_url": "not a url"},
			"retention no url": {"retention_healthcheck_url": "hc-ping.com/abc"},
		} {
			t.Run(name, func(t *testing.T) {
				e := newTestEnv(t)
				resp := e.post(t, "/api/v1/destinations", e.adminToken(t), body(extra))
				assertStatus(t, resp, http.StatusBadRequest)
			})
		}
	})

	t.Run("update, and readers do not see the ping URLs", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "nas", "s3")
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"retention_enabled": true, "retention_daily": 7, "retention_schedule": "0 4 * * *",
			"retention_stale_after_hours": 30, "check_stale_after_hours": 0,
			"retention_healthcheck_url": pingURL, "check_healthcheck_url": pingURL + "-check",
		})
		assertStatus(t, resp, http.StatusOK)
		var got alertsView
		decodeData(t, resp, &got)
		if got.RetentionStaleAfterHours != 30 || got.RetentionStaleLimitHours != 30 || got.CheckStaleAfterHours != 0 ||
			got.RetentionHealthcheckURL != pingURL || got.CheckHealthcheckURL != pingURL+"-check" {
			t.Errorf("after update = %+v", got)
		}

		resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"check_healthcheck_url": "nope"})
		assertStatus(t, resp, http.StatusBadRequest)

		for token, wantURL := range map[string]string{e.userToken(t): "", e.adminToken(t): pingURL} {
			resp = e.get(t, "/api/v1/destinations/"+dest.ID.String(), token)
			assertStatus(t, resp, http.StatusOK)
			var single alertsView
			decodeData(t, resp, &single)
			var list struct {
				Items []alertsView `json:"items"`
			}
			resp = e.get(t, "/api/v1/destinations", token)
			assertStatus(t, resp, http.StatusOK)
			decodeData(t, resp, &list)
			if len(list.Items) != 1 {
				t.Fatalf("list returned %d destinations, want 1", len(list.Items))
			}
			for name, v := range map[string]alertsView{"GET /destinations/{id}": single, "GET /destinations": list.Items[0]} {
				if v.RetentionHealthcheckURL != wantURL || (wantURL == "" && v.CheckHealthcheckURL != "") {
					t.Errorf("%s: ping URLs %q / %q, want retention %q", name, v.RetentionHealthcheckURL, v.CheckHealthcheckURL, wantURL)
				}
				if v.RetentionStaleAfterHours != 30 {
					t.Errorf("%s: retention_stale_after_hours = %d, want 30 for every role", name, v.RetentionStaleAfterHours)
				}
			}
		}
	})

	t.Run("a breach is reported", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "nas", "s3")
		if _, err := e.deps.dests.SetStaleSince(context.Background(), dest.ID, db.StaleKindCheck, &dest.CreatedAt); err != nil {
			t.Fatalf("SetStaleSince: %v", err)
		}
		resp := e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var got struct {
			RetentionStaleSince string `json:"retention_stale_since"`
			CheckStaleSince     string `json:"check_stale_since"`
		}
		decodeData(t, resp, &got)
		if got.RetentionStaleSince != "" || got.CheckStaleSince == "" {
			t.Errorf("stale since = %+v, want only the check's", got)
		}
	})
}

// TestStaleWatchedFrom: turning a staleness alert on, enabling its subject or
// changing the schedule restarts the count; any other edit, or one that saves
// the same values, does not.
func TestStaleWatchedFrom(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)

	policy := createDBPolicy(t, e.deps, "nightly", createDBAgent(t, e.deps, "agent").ID)
	patchPolicy := func(body map[string]any) *time.Time {
		t.Helper()
		assertStatus(t, e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), body), http.StatusOK)
		p, err := e.deps.policies.GetByID(ctx, policy.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return p.StaleWatchedFrom
	}
	last := patchPolicy(map[string]any{"name": "renamed", "schedule": policy.Schedule, "enabled": policy.Enabled})
	if last != nil {
		t.Errorf("after an unrelated edit: watched from %v, want nil", last)
	}
	for _, body := range []map[string]any{
		{"stale_after_hours": db.StaleAuto}, {"schedule": "15 3 * * *"}, {"enabled": !policy.Enabled},
	} {
		got := patchPolicy(body)
		if got == nil || (last != nil && !got.After(*last)) {
			t.Errorf("after %v: watched from %v, want later than %v", body, got, last)
		}
		last = got
	}

	dest := createDBDestination(t, e.deps, "nas", "s3")
	patchDest := func(body map[string]any) *db.Destination {
		t.Helper()
		assertStatus(t, e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), body), http.StatusOK)
		d, err := e.deps.dests.GetByID(ctx, dest.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return d
	}
	if d := patchDest(map[string]any{"name": "renamed"}); d.CheckStaleWatchedFrom != nil || d.RetentionStaleWatchedFrom != nil {
		t.Errorf("after a rename: check %v, retention %v; want nil", d.CheckStaleWatchedFrom, d.RetentionStaleWatchedFrom)
	}
	if d := patchDest(map[string]any{"check_enabled": !dest.CheckEnabled}); d.CheckStaleWatchedFrom == nil || d.RetentionStaleWatchedFrom != nil {
		t.Errorf("after toggling the check: check %v, retention %v; want only check", d.CheckStaleWatchedFrom, d.RetentionStaleWatchedFrom)
	}
	if d := patchDest(map[string]any{"retention_enabled": true, "retention_daily": 7, "retention_schedule": "0 4 * * *"}); d.RetentionStaleWatchedFrom == nil {
		t.Error("after turning retention on: retention count not restarted")
	}
}
