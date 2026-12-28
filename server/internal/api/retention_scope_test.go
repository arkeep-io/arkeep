package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/arkeep-io/arkeep/server/internal/db"
	"github.com/arkeep-io/arkeep/server/internal/destutil"
	"github.com/arkeep-io/arkeep/server/internal/repositories"
	proto "github.com/arkeep-io/arkeep/shared/proto"
	"github.com/arkeep-io/arkeep/shared/retention"
)

// scopeFixture is a destination adopted from an imported repository, with
// keep rules and a maintenance agent that runs the repository-wide pass.
type scopeFixture struct {
	dest   *db.Destination
	agent  *db.Agent
	stream *fakeAgentStream
}

func newScopeFixture(t *testing.T, e *testEnv, capable bool, connect bool) scopeFixture {
	t.Helper()
	ctx := context.Background()
	agent := &db.Agent{Name: "maint", Status: "offline", RepositoryRetentionAvailable: capable}
	if err := e.deps.agents.Create(ctx, agent); err != nil {
		t.Fatalf("create agent: %v", err)
	}
	dest := &db.Destination{Name: "nas", Type: "local", Credentials: db.EncryptedString(`{}`), Config: `{"path":"/mnt/nas"}`,
		Enabled: true, RetentionEnabled: true, RetentionSchedule: "0 2 * * *", RetentionDaily: 7, RetentionWeekly: 4,
		RetentionAgentID: &agent.ID, RepoPassword: db.EncryptedString("imported-pass")}
	if err := e.deps.dests.Create(ctx, dest); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	f := scopeFixture{dest: dest, agent: agent, stream: &fakeAgentStream{}}
	if connect {
		f.stream.mgr = e.mgr
		f.stream.agentID = agent.ID.String()
		e.mgr.Register(f.stream.agentID, "maint-host", false, f.stream)
	}
	return f
}

func (f scopeFixture) url(suffix string) string {
	return "/api/v1/destinations/" + f.dest.ID.String() + "/retention-scope" + suffix
}

func hasAudit(t *testing.T, e *testEnv, action, resourceID string) map[string]any {
	t.Helper()
	logs, _, err := e.deps.audit.List(context.Background(), repositories.AuditFilter{}, repositories.ListOptions{Limit: 50})
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	for _, l := range logs {
		if l.Action == action && l.ResourceID == resourceID {
			var details map[string]any
			_ = json.Unmarshal([]byte(l.Details), &details)
			return details
		}
	}
	t.Fatalf("no %s audit entry for %s in %+v", action, resourceID, logs)
	return nil
}

