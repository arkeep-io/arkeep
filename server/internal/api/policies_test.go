package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// createDBPolicy inserts a policy record directly and returns it.
func createDBPolicy(t *testing.T, deps *testDeps, name string, agentID uuid.UUID) *db.Policy {
	t.Helper()
	p := &db.Policy{
		Name:         name,
		AgentID:      agentID,
		Schedule:     "@daily",
		Enabled:      true,
		Sources:      `[{"type":"directory","path":"/data"}]`,
		RepoPassword: "secret",
	}
	if err := deps.policies.Create(context.Background(), p); err != nil {
		t.Fatalf("createDBPolicy: %v", err)
	}
	return p
}

func TestPolicyHandler_List(t *testing.T) {
	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/policies", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns empty list on fresh DB", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/policies", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Items []any `json:"items"`
			Total int64 `json:"total"`
		}
		decodeData(t, resp, &data)
		if len(data.Items) != 0 {
			t.Errorf("items len = %d, want 0", len(data.Items))
		}
	})

	t.Run("returns created policies", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		createDBPolicy(t, e.deps, "backup-home", agentID)
		createDBPolicy(t, e.deps, "backup-db", agentID)

		resp := e.get(t, "/api/v1/policies", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Items []any `json:"items"`
			Total int64 `json:"total"`
		}
		decodeData(t, resp, &data)
		if data.Total != 2 {
			t.Errorf("total = %d, want 2", data.Total)
		}
	})
}

// TestPolicyHandler_ListRecentJobs: the list carries each policy's latest
// backup runs, newest first, for the run history column.
func TestPolicyHandler_ListRecentJobs(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	agentID := createDBAgent(t, e.deps, "test-agent").ID
	busy := createDBPolicy(t, e.deps, "a-busy", agentID)
	createDBPolicy(t, e.deps, "b-idle", agentID)

	base := time.Now().UTC().Add(-time.Hour)
	statuses := []string{"succeeded", "failed", "succeeded", "succeeded", "failed", "pending"}
	for i, status := range statuses {
		job := &db.Job{PolicyID: &busy.ID, AgentID: agentID, Type: "backup", Status: status}
		job.CreatedAt = base.Add(time.Duration(i) * time.Minute)
		if err := e.deps.jobs.Create(ctx, job); err != nil {
			t.Fatalf("create job: %v", err)
		}
	}

	resp := e.get(t, "/api/v1/policies", e.adminToken(t))
	assertStatus(t, resp, http.StatusOK)

	var data struct {
		Items []struct {
			Name       string `json:"name"`
			RecentJobs []struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			} `json:"recent_jobs"`
		} `json:"items"`
	}
	decodeData(t, resp, &data)
	if len(data.Items) != 2 {
		t.Fatalf("items len = %d, want 2", len(data.Items))
	}

	var got []string
	for _, j := range data.Items[0].RecentJobs {
		got = append(got, j.Status)
	}
	want := []string{"pending", "failed", "succeeded", "succeeded", "failed"}
	if !slices.Equal(got, want) {
		t.Errorf("%s recent statuses = %v, want %v", data.Items[0].Name, got, want)
	}
	if n := len(data.Items[1].RecentJobs); n != 0 {
		t.Errorf("%s recent jobs = %d, want 0", data.Items[1].Name, n)
	}
}

// TestPolicyHandler_ListSortByAgent: the policies list sorts by the agent's
// name on ?sort=agent (issue #320), and by policy name by default.
func TestPolicyHandler_ListSortByAgent(t *testing.T) {
	e := newTestEnv(t)
	createDBPolicy(t, e.deps, "a-policy", createDBAgent(t, e.deps, "zulu").ID)
	createDBPolicy(t, e.deps, "b-policy", createDBAgent(t, e.deps, "alpha").ID)

	names := func(query string) []string {
		t.Helper()
		resp := e.get(t, "/api/v1/policies"+query, e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Items []struct {
				Name      string `json:"name"`
				AgentName string `json:"agent_name"`
			} `json:"items"`
		}
		decodeData(t, resp, &data)
		var got []string
		for _, p := range data.Items {
			got = append(got, p.Name+"@"+p.AgentName)
		}
		return got
	}

	if got, want := names(""), []string{"a-policy@zulu", "b-policy@alpha"}; !slices.Equal(got, want) {
		t.Errorf("default order = %v, want %v", got, want)
	}
	if got, want := names("?sort=agent"), []string{"b-policy@alpha", "a-policy@zulu"}; !slices.Equal(got, want) {
		t.Errorf("sort=agent = %v, want %v", got, want)
	}
}

