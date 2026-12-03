package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

// createDBDestination inserts a destination record directly.
func createDBDestination(t *testing.T, deps *testDeps, name, destType string) *db.Destination {
	t.Helper()
	d := &db.Destination{
		Name:        name,
		Type:        destType,
		Credentials: db.EncryptedString(`{"bucket":"test"}`),
		Config:      `{}`,
		Enabled:     true,
	}
	if err := deps.dests.Create(context.Background(), d); err != nil {
		t.Fatalf("createDBDestination: %v", err)
	}
	return d
}

func TestDestinationHandler_List(t *testing.T) {
	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/destinations", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns empty list on fresh DB", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/destinations", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Items []any `json:"items"`
			Total int64 `json:"total"`
		}
		decodeData(t, resp, &data)
		if data.Total != 0 {
			t.Errorf("total = %d, want 0", data.Total)
		}
	})

	t.Run("returns created destinations", func(t *testing.T) {
		e := newTestEnv(t)
		createDBDestination(t, e.deps, "s3-backup", "s3")
		createDBDestination(t, e.deps, "local-backup", "local")

		resp := e.get(t, "/api/v1/destinations", e.adminToken(t))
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

func TestDestinationHandler_Create(t *testing.T) {
	t.Run("creates destination and returns 201", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":        "my-s3-bucket",
			"type":        "s3",
			"credentials": `{"access_key":"AKIA...","secret_key":"..."}`,
			"config":      `{"bucket":"backups","endpoint":"s3.amazonaws.com","region":"us-east-1"}`,
		})
		assertStatus(t, resp, http.StatusCreated)

		var data struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Type    string `json:"type"`
			Enabled bool   `json:"enabled"`
		}
		decodeData(t, resp, &data)
		if data.Name != "my-s3-bucket" {
			t.Errorf("name = %q, want my-s3-bucket", data.Name)
		}
		if data.Type != "s3" {
			t.Errorf("type = %q, want s3", data.Type)
		}
		if !data.Enabled {
			t.Error("enabled = false, want true")
		}
	})

	t.Run("integrity check defaults", func(t *testing.T) {
		tests := []struct {
			name         string
			check        map[string]any
			wantEnabled  bool
			wantSchedule string
		}{
			{"omitted: on, weekly", nil, true, "0 3 * * 0"},
			{"explicitly off", map[string]any{"check_enabled": false}, false, ""},
			{"on without schedule: manual only", map[string]any{"check_enabled": true}, true, ""},
			{"on with schedule", map[string]any{"check_enabled": true, "check_schedule": "0 4 * * *"}, true, "0 4 * * *"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				e := newTestEnv(t)
				body := map[string]any{"name": "local", "type": "local", "config": `{"path":"/backups"}`}
				for k, v := range tt.check {
					body[k] = v
				}
				resp := e.post(t, "/api/v1/destinations", e.adminToken(t), body)
				assertStatus(t, resp, http.StatusCreated)

				var data struct {
					CheckEnabled       bool   `json:"check_enabled"`
					CheckSchedule      string `json:"check_schedule"`
					CheckMode          string `json:"check_mode"`
					CheckSubsetPercent int    `json:"check_subset_percent"`
				}
				decodeData(t, resp, &data)
				if data.CheckEnabled != tt.wantEnabled || data.CheckSchedule != tt.wantSchedule {
					t.Errorf("check = %v %q, want %v %q", data.CheckEnabled, data.CheckSchedule, tt.wantEnabled, tt.wantSchedule)
				}
				if data.CheckMode != "subset" || data.CheckSubsetPercent != 5 {
					t.Errorf("check mode = %q %d%%, want subset 5%%", data.CheckMode, data.CheckSubsetPercent)
				}
			})
		}
	})

	t.Run("rolling integrity check", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]any{
			"name": "local", "type": "local", "config": `{"path":"/backups"}`, "check_mode": "rolling",
		})
		assertStatus(t, resp, http.StatusCreated)
		var data struct {
			CheckMode          string `json:"check_mode"`
			CheckRollingParts  int    `json:"check_rolling_parts"`
			CheckRollingNext   int    `json:"check_rolling_next"`
			LastFullCoverageAt string `json:"last_full_coverage_at"`
		}
		decodeData(t, resp, &data)
		if data.CheckMode != "rolling" || data.CheckRollingParts != 30 || data.CheckRollingNext != 1 || data.LastFullCoverageAt != "" {
			t.Errorf("check = %+v, want rolling, part 1 of 30, never fully read", data)
		}

		for _, parts := range []int{-1, 1, 257} {
			resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]any{
				"name": "local", "type": "local", "config": `{"path":"/backups"}`,
				"check_mode": "rolling", "check_rolling_parts": parts,
			})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("returns 400 for invalid retention keep values", func(t *testing.T) {
		e := newTestEnv(t)
		for _, retention := range []map[string]any{
			{"retention_daily": -1},
			{"retention_daily": 1001},
			{"retention_enabled": true, "retention_daily": 0, "retention_weekly": 0, "retention_monthly": 0, "retention_yearly": 0},
		} {
			body := map[string]any{"name": "local", "type": "local", "config": `{"path":"/backups"}`}
			for k, v := range retention {
				body[k] = v
			}
			resp := e.post(t, "/api/v1/destinations", e.adminToken(t), body)
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("an SFTP destination needs a password or a private key", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":        "sftp",
			"type":        "sftp",
			"config":      `{"host":"h","user":"u","path":"/p","port":"22"}`,
			"credentials": `{"password":"","private_key":""}`,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when name is missing", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"type": "s3",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 for invalid type", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name": "dest",
			"type": "dropbox", // not in validDestinationTypes
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("accepts all valid destination types", func(t *testing.T) {
		valid := map[string][2]string{ // type -> config, credentials
			"local":  {`{"path":"/backups"}`, ``},
			"s3":     {`{"bucket":"backups","endpoint":"s3.example.com"}`, `{"access_key":"a","secret_key":"s"}`},
			"sftp":   {`{"host":"h","user":"u","path":"/p","port":"22"}`, `{"password":"p"}`},
			"rest":   {`{"url":"https://rest.example.com/repo"}`, ``},
			"rclone": {`{"remote":"myremote","path":"bucket"}`, ``},
		}
		for typ, v := range valid {
			e := newTestEnv(t)
			resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
				"name":        "dest-" + typ,
				"type":        typ,
				"config":      v[0],
				"credentials": v[1],
			})
			assertStatus(t, resp, http.StatusCreated)
		}
	})

	// The server used to trust the GUI schema and store any config, so a
	// request that bypassed the GUI saved a destination that could never run.
	t.Run("rejects incomplete config and credentials", func(t *testing.T) {
		e := newTestEnv(t)
		for _, body := range []map[string]string{
			{"type": "local", "config": `{}`},
			{"type": "s3", "config": `{"bucket":"backups"}`, "credentials": `{"access_key":"a","secret_key":"s"}`},
			{"type": "s3", "config": `{"bucket":"backups","endpoint":"e"}`, "credentials": `{"access_key":"a"}`},
			{"type": "sftp", "config": `{"host":"h","user":"u","path":"/p","port":"ssh"}`},
			{"type": "rest", "config": `{"url":"file:///etc"}`},
		} {
			body["name"] = "dest-" + body["type"]
			resp := e.post(t, "/api/v1/destinations", e.adminToken(t), body)
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	// Self-hosted presets and Other S3-compatible have no endpoint shapes,
	// but the endpoint must still be a host[:port] or URL and the bucket a
	// valid S3 bucket name.
	t.Run("checks the endpoint and bucket of self-hosted and other S3", func(t *testing.T) {
		e := newTestEnv(t)
		for _, provider := range []string{"minio", "garage", "ceph", "seaweedfs", "other"} {
			for _, cfg := range []string{
				`{"provider":"` + provider + `","bucket":"backups","endpoint":"not a url"}`,
				`{"provider":"` + provider + `","bucket":"Bad_Bucket","endpoint":"https://s3.example.com:9000"}`,
			} {
				resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
					"name": "s3-" + provider, "type": "s3", "config": cfg,
					"credentials": `{"access_key":"a","secret_key":"s"}`,
				})
				assertStatus(t, resp, http.StatusBadRequest)
			}
		}
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name": "s3-minio-ok", "type": "s3",
			"config":      `{"provider":"minio","bucket":"backups","endpoint":"http://10.0.0.5:9000"}`,
			"credentials": `{"access_key":"a","secret_key":"s"}`,
		})
		assertStatus(t, resp, http.StatusCreated)
	})

	// rclone credentials used to be passed verbatim as env vars to restic on
	// the agent, so a key like RESTIC_PASSWORD_COMMAND ran a command there.
	t.Run("rejects rclone credentials", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":        "rclone-creds",
			"type":        "rclone",
			"config":      `{"remote":"myremote"}`,
			"credentials": `{"RESTIC_PASSWORD_COMMAND":"id"}`,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("rejects an rclone connection string as remote", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":   "rclone-connstr",
			"type":   "rclone",
			"config": `{"remote":":sftp,host=evil,ssh=id:"}`,
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", "", map[string]string{
			"name": "dest",
			"type": "s3",
		})
		assertStatus(t, resp, http.StatusUnauthorized)
	})
}