func TestPreviewRetentionScope(t *testing.T) {
	t.Run("returns what the repository pass would remove and records it", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, true, true)
		f.stream.preview = &proto.ForgetPreviewReport{
			Truncated: true,
			Groups: []*proto.ForgetPreviewGroup{
				{Host: "old-host", Paths: []string{"/srv"}, KeepCount: 11, RemoveCount: 40, Remove: []*proto.ImportedSnapshotInfo{
					{ResticSnapshotId: "aaaa1111", SnapshotTime: "2024-01-01T00:00:00Z", Hostname: "old-host", Paths: []string{"/srv"}, Tags: []string{"legacy"}},
				}},
				{Host: "new-host", Paths: []string{"/srv"}, KeepCount: 7, RemoveCount: 2, RemovePolicyCount: 2, Remove: []*proto.ImportedSnapshotInfo{
					{ResticSnapshotId: "bbbb2222", SnapshotTime: "2026-11-01T00:00:00Z", Hostname: "new-host", Paths: []string{"/srv"}, Tags: []string{"policy:019f8ab0-ff71-7dc8-a8a9-4ec2237387e8"}},
				}},
			},
		}

		resp := e.post(t, f.url("/preview"), e.adminToken(t), map[string]any{"group_by": "host,paths", "hosts": []string{"old-host", "new-host"}})
		assertStatus(t, resp, http.StatusOK)
		var data retentionPreviewResponse
		decodeData(t, resp, &data)
		if data.KeepCount != 18 || data.RemoveCount != 42 || data.RemovePolicyCount != 2 || !data.Truncated || len(data.Groups) != 2 {
			t.Fatalf("preview = %+v, want keep 18, remove 42 (2 from policies), truncated, 2 groups", data)
		}
		if data.Groups[0].Remove[0].PolicySnapshot || !data.Groups[1].Remove[0].PolicySnapshot {
			t.Errorf("policy_snapshot flags = %v, %v; want false for the imported one, true for the policy's",
				data.Groups[0].Remove[0].PolicySnapshot, data.Groups[1].Remove[0].PolicySnapshot)
		}
		if data.GroupBy != "host,paths" || len(data.Tags) != 0 || data.Groups[0].Tags == nil {
			t.Errorf("preview settings = %q %v, group tags %v; want host,paths, [] and [] (never null)", data.GroupBy, data.Tags, data.Groups[0].Tags)
		}

		sent := f.stream.assignments()
		if len(sent) != 1 || sent[0].Type != proto.JobType_JOB_TYPE_FORGET_PREVIEW {
			t.Fatalf("assignments = %v, want one FORGET_PREVIEW", sent)
		}
		var payload forgetPreviewPayload
		if err := json.Unmarshal(sent[0].Payload, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		wantSweep := retention.RepositorySweep{GroupBy: "host,paths", Hosts: []string{"old-host", "new-host"}}
		if !reflect.DeepEqual(payload.Repository, wantSweep) || payload.RepoPassword != "imported-pass" ||
			payload.Retention.Daily != 7 || payload.Retention.Weekly != 4 || payload.RepoURL != "/mnt/nas" {
			t.Errorf("payload = %+v, want the requested pass with the destination's keep rules and password", payload)
		}

		details := hasAudit(t, e, "destination.retention_scope_preview", f.dest.ID.String())
		if details["remove_count"] != float64(42) || details["group_by"] != "host,paths" {
			t.Errorf("audit details = %v", details)
		}
		// A preview changes nothing.
		got, _ := e.deps.dests.GetByID(context.Background(), f.dest.ID)
		if got.RetentionScope != retention.ScopePolicies {
			t.Errorf("scope after a preview = %q, want policies", got.RetentionScope)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		tests := []struct {
			name    string
			capable bool
			connect bool
			mutate  func(*db.Destination)
			body    map[string]any
			report  *proto.ForgetPreviewReport
			want    int
		}{
			{name: "unknown grouping", capable: true, connect: true, body: map[string]any{"group_by": "paths"}, want: http.StatusBadRequest},
			{name: "host filter as a flag", capable: true, connect: true, body: map[string]any{"group_by": "host,paths", "hosts": []string{"--no-lock"}}, want: http.StatusBadRequest},
			{name: "agent without the capability", connect: true, body: map[string]any{"group_by": "host,paths"}, want: http.StatusConflict},
			{name: "agent offline", capable: true, body: map[string]any{"group_by": "host,paths"}, want: http.StatusConflict},
			{name: "append-only destination", capable: true, connect: true, mutate: func(d *db.Destination) { d.AppendOnly = true }, body: map[string]any{"group_by": "host,paths"}, want: http.StatusBadRequest},
			{name: "no keep rules", capable: true, connect: true, mutate: func(d *db.Destination) { d.RetentionDaily, d.RetentionWeekly = 0, 0 }, body: map[string]any{"group_by": "host,paths"}, want: http.StatusBadRequest},
			{name: "no maintenance agent", capable: true, connect: true, mutate: func(d *db.Destination) { d.RetentionAgentID = nil }, body: map[string]any{"group_by": "host,paths"}, want: http.StatusBadRequest},
			{name: "restic fails on the agent", capable: true, connect: true, body: map[string]any{"group_by": "host,paths"}, report: &proto.ForgetPreviewReport{Error: "Fatal: wrong password or no key found"}, want: http.StatusServiceUnavailable},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				e := newTestEnv(t)
				f := newScopeFixture(t, e, tt.capable, tt.connect)
				f.stream.preview = tt.report
				if tt.mutate != nil {
					tt.mutate(f.dest)
					if err := e.deps.dests.Update(context.Background(), f.dest); err != nil {
						t.Fatalf("update destination: %v", err)
					}
				}
				resp := e.post(t, f.url("/preview"), e.adminToken(t), tt.body)
				assertStatus(t, resp, tt.want)
			})
		}
	})
}