func TestPolicyHandler_GetByID(t *testing.T) {
	t.Run("returns policy by UUID", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "my-policy", agentID)

		resp := e.get(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Schedule string `json:"schedule"`
		}
		decodeData(t, resp, &data)
		if data.ID != policy.ID.String() {
			t.Errorf("id = %q, want %q", data.ID, policy.ID.String())
		}
		if data.Name != "my-policy" {
			t.Errorf("name = %q, want my-policy", data.Name)
		}
	})

	// Issue #321: a disabled policy has no next run, whatever is stored.
	t.Run("reports next_run_at only while enabled", func(t *testing.T) {
		e := newTestEnv(t)
		ctx := context.Background()
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "my-policy", agentID)
		if err := e.deps.policies.UpdateNextRunAt(ctx, policy.ID, time.Now().UTC().Add(time.Hour)); err != nil {
			t.Fatalf("UpdateNextRunAt: %v", err)
		}

		nextRunAt := func() *string {
			t.Helper()
			resp := e.get(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
			assertStatus(t, resp, http.StatusOK)
			var data struct {
				NextRunAt *string `json:"next_run_at"`
			}
			decodeData(t, resp, &data)
			return data.NextRunAt
		}

		if got := nextRunAt(); got == nil {
			t.Error("enabled policy next_run_at = null, want the stored next run")
		}
		stored, err := e.deps.policies.GetByID(ctx, policy.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		stored.Enabled = false
		if err := e.deps.policies.Update(ctx, stored); err != nil {
			t.Fatalf("disable policy: %v", err)
		}
		if got := nextRunAt(); got != nil {
			t.Errorf("disabled policy next_run_at = %q, want null", *got)
		}
	})

	t.Run("returns 404 for non-existent policy", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/policies/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 400 for malformed UUID", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/policies/bad-uuid", e.adminToken(t))
		assertStatus(t, resp, http.StatusBadRequest)
	})
}