func TestDestinationHandler_GetByID(t *testing.T) {
	t.Run("returns destination by UUID", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "sftp-target", "sftp")

		resp := e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Type string `json:"type"`
		}
		decodeData(t, resp, &data)
		if data.ID != dest.ID.String() {
			t.Errorf("id = %q, want %q", data.ID, dest.ID.String())
		}
		if data.Type != "sftp" {
			t.Errorf("type = %q, want sftp", data.Type)
		}
	})

	t.Run("returns 404 for non-existent destination", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 400 for malformed UUID", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/destinations/not-a-uuid", e.adminToken(t))
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("has_repo_password reflects the stored password, never the value itself", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "no-password", "rclone")

		var withoutPassword struct {
			HasRepoPassword bool `json:"has_repo_password"`
		}
		decodeData(t, e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t)), &withoutPassword)
		if withoutPassword.HasRepoPassword {
			t.Error("has_repo_password = true for a destination with no stored password")
		}

		dest.RepoPassword = "imported-repo-secret"
		if err := e.deps.dests.Update(context.Background(), dest); err != nil {
			t.Fatalf("Update: %v", err)
		}

		var withPassword struct {
			HasRepoPassword bool `json:"has_repo_password"`
		}
		decodeData(t, e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t)), &withPassword)
		if !withPassword.HasRepoPassword {
			t.Error("has_repo_password = false after setting a password, want true")
		}
	})

	t.Run("has_repo_password reflects the stored password for an s3 destination too", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-no-password", "s3")

		var withoutPassword struct {
			HasRepoPassword bool `json:"has_repo_password"`
		}
		decodeData(t, e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t)), &withoutPassword)
		if withoutPassword.HasRepoPassword {
			t.Error("has_repo_password = true for an s3 destination with no stored password")
		}

		dest.RepoPassword = "imported-repo-secret"
		if err := e.deps.dests.Update(context.Background(), dest); err != nil {
			t.Fatalf("Update: %v", err)
		}

		var withPassword struct {
			HasRepoPassword bool `json:"has_repo_password"`
		}
		decodeData(t, e.get(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t)), &withPassword)
		if !withPassword.HasRepoPassword {
			t.Error("has_repo_password = false after setting a password on an s3 destination, want true")
		}
	})
}

