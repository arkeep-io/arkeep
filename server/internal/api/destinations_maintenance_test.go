package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
	proto "github.com/arkeep-io/arkeep/shared/proto"
)

// Maintenance credentials (ADR 0031) used by the tests below. Their secrets
// must never appear in an API response or in a job payload other than the
// maintenance agent's.
const (
	testBackupS3Creds      = `{"access_key":"BACKUPKEY","secret_key":"backup-secret"}`
	testMaintenanceS3Creds = `{"access_key":"MAINTENANCEKEY","secret_key":"maintenance-secret"}`
	testS3Config           = `{"bucket":"backups","endpoint":"s3.example.com"}`
)

// storedMaintenanceCredentials reads back the decrypted maintenance
// credentials of a destination.
func storedMaintenanceCredentials(t *testing.T, e *testEnv, id uuid.UUID) string {
	t.Helper()
	d, err := e.deps.dests.GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return string(d.MaintenanceCredentials)
}

// createS3WithMaintenance inserts an s3 destination with both credential sets.
func createS3WithMaintenance(t *testing.T, e *testEnv) *db.Destination {
	t.Helper()
	d := &db.Destination{
		Name:                   "s3-" + uuid.NewString(),
		Type:                   "s3",
		Config:                 testS3Config,
		Credentials:            testBackupS3Creds,
		MaintenanceCredentials: testMaintenanceS3Creds,
		Enabled:                true,
	}
	if err := e.deps.dests.Create(context.Background(), d); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	return d
}

// assertNoMaintenanceSecret returns the body of resp and checks it holds no
// maintenance secret.
func assertNoMaintenanceSecret(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	for _, secret := range []string{"MAINTENANCEKEY", "maintenance-secret"} {
		if bytes.Contains(body, []byte(secret)) {
			t.Errorf("response contains %q from the maintenance credentials", secret)
		}
	}
	return body
}

func TestDestinationHandler_MaintenanceCredentials_Create(t *testing.T) {
	t.Run("stores them encrypted and only reports that they are set", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name":                    "s3",
			"type":                    "s3",
			"credentials":             testBackupS3Creds,
			"maintenance_credentials": testMaintenanceS3Creds,
			"config":                  testS3Config,
		})
		if resp.StatusCode != http.StatusCreated {
			assertStatus(t, resp, http.StatusCreated)
			return
		}
		body := assertNoMaintenanceSecret(t, resp)
		if !bytes.Contains(body, []byte(`"has_maintenance_credentials":true`)) {
			t.Errorf("response does not report the maintenance credentials: %s", body)
		}

		var d db.Destination
		if err := e.deps.gdb.Where("name = ?", "s3").First(&d).Error; err != nil {
			t.Fatalf("load destination: %v", err)
		}
		if string(d.MaintenanceCredentials) != testMaintenanceS3Creds {
			t.Errorf("stored maintenance credentials = %q", d.MaintenanceCredentials)
		}
		var raw string
		if err := e.deps.gdb.Raw(`SELECT maintenance_credentials FROM destinations WHERE id = ?`, d.ID).Scan(&raw).Error; err != nil {
			t.Fatalf("read column: %v", err)
		}
		if raw == "" || bytes.Contains([]byte(raw), []byte("maintenance-secret")) {
			t.Errorf("maintenance credentials are not encrypted at rest: %q", raw)
		}
	})

	t.Run("without them the destination has none", func(t *testing.T) {
		e := newTestEnv(t)
		resp := e.post(t, "/api/v1/destinations", e.adminToken(t), map[string]string{
			"name": "s3", "type": "s3", "credentials": testBackupS3Creds, "config": testS3Config,
			"maintenance_credentials": `{"access_key":"","secret_key":""}`,
		})
		assertStatus(t, resp, http.StatusCreated)
		var data struct {
			ID                        string `json:"id"`
			HasMaintenanceCredentials bool   `json:"has_maintenance_credentials"`
		}
		decodeData(t, resp, &data)
		if data.HasMaintenanceCredentials {
			t.Error("has_maintenance_credentials = true for blank maintenance credentials")
		}
		if got := storedMaintenanceCredentials(t, e, uuid.MustParse(data.ID)); got != "" {
			t.Errorf("stored maintenance credentials = %q, want none", got)
		}
	})

	for _, tc := range []struct {
		name string
		body map[string]string
	}{
		{"same key as the backup credentials", map[string]string{
			"type": "s3", "config": testS3Config, "credentials": testBackupS3Creds,
			"maintenance_credentials": `{"access_key":"BACKUPKEY","secret_key":"other"}`,
		}},
		{"incomplete", map[string]string{
			"type": "s3", "config": testS3Config, "credentials": testBackupS3Creds,
			"maintenance_credentials": `{"access_key":"MAINTENANCEKEY"}`,
		}},
		{"a type without maintenance credentials", map[string]string{
			"type": "sftp", "config": `{"host":"h","user":"u","path":"/p"}`, "credentials": `{"password":"p"}`,
			"maintenance_credentials": `{"password":"other"}`,
		}},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			tc.body["name"] = "refused"
			resp := e.post(t, "/api/v1/destinations", e.adminToken(t), tc.body)
			assertStatus(t, resp, http.StatusBadRequest)
			var count int64
			e.deps.gdb.Model(&db.Destination{}).Where("name = ?", "refused").Count(&count)
			if count != 0 {
				t.Error("a refused destination was saved")
			}
		})
	}
}