func TestPolicyHandler_Create(t *testing.T) {
	validPolicy := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "backup-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}

	t.Run("creates policy and returns 201", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), validPolicy(agentID))
		assertStatus(t, resp, http.StatusCreated)

		var data struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Schedule string `json:"schedule"`
			Enabled  bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.Name != "backup-policy" {
			t.Errorf("name = %q, want backup-policy", data.Name)
		}
		if !data.Enabled {
			t.Error("enabled = false, want true (default)")
		}
		if data.ID == "" {
			t.Error("id is empty")
		}
	})

	t.Run("returns 400 when name is missing", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		delete(body, "name")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when agent_id is missing", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		delete(body, "agent_id")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when schedule is missing", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		delete(body, "schedule")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when schedule is invalid cron", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["schedule"] = "not-a-cron-expression"
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when sources is missing", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		delete(body, "sources")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when repo_password is missing", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		delete(body, "repo_password")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when repo_password is too short", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["repo_password"] = "1234567"
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when a source is flag-like, even for an admin", func(t *testing.T) {
		// Regression test for GHSA-263g-c333-jcjq / GHSA-75rg-4ppf-pq7g: sources
		// are rejected for looking like a restic flag, not gated by admin
		// status like hooks are — an admin token must be rejected too, proving
		// this is a validation rule and not a privilege check.
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["sources"] = `[{"type":"directory","path":"--password-command=touch /tmp/pwned"}]`
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 403 for a non-admin", func(t *testing.T) {
		// The user role is read-only: a policy decides what an agent backs up
		// and where the data goes.
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		resp := e.post(t, "/api/v1/policies", e.userToken(t), validPolicy(agentID.String()))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 403 when non-admin sets hook_pre_backup", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["hook_pre_backup"] = `{"command":"/usr/local/bin/pre-backup.sh"}`
		resp := e.post(t, "/api/v1/policies", e.userToken(t), body)
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 403 when non-admin sets a command source", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["sources"] = `[{"type":"command","path":"pg_dump mydb","label":"pgdump"}]`
		resp := e.post(t, "/api/v1/policies", e.userToken(t), body)
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 201 when admin sets a command source", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		body := validPolicy(agentID)
		body["sources"] = `[{"type":"command","path":"pg_dump mydb","label":"pgdump"}]`
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusCreated)
	})

	t.Run("returns 400 when a command source has an invalid name", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["sources"] = `[{"type":"command","path":"pg_dump mydb","label":"has space"}]`
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when hook_pre_backup contains shell injection", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["hook_pre_backup"] = `{"command":"echo $(cat /etc/passwd)"}`
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when hook_pre_backup hides shell injection behind a JSON escape", func(t *testing.T) {
		// Regression test for SEC-32: the agent decodes \u0024( into $( and runs it.
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["hook_pre_backup"] = `{"command":"echo \u0024(cat /etc/passwd)"}`
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when hook_pre_backup is not the JSON the agent runs", func(t *testing.T) {
		e := newTestEnv(t)
		body := validPolicy(uuid.New().String())
		body["hook_pre_backup"] = "pg_dump mydb"
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/policies", "", validPolicy(uuid.New().String()))
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("use_destination_password resolves the password from the destination, never from the request", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		dest := createDBDestination(t, e.deps, "imported", "rclone")
		dest.RepoPassword = "captured-at-import"
		if err := e.deps.dests.Update(context.Background(), dest); err != nil {
			t.Fatalf("Update: %v", err)
		}

		body := validPolicy(agentID)
		delete(body, "repo_password")
		body["use_destination_password"] = true
		body["destinations"] = []map[string]any{{"destination_id": dest.ID.String(), "priority": 0}}

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusCreated)

		var created struct {
			ID string `json:"id"`
		}
		decodeData(t, resp, &created)
		id, err := uuid.Parse(created.ID)
		if err != nil {
			t.Fatalf("parse id: %v", err)
		}
		policy, err := e.deps.policies.GetByID(context.Background(), id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if string(policy.RepoPassword) != "captured-at-import" {
			t.Errorf("RepoPassword = %q, want the destination's stored password", policy.RepoPassword)
		}
	})

	t.Run("use_destination_password fails when the destination has no stored password", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		dest := createDBDestination(t, e.deps, "fresh", "rclone")

		body := validPolicy(agentID)
		delete(body, "repo_password")
		body["use_destination_password"] = true
		body["destinations"] = []map[string]any{{"destination_id": dest.ID.String(), "priority": 0}}

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("use_destination_password fails when selected destinations disagree", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		destA := createDBDestination(t, e.deps, "imported-a", "rclone")
		destA.RepoPassword = "password-a"
		if err := e.deps.dests.Update(context.Background(), destA); err != nil {
			t.Fatalf("Update destA: %v", err)
		}
		destB := createDBDestination(t, e.deps, "imported-b", "rclone")
		destB.RepoPassword = "password-b"
		if err := e.deps.dests.Update(context.Background(), destB); err != nil {
			t.Fatalf("Update destB: %v", err)
		}

		body := validPolicy(agentID)
		delete(body, "repo_password")
		body["use_destination_password"] = true
		body["destinations"] = []map[string]any{
			{"destination_id": destA.ID.String(), "priority": 0},
			{"destination_id": destB.ID.String(), "priority": 1},
		}

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("use_destination_password resolves the password from an s3 destination too", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		dest := createDBDestination(t, e.deps, "imported-s3", "s3")
		dest.RepoPassword = "captured-at-import"
		if err := e.deps.dests.Update(context.Background(), dest); err != nil {
			t.Fatalf("Update: %v", err)
		}

		body := validPolicy(agentID)
		delete(body, "repo_password")
		body["use_destination_password"] = true
		body["destinations"] = []map[string]any{{"destination_id": dest.ID.String(), "priority": 0}}

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusCreated)

		var created struct {
			ID string `json:"id"`
		}
		decodeData(t, resp, &created)
		id, err := uuid.Parse(created.ID)
		if err != nil {
			t.Fatalf("parse id: %v", err)
		}
		policy, err := e.deps.policies.GetByID(context.Background(), id)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if string(policy.RepoPassword) != "captured-at-import" {
			t.Errorf("RepoPassword = %q, want the destination's stored password", policy.RepoPassword)
		}
	})

	t.Run("use_destination_password fails when an s3 and an rclone destination disagree", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		destA := createDBDestination(t, e.deps, "imported-s3", "s3")
		destA.RepoPassword = "password-a"
		if err := e.deps.dests.Update(context.Background(), destA); err != nil {
			t.Fatalf("Update destA: %v", err)
		}
		destB := createDBDestination(t, e.deps, "imported-rclone", "rclone")
		destB.RepoPassword = "password-b"
		if err := e.deps.dests.Update(context.Background(), destB); err != nil {
			t.Fatalf("Update destB: %v", err)
		}

		body := validPolicy(agentID)
		delete(body, "repo_password")
		body["use_destination_password"] = true
		body["destinations"] = []map[string]any{
			{"destination_id": destA.ID.String(), "priority": 0},
			{"destination_id": destB.ID.String(), "priority": 1},
		}

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body)
		assertStatus(t, resp, http.StatusBadRequest)
	})
}