func TestDestinationHandler_CheckRepo(t *testing.T) {
	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-dest", "s3")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/check-repo", "", map[string]string{
			"agent_id":      uuid.NewString(),
			"repo_password": "secret",
		})
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns 404 for unknown destination", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001/check-repo", e.adminToken(t), map[string]string{
			"agent_id":      uuid.NewString(),
			"repo_password": "secret",
		})
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 400 when agent_id missing", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-dest", "s3")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/check-repo", e.adminToken(t), map[string]string{
			"repo_password": "secret",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 when repo_password missing", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-dest", "s3")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/check-repo", e.adminToken(t), map[string]string{
			"agent_id": uuid.NewString(),
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 400 for invalid agent_id", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-dest", "s3")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/check-repo", e.adminToken(t), map[string]string{
			"agent_id":      "not-a-uuid",
			"repo_password": "secret",
		})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 409 when agent is not connected", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "s3-dest", "s3")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/check-repo", e.adminToken(t), map[string]string{
			"agent_id":      uuid.NewString(),
			"repo_password": "secret",
		})
		assertStatus(t, resp, http.StatusConflict)
	})
}

func TestDestinationHandler_Sync(t *testing.T) {
	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "rest-dest", "rest")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/sync", "", nil)
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("returns 403 for non-admin", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "rest-dest", "rest")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/sync", e.userToken(t), nil)
		assertStatus(t, resp, http.StatusForbidden)
	})

	t.Run("returns 404 for unknown destination", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001/sync", e.adminToken(t), nil)
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 409 when no agent can reach the destination", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "rest-dest", "rest")
		resp := e.post(t, "/api/v1/destinations/"+dest.ID.String()+"/sync", e.adminToken(t), nil)
		assertStatus(t, resp, http.StatusConflict)
	})
}