func TestDestinationHandler_MaintenanceCredentials_Update(t *testing.T) {
	t.Run("keeps them when the PATCH omits them or sends them blank", func(t *testing.T) {
		e := newTestEnv(t)
		d := createS3WithMaintenance(t, e)
		path := "/api/v1/destinations/" + d.ID.String()

		name := "renamed"
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"name": &name}), http.StatusOK)
		blank := `{"access_key":"","secret_key":""}`
		resp := e.patch(t, path, e.adminToken(t), map[string]any{"maintenance_credentials": &blank})
		assertStatus(t, resp, http.StatusOK)
		assertNoMaintenanceSecret(t, resp)

		if got := storedMaintenanceCredentials(t, e, d.ID); got != testMaintenanceS3Creds {
			t.Errorf("maintenance credentials = %q, want them kept", got)
		}
	})

	t.Run("replaces and removes them", func(t *testing.T) {
		e := newTestEnv(t)
		d := createS3WithMaintenance(t, e)
		path := "/api/v1/destinations/" + d.ID.String()

		next := `{"access_key":"NEXTKEY","secret_key":"next-secret"}`
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"maintenance_credentials": &next}), http.StatusOK)
		if got := storedMaintenanceCredentials(t, e, d.ID); got != next {
			t.Errorf("maintenance credentials = %q, want %q", got, next)
		}

		// Both at once is ambiguous.
		resp := e.patch(t, path, e.adminToken(t), map[string]any{"maintenance_credentials": &next, "remove_maintenance_credentials": true})
		assertStatus(t, resp, http.StatusBadRequest)

		resp = e.patch(t, path, e.adminToken(t), map[string]any{"remove_maintenance_credentials": true})
		assertStatus(t, resp, http.StatusOK)
		var data struct {
			HasMaintenanceCredentials bool `json:"has_maintenance_credentials"`
		}
		decodeData(t, resp, &data)
		if data.HasMaintenanceCredentials {
			t.Error("has_maintenance_credentials = true after removing them")
		}
		if got := storedMaintenanceCredentials(t, e, d.ID); got != "" {
			t.Errorf("maintenance credentials = %q after removing them", got)
		}
		if got := storedCredentials(t, e, d.ID.String()); got != testBackupS3Creds {
			t.Errorf("backup credentials = %q, want them kept", got)
		}
	})

	t.Run("refuses backup credentials with the maintenance key", func(t *testing.T) {
		e := newTestEnv(t)
		d := createS3WithMaintenance(t, e)
		creds := `{"access_key":"MAINTENANCEKEY","secret_key":"x"}`
		resp := e.patch(t, "/api/v1/destinations/"+d.ID.String(), e.adminToken(t), map[string]any{"credentials": &creds})
		assertStatus(t, resp, http.StatusBadRequest)
		if got := storedCredentials(t, e, d.ID.String()); got != testBackupS3Creds {
			t.Errorf("backup credentials = %q, want them unchanged", got)
		}
	})

	t.Run("refuses them on a type without maintenance credentials", func(t *testing.T) {
		e := newTestEnv(t)
		d := createDBDestination(t, e.deps, "local", "local")
		creds := `{"access_key":"K","secret_key":"S"}`
		resp := e.patch(t, "/api/v1/destinations/"+d.ID.String(), e.adminToken(t), map[string]any{"maintenance_credentials": &creds})
		assertStatus(t, resp, http.StatusBadRequest)
	})

	// S-17 for the second credential set: kept maintenance credentials are not
	// sent to a server they were not entered for.
	t.Run("asks for them again when the server changes", func(t *testing.T) {
		e := newTestEnv(t)
		d := createS3WithMaintenance(t, e)
		path := "/api/v1/destinations/" + d.ID.String()

		cfg := `{"bucket":"backups","endpoint":"https://elsewhere.example.net"}`
		creds := `{"access_key":"NEWBACKUPKEY","secret_key":"new-backup-secret"}`
		resp := e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg, "credentials": &creds})
		assertStatus(t, resp, http.StatusBadRequest)
		if got := storedMaintenanceCredentials(t, e, d.ID); got != testMaintenanceS3Creds {
			t.Errorf("maintenance credentials = %q, want them unchanged", got)
		}

		maint := `{"access_key":"NEWMAINTKEY","secret_key":"new-maintenance-secret"}`
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg, "credentials": &creds, "maintenance_credentials": &maint}), http.StatusOK)

		// Removing them is the other way to change the server.
		cfg = `{"bucket":"backups","endpoint":"https://third.example.org"}`
		creds = `{"access_key":"THIRDKEY","secret_key":"third-secret"}`
		assertStatus(t, e.patch(t, path, e.adminToken(t), map[string]any{"config": &cfg, "credentials": &creds, "remove_maintenance_credentials": true}), http.StatusOK)
	})
}