func TestPolicyHandler_Update(t *testing.T) {
	t.Run("updates policy name", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "original", agentID)

		name := "updated"
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"name": &name,
		})
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Name string `json:"name"`
		}
		decodeData(t, resp, &data)
		if data.Name != "updated" {
			t.Errorf("name = %q, want updated", data.Name)
		}
	})

	t.Run("refuses to change repo_password", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)
		stored := string(policy.RepoPassword)

		// The stored password is the key of the restic repository: replacing
		// it without changing the repository's key breaks every backup.
		for _, pw := range []string{"", "1234567", "a-valid-new-password"} {
			resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
				"repo_password": &pw,
			})
			assertStatus(t, resp, http.StatusBadRequest)
		}

		got, err := e.deps.policies.GetByID(context.Background(), policy.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if string(got.RepoPassword) != stored {
			t.Errorf("repo_password changed to %q, want %q", got.RepoPassword, stored)
		}
	})

	t.Run("returns 400 when setting empty name", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		empty := ""
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"name": &empty,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when schedule is invalid", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		bad := "not-cron"
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"schedule": &bad,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 404 for non-existent policy", func(t *testing.T) {
		e := newTestEnv(t)
		name := "x"
		resp := e.patch(t, "/api/v1/policies/00000000-0000-0000-0000-000000000001", e.adminToken(t), map[string]any{
			"name": &name,
		})
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 400 when hook contains path traversal", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		hook := `{"command":"cat ../../etc/passwd"}`
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"hook_pre_backup": &hook,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when updating with a flag-like source, storage unchanged", func(t *testing.T) {
		// Regression test for GHSA-263g-c333-jcjq / GHSA-75rg-4ppf-pq7g.
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		badSources := `[{"type":"directory","path":"--password-command=touch /tmp/pwned"}]`
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"sources": &badSources,
		})
		assertStatus(t, resp, http.StatusBadRequest)

		getResp := e.get(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
		assertStatus(t, getResp, http.StatusOK)
		var data struct {
			Sources string `json:"sources"`
		}
		decodeData(t, getResp, &data)
		if data.Sources != policy.Sources {
			t.Errorf("sources = %q, want unchanged %q", data.Sources, policy.Sources)
		}
	})

	t.Run("returns 403 when a non-admin updates a policy", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		newSources := `[{"type":"directory","path":"/var/backups"}]`
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.userToken(t), map[string]any{
			"sources": &newSources,
		})
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 403 when non-admin adds a command source", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID
		policy := createDBPolicy(t, e.deps, "policy", agentID)

		newSources := `[{"type":"directory","path":"/data"},{"type":"command","path":"pg_dump mydb","label":"pgdump"}]`
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.userToken(t), map[string]any{
			"sources": &newSources,
		})
		assertStatus(t, resp, http.StatusForbidden)
	})
}

func TestPolicyHandler_Delete(t *testing.T) {
	t.Run("admin can delete policy", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "to-delete", createDBAgent(t, e.deps, "test-agent").ID)

		resp := e.del(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)
	})

	t.Run("wipes the stored repository password", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "to-wipe", createDBAgent(t, e.deps, "test-agent").ID)

		resp := e.del(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)

		var row struct {
			RepoPassword string
			Deleted      bool
		}
		if err := e.deps.gdb.Raw(`SELECT repo_password, deleted_at IS NOT NULL AS deleted FROM policies WHERE id = ?`, policy.ID).
			Scan(&row).Error; err != nil {
			t.Fatalf("read policy row: %v", err)
		}
		if !row.Deleted {
			t.Error("deleted_at is NULL, want the row soft-deleted")
		}
		if row.RepoPassword != "" {
			t.Errorf("repo_password = %q, want wiped", row.RepoPassword)
		}

		// A second delete of the same policy is a 404, not a re-wipe.
		resp = e.del(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 403 for non-admin user", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "protected", createDBAgent(t, e.deps, "test-agent").ID)

		resp := e.del(t, "/api/v1/policies/"+policy.ID.String(), e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 404 for non-existent policy", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/policies/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/policies/00000000-0000-0000-0000-000000000001", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

// TestPolicyHandler_Trigger locks the message shown by the GUI when "Run now"
// is used on a disabled policy (#287): it must tell the user how to fix it.
func TestPolicyHandler_Trigger(t *testing.T) {
	t.Run("returns 409 with an actionable message for a disabled policy", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "disabled", createDBAgent(t, e.deps, "test-agent").ID)
		policy.Enabled = false
		if err := e.deps.policies.Update(context.Background(), policy); err != nil {
			t.Fatalf("disable policy: %v", err)
		}

		resp := e.post(t, "/api/v1/policies/"+policy.ID.String()+"/trigger", e.adminToken(t), nil)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusConflict)
		}
		var body struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if want := "This policy is disabled. Enable it to run a backup."; body.Error.Message != want {
			t.Errorf("message = %q, want %q", body.Error.Message, want)
		}
	})

	t.Run("returns 404 for non-existent policy", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/policies/00000000-0000-0000-0000-000000000001/trigger", e.adminToken(t), nil)
		assertStatus(t, resp, http.StatusNotFound)
	})
}