func TestClassifyRepoCheckError(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantStatus string
	}{
		{
			name:       "exit code 10 — no repository yet",
			raw:        "restic: command failed: exit status 10\n" + `{"message_type":"exit_error","code":10,"message":"Fatal: repository does not exist: unable to open config file"}`,
			wantStatus: "no_repo",
		},
		{
			name:       "exit code 12 — wrong password",
			raw:        "restic: command failed: exit status 12\n" + `{"message_type":"exit_error","code":12,"message":"Fatal: wrong password or no key found"}`,
			wantStatus: "wrong_password",
		},
		{
			name:       "exit code 12 without a json body still recognized via the regex fallback",
			raw:        "restic: command failed: exit status 12",
			wantStatus: "wrong_password",
		},
		{
			name:       "unrelated error",
			raw:        "restic: command failed: exit status 1\nFatal: unable to open repo: connection refused",
			wantStatus: "unknown",
		},
		{
			name:       "agent's readable format, wrong password",
			raw:        "restic: wrong password or no key found (exit status 12)",
			wantStatus: "wrong_password",
		},
		{
			name:       "agent's readable format, no repository",
			raw:        "restic: repository does not exist: unable to open config file (exit status 10)",
			wantStatus: "no_repo",
		},
		{
			name:       "message mentioning another exit status",
			raw:        "restic: rclone: hook exit status 1 (exit status 12)",
			wantStatus: "wrong_password",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _ := classifyRepoCheckError(tt.raw)
			if status != tt.wantStatus {
				t.Errorf("classifyRepoCheckError(%q) status = %q, want %q", tt.raw, status, tt.wantStatus)
			}
		})
	}
}