func TestSetRetentionScope(t *testing.T) {
	repository := map[string]any{"scope": "repository", "group_by": "host,paths,tags", "tags": []string{"legacy"}}

	t.Run("the repository scope needs the destination's name", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, true, false)
		resp := e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), repository)
		assertStatus(t, resp, http.StatusBadRequest)
		withWrongName := map[string]any{"scope": "repository", "group_by": "host,paths,tags", "confirm": "other"}
		assertStatus(t, e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), withWrongName), http.StatusBadRequest)
		got, _ := e.deps.dests.GetByID(context.Background(), f.dest.ID)
		if got.RetentionScope != retention.ScopePolicies {
			t.Errorf("scope = %q after refused requests, want policies", got.RetentionScope)
		}
	})

	t.Run("switches to the repository scope and back", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, true, false)
		body := map[string]any{"scope": "repository", "group_by": "host,paths", "hosts": []string{"old-host"}, "tags": []string{"legacy"}, "confirm": "nas"}
		resp := e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), body)
		assertStatus(t, resp, http.StatusOK)
		var data destinationResponse
		decodeData(t, resp, &data)
		if data.RetentionScope != "repository" || data.RetentionGroupBy != "host,paths" ||
			!reflect.DeepEqual(data.RetentionHosts, []string{"old-host"}) || !reflect.DeepEqual(data.RetentionTags, []string{"legacy"}) ||
			!data.RepositoryRetentionAvailable {
			t.Errorf("response = scope %q, group by %q, hosts %v, tags %v, available %v",
				data.RetentionScope, data.RetentionGroupBy, data.RetentionHosts, data.RetentionTags, data.RepositoryRetentionAvailable)
		}
		got, _ := e.deps.dests.GetByID(context.Background(), f.dest.ID)
		if got.RetentionScope != "repository" || got.RetentionHosts != `["old-host"]` || got.RetentionTags != `["legacy"]` {
			t.Errorf("stored = %q %q %q", got.RetentionScope, got.RetentionHosts, got.RetentionTags)
		}
		details := hasAudit(t, e, "destination.retention_scope", f.dest.ID.String())
		if details["old_scope"] != "policies" || details["scope"] != "repository" || details["group_by"] != "host,paths" {
			t.Errorf("audit details = %v", details)
		}

		// Back to policies: no confirmation, the settings are kept for later.
		resp = e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), map[string]any{"scope": "policies"})
		assertStatus(t, resp, http.StatusOK)
		got, _ = e.deps.dests.GetByID(context.Background(), f.dest.ID)
		if got.RetentionScope != "policies" || got.RetentionGroupBy != "host,paths" || got.RetentionHosts != `["old-host"]` {
			t.Errorf("after switching back = %q %q %q, want policies with the settings kept", got.RetentionScope, got.RetentionGroupBy, got.RetentionHosts)
		}
	})

	t.Run("refuses an agent without the capability", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, false, false)
		body := map[string]any{"scope": "repository", "group_by": "host,paths,tags", "confirm": "nas"}
		assertStatus(t, e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), body), http.StatusConflict)
	})

	t.Run("refuses an unknown scope", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, true, false)
		assertStatus(t, e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), map[string]any{"scope": "everything"}), http.StatusBadRequest)
	})

	t.Run("PATCH keeps a repository-scoped destination on a capable agent", func(t *testing.T) {
		e := newTestEnv(t)
		f := newScopeFixture(t, e, true, false)
		body := map[string]any{"scope": "repository", "group_by": "host,paths,tags", "confirm": "nas"}
		assertStatus(t, e.doJSON(t, http.MethodPut, f.url(""), e.adminToken(t), body), http.StatusOK)

		old := createDBAgent(t, e.deps, "old-agent")
		resp := e.patch(t, "/api/v1/destinations/"+f.dest.ID.String(), e.adminToken(t), map[string]any{"retention_agent_id": old.ID.String()})
		assertStatus(t, resp, http.StatusBadRequest)
		got, _ := e.deps.dests.GetByID(context.Background(), f.dest.ID)
		if got.RetentionAgentID == nil || *got.RetentionAgentID != f.agent.ID {
			t.Errorf("retention agent changed to one without the capability")
		}
	})
}