// TestPolicyHandler_ResumeInterrupted locks the create/update contract for the
// resume option. Worth its own test because db.Policy.ResumeInterrupted carries
// no GORM default tag: were one added, GORM would drop an explicit false from the
// INSERT and silently turn it into true.
func TestPolicyHandler_ResumeInterrupted(t *testing.T) {
	body := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "laptop-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}
	type policyBody struct {
		ID                string `json:"id"`
		ResumeInterrupted bool   `json:"resume_interrupted"`
	}

	t.Run("defaults to enabled when omitted", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		if !data.ResumeInterrupted {
			t.Error("resume_interrupted = false, want true when the field is omitted")
		}
	})

	t.Run("honours an explicit false on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["resume_interrupted"] = false

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		if data.ResumeInterrupted {
			t.Error("resume_interrupted = true, want false as requested")
		}

		// And it survives a round trip through the database.
		stored, err := e.deps.policies.GetByID(context.Background(), mustParsePolicyUUID(t, data.ID))
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if stored.ResumeInterrupted {
			t.Error("stored policy has resume_interrupted = true, want false")
		}
	})

	t.Run("can be toggled off and back on", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)
		var created policyBody
		decodeData(t, resp, &created)

		for _, want := range []bool{false, true} {
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{
				"resume_interrupted": want,
			})
			assertStatus(t, resp, http.StatusOK)

			var updated policyBody
			decodeData(t, resp, &updated)
			if updated.ResumeInterrupted != want {
				t.Errorf("resume_interrupted = %v after PATCH, want %v", updated.ResumeInterrupted, want)
			}
		}
	})
}

// TestPolicyHandler_NotifyOverride locks the create/update contract for the
// per-policy notification override.
func TestPolicyHandler_NotifyOverride(t *testing.T) {
	body := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "notify-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}
	type policyBody struct {
		ID              string `json:"id"`
		NotifyOnSuccess string `json:"notify_on_success"`
		NotifyOnFailure string `json:"notify_on_failure"`
	}

	t.Run("defaults to inherit when omitted", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		if data.NotifyOnSuccess != db.NotifyInherit || data.NotifyOnFailure != db.NotifyInherit {
			t.Errorf("overrides = %q/%q, want inherit/inherit", data.NotifyOnSuccess, data.NotifyOnFailure)
		}
	})

	t.Run("stores explicit values on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["notify_on_success"] = db.NotifyAlways
		b["notify_on_failure"] = db.NotifyNever

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		stored, err := e.deps.policies.GetByID(context.Background(), mustParsePolicyUUID(t, data.ID))
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if stored.NotifyOnSuccess != db.NotifyAlways || stored.NotifyOnFailure != db.NotifyNever {
			t.Errorf("stored overrides = %q/%q, want always/never", stored.NotifyOnSuccess, stored.NotifyOnFailure)
		}
	})

	t.Run("can be changed and reset to inherit", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)
		var created policyBody
		decodeData(t, resp, &created)

		for _, want := range []string{db.NotifyNever, db.NotifyInherit} {
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{
				"notify_on_success": want,
				"notify_on_failure": want,
			})
			assertStatus(t, resp, http.StatusOK)

			var updated policyBody
			decodeData(t, resp, &updated)
			if updated.NotifyOnSuccess != want || updated.NotifyOnFailure != want {
				t.Errorf("overrides = %q/%q after PATCH, want %q", updated.NotifyOnSuccess, updated.NotifyOnFailure, want)
			}
		}
	})

	t.Run("rejects an unknown value", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["notify_on_success"] = "sometimes"
		assertStatus(t, e.post(t, "/api/v1/policies", e.adminToken(t), b), http.StatusBadRequest)

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)
		var created policyBody
		decodeData(t, resp, &created)
		resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{
			"notify_on_failure": "",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})
}