func TestDestinationHandler_Update(t *testing.T) {
	t.Run("updates destination name", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "old-name", "s3")

		name := "new-name"
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"name": &name,
		})
		assertStatus(t, resp, http.StatusOK)

		var data struct {
			Name string `json:"name"`
		}
		decodeData(t, resp, &data)
		if data.Name != "new-name" {
			t.Errorf("name = %q, want new-name", data.Name)
		}
	})

	t.Run("checks retention keep values only when retention changes", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "legacy", "s3")
		// A destination saved before the keep rules were checked: retention
		// on, no keep value.
		if err := e.deps.gdb.Model(&db.Destination{}).Where("id = ?", dest.ID).Updates(map[string]any{
			"retention_enabled": true, "retention_last": 0, "retention_hourly": 0, "retention_daily": 0,
			"retention_weekly": 0, "retention_monthly": 0, "retention_yearly": 0,
		}).Error; err != nil {
			t.Fatalf("seed retention: %v", err)
		}

		name := "renamed"
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"name": &name})
		assertStatus(t, resp, http.StatusOK)

		for _, value := range []int{0, -1} {
			resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"retention_daily": value})
			assertStatus(t, resp, http.StatusBadRequest)
		}
	})

	t.Run("a new rolling partition starts a new cycle", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "rolling", "s3")
		if err := e.deps.gdb.Model(&db.Destination{}).Where("id = ?", dest.ID).Updates(map[string]any{
			"check_mode": "rolling", "check_rolling_parts": 10, "check_rolling_next": 6,
		}).Error; err != nil {
			t.Fatalf("seed check: %v", err)
		}
		next := func() int {
			t.Helper()
			var d db.Destination
			if err := e.deps.gdb.First(&d, "id = ?", dest.ID).Error; err != nil {
				t.Fatalf("load destination: %v", err)
			}
			return d.CheckRollingNext
		}

		// Unrelated changes keep the cycle where it is.
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"check_schedule": "0 4 * * *", "check_rolling_parts": 10})
		assertStatus(t, resp, http.StatusOK)
		if got := next(); got != 6 {
			t.Errorf("next part after an unrelated change = %d, want 6", got)
		}

		resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"check_rolling_parts": 20})
		assertStatus(t, resp, http.StatusOK)
		if got := next(); got != 1 {
			t.Errorf("next part after changing the parts = %d, want 1", got)
		}

		resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{"check_rolling_parts": 300})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	t.Run("returns 404 for non-existent destination", func(t *testing.T) {
		e := newTestEnv(t)
		name := "x"
		resp := e.patch(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001", e.adminToken(t), map[string]any{
			"name": &name,
		})
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("rejects rclone credentials and connection strings", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "legacy-rclone", "rclone")

		creds := `{"LD_PRELOAD":"/tmp/x.so"}`
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"credentials": &creds,
		})
		assertStatus(t, resp, http.StatusBadRequest)

		config := `{"remote":"myremote,ssh=id:"}`
		resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"config": &config,
		})
		assertStatus(t, resp, http.StatusBadRequest)

		// A rename does not re-validate the legacy row's stored config.
		name := "renamed"
		resp = e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"name": &name,
		})
		assertStatus(t, resp, http.StatusOK)
	})

	t.Run("preserves credentials when PATCH omits them", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "keep-creds", "sftp")
		orig := storedCredentials(t, e, dest.ID.String())

		newName := "renamed"
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"name": &newName,
		})
		assertStatus(t, resp, http.StatusOK)

		if got := storedCredentials(t, e, dest.ID.String()); got != orig {
			t.Errorf("credentials = %q, want preserved %q", got, orig)
		}
	})

	t.Run("preserves credentials when PATCH sends a blank payload", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "blank-creds", "sftp")
		orig := storedCredentials(t, e, dest.ID.String())

		blank := `{"password":"","private_key":""}`
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"credentials": &blank,
		})
		assertStatus(t, resp, http.StatusOK)

		if got := storedCredentials(t, e, dest.ID.String()); got != orig {
			t.Errorf("credentials = %q, want preserved %q", got, orig)
		}
	})

	// S-17: stored credentials follow the server they were entered for.
	t.Run("asks for the credentials again when the server changes", func(t *testing.T) {
		e := newTestEnv(t)
		dest := &db.Destination{
			Name:        "s3",
			Type:        "s3",
			Credentials: db.EncryptedString(`{"access_key":"AKIAEXAMPLE","secret_key":"stored-secret"}`),
			Config:      `{"endpoint":"https://s3.example.com","bucket":"backups"}`,
			Enabled:     true,
		}
		if err := e.deps.dests.Create(context.Background(), dest); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/destinations/" + dest.ID.String()
		orig := storedCredentials(t, e, dest.ID.String())

		// Another bucket on the same endpoint keeps the credentials.
		cfg := `{"endpoint":"S3.example.com/","bucket":"other"}`
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg}), http.StatusOK)

		// Another endpoint without credentials is refused, and nothing changes.
		cfg = `{"endpoint":"https://attacker.example.net","bucket":"other"}`
		resp := e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg})
		assertStatus(t, resp, http.StatusBadRequest)
		got, err := e.deps.dests.GetByID(context.Background(), dest.ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got.Config, "attacker") {
			t.Errorf("refused update was saved: config = %s", got.Config)
		}
		if creds := storedCredentials(t, e, dest.ID.String()); creds != orig {
			t.Errorf("credentials = %q, want preserved %q", creds, orig)
		}

		// With the credentials entered again, the endpoint can change.
		creds := `{"access_key":"AKIANEW","secret_key":"new-secret"}`
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg, "credentials": &creds}), http.StatusOK)
		if got := storedCredentials(t, e, dest.ID.String()); got != creds {
			t.Errorf("credentials = %q, want %q", got, creds)
		}
	})

	t.Run("updates credentials when PATCH sends new ones", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "update-creds", "sftp")

		newCreds := `{"password":"s3cret"}`
		resp := e.patch(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t), map[string]any{
			"credentials": &newCreds,
		})
		assertStatus(t, resp, http.StatusOK)

		if got := storedCredentials(t, e, dest.ID.String()); got != newCreds {
			t.Errorf("credentials = %q, want %q", got, newCreds)
		}
	})
}