// TestPreviewRetentionScope_MaintenanceCredentials: the preview looks at the
// repository the sweep would prune, with the credentials it would use (ADR
// 0031).
func TestPreviewRetentionScope_MaintenanceCredentials(t *testing.T) {
	e := newTestEnv(t)
	f := newScopeFixture(t, e, true, true)
	f.stream.preview = &proto.ForgetPreviewReport{}
	f.dest.Type = "rest"
	f.dest.Config = `{"url":"https://rest.example.com:8000/repo"}`
	f.dest.Credentials = db.EncryptedString(`{"user":"backup","password":"backup-pass"}`)
	f.dest.MaintenanceCredentials = db.EncryptedString(`{"user":"maint","password":"maint-pass","url":"https://rest.example.com:8001/repo"}`)
	if err := e.deps.dests.Update(context.Background(), f.dest); err != nil {
		t.Fatalf("update destination: %v", err)
	}

	assertStatus(t, e.post(t, f.url("/preview"), e.adminToken(t), map[string]any{"group_by": "host,paths"}), http.StatusOK)
	var payload forgetPreviewPayload
	if err := json.Unmarshal(f.stream.assignments()[0].Payload, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	sweep := destutil.ForRole(f.dest, destutil.RoleMaintenance)
	if payload.RepoURL != destutil.BuildRepoURL(sweep) || !reflect.DeepEqual(payload.Env, destutil.BuildEnv(sweep)) {
		t.Errorf("preview runs on %s, want the maintenance repository and credentials", payload.RepoURL)
	}
}

// TestRetentionScope_ResetWhenRepositoryChanges: the repository scope was
// confirmed for one repository. Pointing the destination, or its maintenance
// credentials, at another one goes back to the policies scope, or the next
// sweep would forget snapshots nobody previewed.
func TestRetentionScope_ResetWhenRepositoryChanges(t *testing.T) {
	for _, tt := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"moved", map[string]any{"config": `{"url":"https://rest.example.com:8000/other"}`}, retention.ScopePolicies},
		{"other maintenance repository", map[string]any{
			"maintenance_credentials": `{"user":"maint","password":"p","url":"https://rest.example.com:8001/other"}`,
		}, retention.ScopePolicies},
		{"same repository", map[string]any{"name": "renamed", "config": `{"url":"https://rest.example.com:8000/repo"}`}, retention.ScopeRepository},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newTestEnv(t)
			f := newScopeFixture(t, e, true, false)
			f.dest.Type = "rest"
			f.dest.Config = `{"url":"https://rest.example.com:8000/repo"}`
			f.dest.RetentionScope = retention.ScopeRepository
			if err := e.deps.dests.Update(context.Background(), f.dest); err != nil {
				t.Fatalf("update destination: %v", err)
			}
			assertStatus(t, e.patch(t, "/api/v1/destinations/"+f.dest.ID.String(), e.adminToken(t), tt.body), http.StatusOK)
			got, err := e.deps.dests.GetByID(context.Background(), f.dest.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if got.RetentionScope != tt.want {
				t.Errorf("scope = %q, want %q", got.RetentionScope, tt.want)
			}
		})
	}
}