// TestPolicyHandler_ExcludeOptions locks the create/update contract for the
// exclude_caches, exclude_if_present and one_file_system options.
func TestPolicyHandler_ExcludeOptions(t *testing.T) {
	body := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "exclude-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}
	type policyBody struct {
		ID               string `json:"id"`
		ExcludeCaches    bool   `json:"exclude_caches"`
		ExcludeIfPresent string `json:"exclude_if_present"`
		OneFileSystem    bool   `json:"one_file_system"`
	}

	t.Run("default to off when omitted", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		if data.ExcludeCaches || data.OneFileSystem || data.ExcludeIfPresent != "[]" {
			t.Errorf("options = %+v, want both off and exclude_if_present []", data)
		}
	})

	t.Run("stores explicit values on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["exclude_caches"] = true
		b["exclude_if_present"] = `[".nobackup"]`
		b["one_file_system"] = true

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		stored, err := e.deps.policies.GetByID(context.Background(), mustParsePolicyUUID(t, data.ID))
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if !stored.ExcludeCaches || !stored.OneFileSystem || stored.ExcludeIfPresent != `[".nobackup"]` {
			t.Errorf("stored options = %v/%q/%v, want true/[\".nobackup\"]/true",
				stored.ExcludeCaches, stored.ExcludeIfPresent, stored.OneFileSystem)
		}
	})

	t.Run("can be changed and cleared", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)
		var created policyBody
		decodeData(t, resp, &created)

		for _, tc := range []struct {
			on        bool
			ifPresent string
			want      string
		}{
			{true, `[".nobackup",".git:"]`, `[".nobackup",".git:"]`},
			{false, "", "[]"},
		} {
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{
				"exclude_caches":     tc.on,
				"exclude_if_present": tc.ifPresent,
				"one_file_system":    tc.on,
			})
			assertStatus(t, resp, http.StatusOK)

			var updated policyBody
			decodeData(t, resp, &updated)
			if updated.ExcludeCaches != tc.on || updated.OneFileSystem != tc.on || updated.ExcludeIfPresent != tc.want {
				t.Errorf("options after PATCH = %+v, want %v/%q/%v", updated, tc.on, tc.want, tc.on)
			}
		}
	})

	t.Run("rejects an exclude_if_present entry without a file name", func(t *testing.T) {
		for _, v := range []string{`not json`, `[""]`, `["  "]`, `[":header"]`, `[1]`} {
			e := newTestEnv(t)
			agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
			b := body(agentID)
			b["exclude_if_present"] = v
			assertStatus(t, e.post(t, "/api/v1/policies", e.adminToken(t), b), http.StatusBadRequest)

			resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
			assertStatus(t, resp, http.StatusCreated)
			var created policyBody
			decodeData(t, resp, &created)
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{
				"exclude_if_present": v,
			})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})
}

func mustParsePolicyUUID(t *testing.T, s string) uuid.UUID {
	t.Helper()
	id, err := uuid.Parse(s)
	if err != nil {
		t.Fatalf("parse policy id %q: %v", s, err)
	}
	return id
}

// TestPolicyHandler_HealthcheckURL locks the create/update contract for the
// per-policy Healthchecks ping URL (issue #294): validated, admin-only.
func TestPolicyHandler_HealthcheckURL(t *testing.T) {
	const pingURL = "https://hc-ping.com/5f0c9f9e-1f1e-4e5b-9c7a-1b2c3d4e5f60"
	body := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "hc-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}
	type policyBody struct {
		ID             string `json:"id"`
		HealthcheckURL string `json:"healthcheck_url"`
	}

	t.Run("admin sets it on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["healthcheck_url"] = pingURL

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)
		var data policyBody
		decodeData(t, resp, &data)
		if data.HealthcheckURL != pingURL {
			t.Errorf("healthcheck_url = %q, want %q", data.HealthcheckURL, pingURL)
		}
	})

	t.Run("non-admin cannot set it on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["healthcheck_url"] = pingURL
		assertStatus(t, e.post(t, "/api/v1/policies", e.userToken(t), b), http.StatusForbidden)
	})

	t.Run("rejects an invalid URL", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["healthcheck_url"] = "hc-ping.com/abc"
		assertStatus(t, e.post(t, "/api/v1/policies", e.adminToken(t), b), http.StatusBadRequest)

		p := createDBPolicy(t, e.deps, "p", mustParsePolicyUUID(t, agentID))
		resp := e.patch(t, "/api/v1/policies/"+p.ID.String(), e.adminToken(t), map[string]any{
			"healthcheck_url": "ftp://hc-ping.com/abc",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("update is admin-only", func(t *testing.T) {
		e := newTestEnv(t)
		agent := createDBAgent(t, e.deps, "test-agent")
		p := createDBPolicy(t, e.deps, "p", agent.ID)
		path := "/api/v1/policies/" + p.ID.String()

		assertStatus(t, e.patch(t, path, e.userToken(t), map[string]any{"healthcheck_url": pingURL}), http.StatusForbidden)

		resp := e.patch(t, path, e.adminToken(t), map[string]any{"healthcheck_url": pingURL})
		assertStatus(t, resp, http.StatusOK)
		var data policyBody
		decodeData(t, resp, &data)
		if data.HealthcheckURL != pingURL {
			t.Errorf("healthcheck_url = %q after PATCH, want %q", data.HealthcheckURL, pingURL)
		}

		resp = e.patch(t, path, e.adminToken(t), map[string]any{"healthcheck_url": ""})
		assertStatus(t, resp, http.StatusOK)
		decodeData(t, resp, &data)
		if data.HealthcheckURL != "" {
			t.Errorf("healthcheck_url = %q after clearing, want empty", data.HealthcheckURL)
		}
	})
}

// TestPolicyHandler_TestHealthcheck covers the policy form's "Send test ping".
func TestPolicyHandler_TestHealthcheck(t *testing.T) {
	var gotPath string
	status := http.StatusOK
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(status)
	}))
	t.Cleanup(target.Close)

	e := newTestEnv(t)
	const path = "/api/v1/policies/healthcheck/test"

	assertStatus(t, e.post(t, path, e.userToken(t), map[string]any{"url": target.URL + "/abc"}), http.StatusForbidden)
	assertStatus(t, e.post(t, path, e.adminToken(t), map[string]any{"url": "not a url"}), http.StatusBadRequest)

	assertStatus(t, e.post(t, path, e.adminToken(t), map[string]any{"url": target.URL + "/abc"}), http.StatusOK)
	if gotPath != "/abc/log" {
		t.Errorf("test ping path = %q, want /abc/log", gotPath)
	}

	status = http.StatusNotFound
	assertStatus(t, e.post(t, path, e.adminToken(t), map[string]any{"url": target.URL + "/abc"}), http.StatusUnprocessableEntity)
}