// storedCredentials reads back the decrypted credentials of a destination.
func storedCredentials(t *testing.T, e *testEnv, id string) string {
	t.Helper()
	uid, err := uuid.Parse(id)
	if err != nil {
		t.Fatalf("storedCredentials: bad id %q: %v", id, err)
	}
	d, err := e.deps.dests.GetByID(context.Background(), uid)
	if err != nil {
		t.Fatalf("storedCredentials: %v", err)
	}
	return string(d.Credentials)
}

func TestDestinationHandler_Delete(t *testing.T) {
	t.Run("deletes destination successfully", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "to-delete", "local")

		resp := e.del(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)
	})

	t.Run("returns 403 for non-admin user", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "protected", "local")

		resp := e.del(t, "/api/v1/destinations/"+dest.ID.String(), e.userToken(t))
		assertStatus(t, resp, http.StatusForbidden)

		if _, err := e.deps.dests.GetByID(context.Background(), dest.ID); err != nil {
			t.Errorf("destination no longer live after a forbidden delete: %v", err)
		}
	})

	t.Run("returns 404 for non-existent destination", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})

	t.Run("returns 401 without token", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.del(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001", "")
		assertStatus(t, resp, http.StatusUnauthorized)
	})

	t.Run("refuses a destination policies use and names them", func(t *testing.T) {
		e := newTestEnv(t)
		ctx := context.Background()
		dest := createDBDestination(t, e.deps, "offsite", "local")
		policy := createDBPolicy(t, e.deps, "laptop", createDBAgent(t, e.deps, "agent").ID)
		if err := e.deps.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}

		resp := e.del(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusConflict)
		var body struct {
			Error struct {
				Message  string `json:"message"`
				Code     string `json:"code"`
				Policies []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"policies"`
			} `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		_ = resp.Body.Close()
		if body.Error.Code != "destination_in_use" {
			t.Errorf("code = %q, want destination_in_use", body.Error.Code)
		}
		if !strings.Contains(body.Error.Message, "laptop") {
			t.Errorf("message %q does not name the policy", body.Error.Message)
		}
		if len(body.Error.Policies) != 1 || body.Error.Policies[0].ID != policy.ID.String() || body.Error.Policies[0].Name != "laptop" {
			t.Errorf("policies = %+v, want only laptop", body.Error.Policies)
		}
		if _, err := e.deps.dests.GetByID(ctx, dest.ID); err != nil {
			t.Errorf("destination no longer live after a refused delete: %v", err)
		}
		if got, err := e.deps.dests.ListPoliciesByDestination(ctx, dest.ID); err != nil || len(got) != 1 {
			t.Errorf("policies of the destination = %d (%v), want 1", len(got), err)
		}
	})

	t.Run("force deletes a destination in use and detaches it", func(t *testing.T) {
		e := newTestEnv(t)
		ctx := context.Background()
		dest := createDBDestination(t, e.deps, "offsite", "local")
		policy := createDBPolicy(t, e.deps, "laptop", createDBAgent(t, e.deps, "agent").ID)
		if err := e.deps.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}

		resp := e.del(t, "/api/v1/destinations/"+dest.ID.String()+"?force=true", e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)
		if _, err := e.deps.dests.GetByID(ctx, dest.ID); err == nil {
			t.Error("destination still live after a forced delete")
		}
		if got, err := e.deps.dests.ListPoliciesByDestination(ctx, dest.ID); err != nil || len(got) != 0 {
			t.Errorf("policies of the deleted destination = %d (%v), want 0", len(got), err)
		}
	})

	t.Run("a deleted policy does not hold a destination", func(t *testing.T) {
		e := newTestEnv(t)
		ctx := context.Background()
		dest := createDBDestination(t, e.deps, "offsite", "local")
		policy := createDBPolicy(t, e.deps, "old", createDBAgent(t, e.deps, "agent").ID)
		if err := e.deps.policies.AddDestination(ctx, &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}
		if err := e.deps.policies.Delete(ctx, policy.ID); err != nil {
			t.Fatalf("Delete policy: %v", err)
		}

		resp := e.del(t, "/api/v1/destinations/"+dest.ID.String(), e.adminToken(t))
		assertStatus(t, resp, http.StatusNoContent)
	})
}