func TestDestinationHandler_MaintenanceCredentials_Delete(t *testing.T) {
	e := newTestEnv(t)
	d := createS3WithMaintenance(t, e)
	assertStatus(t, e.del(t, "/api/v1/destinations/"+d.ID.String(), e.adminToken(t)), http.StatusNoContent)

	got, err := e.deps.dests.GetByIDIncludingDeleted(context.Background(), d.ID)
	if err != nil {
		t.Fatalf("GetByIDIncludingDeleted: %v", err)
	}
	if got.MaintenanceCredentials != "" || got.Credentials != "" {
		t.Errorf("deleted destination kept credentials (backup %q, maintenance %q)", got.Credentials, got.MaintenanceCredentials)
	}
}

// TestSnapshotHandler_RestoreNeverCarriesMaintenanceCredentials: a restore
// can run on any agent, so it gets the backup credentials only (ADR 0031).
func TestSnapshotHandler_RestoreNeverCarriesMaintenanceCredentials(t *testing.T) {
	e := newTestEnv(t)
	job := createDBJob(t, e.deps)
	dest := createS3WithMaintenance(t, e)
	snap := &db.Snapshot{PolicyID: job.PolicyID, DestinationID: dest.ID, JobID: &job.ID, SnapshotID: "abc123", SnapshotAt: time.Now()}
	if err := e.deps.snaps.Create(context.Background(), snap); err != nil {
		t.Fatalf("create snapshot: %v", err)
	}
	stream := &fakeAgentStream{}
	agentID := connectDBFakeAgent(t, e, stream)

	resp := e.post(t, "/api/v1/snapshots/"+snap.ID.String()+"/restore", e.adminToken(t),
		map[string]string{"agent_id": agentID, "target_path": "/restore/path"})
	assertStatus(t, resp, http.StatusOK)

	var restores int
	for _, a := range stream.assignments() {
		if a.Type != proto.JobType_JOB_TYPE_RESTORE {
			continue
		}
		restores++
		for _, secret := range []string{"MAINTENANCEKEY", "maintenance-secret"} {
			if bytes.Contains(a.Payload, []byte(secret)) {
				t.Errorf("restore payload contains %q from the maintenance credentials", secret)
			}
		}
		if !bytes.Contains(a.Payload, []byte("BACKUPKEY")) {
			t.Error("restore payload does not carry the backup credentials")
		}
	}
	if restores != 1 {
		t.Fatalf("restores sent = %d, want 1", restores)
	}
}