// TestPolicyHandler_Destinations covers R-08 and R-09: the destination list of
// a create or update is checked before anything is written, so a bad entry
// leaves the policy as it was instead of half-saved.
func TestPolicyHandler_Destinations(t *testing.T) {
	ctx := context.Background()
	entries := func(ids ...string) []map[string]any {
		out := make([]map[string]any, len(ids))
		for i, id := range ids {
			out[i] = map[string]any{"destination_id": id, "priority": i}
		}
		return out
	}
	destIDs := func(t *testing.T, e *testEnv, policyID uuid.UUID) []uuid.UUID {
		t.Helper()
		dests, err := e.deps.policies.GetDestinations(ctx, policyID)
		if err != nil {
			t.Fatalf("GetDestinations: %v", err)
		}
		ids := make([]uuid.UUID, len(dests))
		for i, d := range dests {
			ids[i] = d.DestinationID
		}
		return ids
	}
	// badLists returns, for a setup with destinations a and b, the lists
	// that must be refused, each with one bad entry after a valid one.
	badLists := func(t *testing.T, e *testEnv, a, b *db.Destination) map[string][]map[string]any {
		t.Helper()
		deleted := createDBDestination(t, e.deps, "deleted", "local")
		if err := e.deps.dests.Delete(ctx, deleted.ID); err != nil {
			t.Fatalf("delete destination: %v", err)
		}
		return map[string][]map[string]any{
			"invalid id":          entries(b.ID.String(), "not-a-uuid"),
			"unknown destination": entries(b.ID.String(), uuid.New().String()),
			"deleted destination": entries(b.ID.String(), deleted.ID.String()),
			"listed twice":        entries(b.ID.String(), b.ID.String()),
		}
	}

	t.Run("create refuses a bad entry and creates nothing", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "agent").ID.String()
		a := createDBDestination(t, e.deps, "a", "local")
		b := createDBDestination(t, e.deps, "b", "local")
		for name, list := range badLists(t, e, a, b) {
			resp := e.post(t, "/api/v1/policies", e.adminToken(t), map[string]any{
				"name": "p", "agent_id": agentID, "schedule": "@daily",
				"sources": `[{"type":"directory","path":"/data"}]`, "repo_password": "supersecret",
				"destinations": list,
			})
			assertStatus(t, resp, http.StatusBadRequest)
			var n int64
			if err := e.deps.gdb.Model(&db.Policy{}).Count(&n).Error; err != nil {
				t.Fatalf("count: %v", err)
			}
			if n != 0 {
				t.Errorf("%s: %d policies created, want none", name, n)
			}
		}
	})

	t.Run("create saves every destination", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "agent").ID.String()
		a := createDBDestination(t, e.deps, "a", "local")
		b := createDBDestination(t, e.deps, "b", "local")
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), map[string]any{
			"name": "p", "agent_id": agentID, "schedule": "@daily",
			"sources": `[{"type":"directory","path":"/data"}]`, "repo_password": "supersecret",
			"destinations": entries(a.ID.String(), b.ID.String()),
		})
		assertStatus(t, resp, http.StatusCreated)
		var data struct {
			ID uuid.UUID `json:"id"`
		}
		decodeData(t, resp, &data)
		if got := destIDs(t, e, data.ID); !slices.Equal(got, []uuid.UUID{a.ID, b.ID}) {
			t.Errorf("destinations = %v, want %v", got, []uuid.UUID{a.ID, b.ID})
		}
	})

	t.Run("update refuses a bad entry and changes nothing", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "original", createDBAgent(t, e.deps, "agent").ID)
		a := createDBDestination(t, e.deps, "a", "local")
		b := createDBDestination(t, e.deps, "b", "local")
		if err := e.deps.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: a.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}
		for name, list := range badLists(t, e, a, b) {
			resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
				"name":         "renamed",
				"destinations": list,
			})
			assertStatus(t, resp, http.StatusBadRequest)
			if got := destIDs(t, e, policy.ID); !slices.Equal(got, []uuid.UUID{a.ID}) {
				t.Errorf("%s: destinations = %v, want the original %v", name, got, a.ID)
			}
			stored, err := e.deps.policies.GetByID(ctx, policy.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if stored.Name != "original" {
				t.Errorf("%s: name = %q, want the original", name, stored.Name)
			}
		}
	})

	t.Run("update replaces the destinations", func(t *testing.T) {
		e := newTestEnv(t)
		policy := createDBPolicy(t, e.deps, "original", createDBAgent(t, e.deps, "agent").ID)
		a := createDBDestination(t, e.deps, "a", "local")
		b := createDBDestination(t, e.deps, "b", "local")
		if err := e.deps.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: a.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}
		resp := e.patch(t, "/api/v1/policies/"+policy.ID.String(), e.adminToken(t), map[string]any{
			"name":         "renamed",
			"destinations": entries(b.ID.String()),
		})
		assertStatus(t, resp, http.StatusOK)
		if got := destIDs(t, e, policy.ID); !slices.Equal(got, []uuid.UUID{b.ID}) {
			t.Errorf("destinations = %v, want %v", got, []uuid.UUID{b.ID})
		}
	})
}