func TestDestinationHandler_Usage(t *testing.T) {
	t.Run("lists the policies that use the destination", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "offsite", "local")
		policy := createDBPolicy(t, e.deps, "laptop", createDBAgent(t, e.deps, "agent").ID)
		if err := e.deps.policies.AddDestination(context.Background(), &db.PolicyDestination{PolicyID: policy.ID, DestinationID: dest.ID}); err != nil {
			t.Fatalf("AddDestination: %v", err)
		}

		resp := e.get(t, "/api/v1/destinations/"+dest.ID.String()+"/usage", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Policies []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"policies"`
		}
		decodeData(t, resp, &data)
		if len(data.Policies) != 1 || data.Policies[0].ID != policy.ID.String() || data.Policies[0].Name != "laptop" {
			t.Errorf("policies = %+v, want only laptop", data.Policies)
		}
	})

	t.Run("an unused destination has an empty list", func(t *testing.T) {
		e := newTestEnv(t)
		dest := createDBDestination(t, e.deps, "spare", "local")

		resp := e.get(t, "/api/v1/destinations/"+dest.ID.String()+"/usage", e.adminToken(t))
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			Policies []any `json:"policies"`
		}
		decodeData(t, resp, &data)
		if data.Policies == nil || len(data.Policies) != 0 {
			t.Errorf("policies = %v, want an empty list", data.Policies)
		}
	})

	t.Run("returns 404 for a missing destination", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.get(t, "/api/v1/destinations/00000000-0000-0000-0000-000000000001/usage", e.adminToken(t))
		assertStatus(t, resp, http.StatusNotFound)
	})
}

func TestValidateRetentionKeep(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
		keep    []int
		wantErr bool
	}{
		{"disabled with no rule", false, []int{0, 0, 0, 0, 0, 0}, false},
		{"enabled with a rule", true, []int{0, 0, 7, 0, 0, 0}, false},
		{"upper bound", true, []int{1000, 0, 0, 0, 0, 0}, false},
		{"enabled with no rule", true, []int{0, 0, 0, 0, 0, 0}, true},
		{"negative", false, []int{-1, 0, 0, 0, 0, 0}, true},
		{"above the bound", false, []int{0, 0, 0, 0, 0, 1001}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateRetentionKeep(tt.enabled, tt.keep...); (err != nil) != tt.wantErr {
				t.Errorf("validateRetentionKeep(%v, %v) error = %v, wantErr %v", tt.enabled, tt.keep, err, tt.wantErr)
			}
		})
	}
}