// TestAPITokens_MaintenanceCredentialsTakeASession: like a destination's
// credentials (ADR 0030), its maintenance credentials are neither set nor
// removed with an API token.
func TestAPITokens_MaintenanceCredentialsTakeASession(t *testing.T) {
	e := newTestEnv(t)
	adminID := createDBUser(t, e.deps, "admin@test.local", "admin")
	token := createDBAPITokenWithScope(t, e.deps, adminID, "write")
	const maintenance = `{"user":"admin","password":"p","url":"https://elsewhere.example.net/repo"}`
	config := `{"url":"https://rest.example.com/repo"}`

	assertErrorCode(t, e.post(t, "/api/v1/destinations", token, map[string]any{
		"name": "rest", "type": "rest", "config": config, "maintenance_credentials": maintenance,
	}), http.StatusForbidden, "api_token_forbidden")

	dest := createDBDestination(t, e.deps, "rest", "rest")
	path := "/api/v1/destinations/" + dest.ID.String()
	for _, body := range []map[string]any{
		{"maintenance_credentials": maintenance},
		{"remove_maintenance_credentials": true},
	} {
		assertErrorCode(t, e.patch(t, path, token, body), http.StatusForbidden, "api_token_forbidden")
	}
	// Blank ones keep the stored credentials and change nothing.
	resp := e.patch(t, path, token, map[string]any{"name": "renamed", "maintenance_credentials": ""})
	_ = resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
}

// TestDestination_MovedRepositoryNeedsMaintenanceURLAgain: maintenance
// credentials with their own URL name one repository. When the destination
// moves to another one they must be entered again, or retention would keep
// deleting from the old repository while backups go to the new one.
func TestDestination_MovedRepositoryNeedsMaintenanceURLAgain(t *testing.T) {
	e := newTestEnv(t)
	admin := e.adminToken(t)
	resp := e.post(t, "/api/v1/destinations", admin, map[string]any{
		"name": "rest", "type": "rest",
		"config":                  `{"url":"https://rest.example.com:8000/old"}`,
		"maintenance_credentials": `{"user":"admin","password":"p","url":"https://rest.example.com:8001/old"}`,
	})
	assertStatus(t, resp, http.StatusCreated)
	var created struct {
		ID string `json:"id"`
	}
	decodeData(t, resp, &created)
	path := "/api/v1/destinations/" + created.ID
	moved := `{"url":"https://rest.example.com:8000/new"}`

	resp = e.patch(t, path, admin, map[string]any{"config": moved})
	_ = resp.Body.Close()
	assertStatus(t, resp, http.StatusBadRequest)
	resp = e.patch(t, path, admin, map[string]any{"name": "renamed", "config": `{"url":"https://rest.example.com:8000/old"}`})
	_ = resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
	resp = e.patch(t, path, admin, map[string]any{
		"config":                  moved,
		"maintenance_credentials": `{"user":"admin","password":"p","url":"https://rest.example.com:8001/new"}`,
	})
	_ = resp.Body.Close()
	assertStatus(t, resp, http.StatusOK)
}