// TestPolicyHandler_RateLimits locks the create/update contract for the
// limit_upload_kib and limit_download_kib options.
func TestPolicyHandler_RateLimits(t *testing.T) {
	body := func(agentID string) map[string]any {
		return map[string]any{
			"name":          "limited-policy",
			"agent_id":      agentID,
			"schedule":      "@daily",
			"sources":       `[{"type":"directory","path":"/data"}]`,
			"repo_password": "supersecret",
		}
	}
	type policyBody struct {
		ID               string `json:"id"`
		LimitUploadKiB   int    `json:"limit_upload_kib"`
		LimitDownloadKiB int    `json:"limit_download_kib"`
	}

	t.Run("default to 0 when omitted", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		if data.LimitUploadKiB != 0 || data.LimitDownloadKiB != 0 {
			t.Errorf("limits = %d/%d, want 0/0", data.LimitUploadKiB, data.LimitDownloadKiB)
		}
	})

	t.Run("stores explicit values on create", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["limit_upload_kib"] = 512
		b["limit_download_kib"] = 10240

		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)

		var data policyBody
		decodeData(t, resp, &data)
		stored, err := e.deps.policies.GetByID(context.Background(), mustParsePolicyUUID(t, data.ID))
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		if stored.LimitUploadKiB != 512 || stored.LimitDownloadKiB != 10240 {
			t.Errorf("stored limits = %d/%d, want 512/10240", stored.LimitUploadKiB, stored.LimitDownloadKiB)
		}
	})

	t.Run("can be changed one at a time and cleared", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["limit_upload_kib"] = 512
		resp := e.post(t, "/api/v1/policies", e.adminToken(t), b)
		assertStatus(t, resp, http.StatusCreated)
		var created policyBody
		decodeData(t, resp, &created)

		for _, tc := range []struct {
			patch    map[string]any
			wantUp   int
			wantDown int
		}{
			{map[string]any{"limit_download_kib": 2048}, 512, 2048},
			{map[string]any{"name": "renamed"}, 512, 2048},
			{map[string]any{"limit_upload_kib": 0, "limit_download_kib": 0}, 0, 0},
		} {
			resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), tc.patch)
			assertStatus(t, resp, http.StatusOK)

			var updated policyBody
			decodeData(t, resp, &updated)
			if updated.LimitUploadKiB != tc.wantUp || updated.LimitDownloadKiB != tc.wantDown {
				t.Errorf("limits after PATCH %v = %d/%d, want %d/%d",
					tc.patch, updated.LimitUploadKiB, updated.LimitDownloadKiB, tc.wantUp, tc.wantDown)
			}
		}
	})

	t.Run("rejects a value out of range", func(t *testing.T) {
		for _, field := range []string{"limit_upload_kib", "limit_download_kib"} {
			for _, v := range []any{-1, 10*1024*1024 + 1, "512"} {
				e := newTestEnv(t)
				agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
				b := body(agentID)
				b[field] = v
				assertStatus(t, e.post(t, "/api/v1/policies", e.adminToken(t), b), http.StatusBadRequest)

				resp := e.post(t, "/api/v1/policies", e.adminToken(t), body(agentID))
				assertStatus(t, resp, http.StatusCreated)
				var created policyBody
				decodeData(t, resp, &created)
				resp = e.patch(t, "/api/v1/policies/"+created.ID, e.adminToken(t), map[string]any{field: v})
				assertStatus(t, resp, http.StatusBadRequest)
			}
		}
	})

	t.Run("accepts the maximum", func(t *testing.T) {
		e := newTestEnv(t)
		agentID := createDBAgent(t, e.deps, "test-agent").ID.String()
		b := body(agentID)
		b["limit_upload_kib"] = maxRateLimitKiB
		assertStatus(t, e.post(t, "/api/v1/policies", e.adminToken(t), b), http.StatusCreated)
	})
}
