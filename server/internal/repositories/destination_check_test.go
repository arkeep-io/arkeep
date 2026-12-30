package repositories

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/arkeep-io/arkeep/server/internal/db"
)

func TestListWithCheckSchedule(t *testing.T) {
	gdb := newTestDB(t)
	destRepo := NewDestinationRepository(gdb)
	ctx := context.Background()

	eligible := &db.Destination{
		Name: "eligible", Type: "local", Config: "{}", Enabled: true,
		CheckEnabled: true, CheckSchedule: "0 3 * * 0",
	}
	// restic check only reads the repository, so append-only is no obstacle.
	appendOnly := &db.Destination{
		Name: "append-only", Type: "local", Config: "{}", Enabled: true,
		CheckEnabled: true, CheckSchedule: "0 3 * * 0", AppendOnly: true,
	}
	disabled := &db.Destination{
		Name: "disabled", Type: "local", Config: "{}", Enabled: true,
		CheckEnabled: false, CheckSchedule: "0 3 * * 0",
	}
	noSchedule := &db.Destination{
		Name: "no-schedule", Type: "local", Config: "{}", Enabled: true,
		CheckEnabled: true, CheckSchedule: "",
	}
	paused := &db.Destination{
		Name: "paused", Type: "local", Config: "{}", Enabled: true,
		CheckEnabled: true, CheckSchedule: "0 3 * * 0",
	}
	for _, d := range []*db.Destination{eligible, appendOnly, disabled, noSchedule, paused} {
		if err := destRepo.Create(ctx, d); err != nil {
			t.Fatalf("create destination %q: %v", d.Name, err)
		}
	}
	// A disabled destination is paused: no scheduled check. Enabled carries
	// default:true, so it is turned off after Create.
	if err := gdb.Model(paused).UpdateColumn("enabled", false).Error; err != nil {
		t.Fatalf("disable destination: %v", err)
	}

	got, err := destRepo.ListWithCheckSchedule(ctx)
	if err != nil {
		t.Fatalf("ListWithCheckSchedule: %v", err)
	}
	ids := map[uuid.UUID]bool{}
	for _, d := range got {
		ids[d.ID] = true
	}
	if len(got) != 2 || !ids[eligible.ID] || !ids[appendOnly.ID] {
		t.Errorf("ListWithCheckSchedule = %+v, want %q and %q", got, eligible.Name, appendOnly.Name)
	}
}

func TestUpdateLastCheck(t *testing.T) {
	gdb := newTestDB(t)
	destRepo := NewDestinationRepository(gdb)
	ctx := context.Background()

	dest := &db.Destination{Name: "d", Type: "local", Config: "{}", Enabled: true}
	if err := destRepo.Create(ctx, dest); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	jobID := uuid.Must(uuid.NewV7())
	at := time.Now().UTC().Truncate(time.Second)
	if err := destRepo.UpdateLastCheck(ctx, dest.ID, jobID, "failed", at); err != nil {
		t.Fatalf("UpdateLastCheck: %v", err)
	}

	got, err := destRepo.GetByID(ctx, dest.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.LastCheckStatus != "failed" {
		t.Errorf("LastCheckStatus = %q, want \"failed\"", got.LastCheckStatus)
	}
	if got.LastCheckJobID == nil || *got.LastCheckJobID != jobID {
		t.Errorf("LastCheckJobID = %v, want %v", got.LastCheckJobID, jobID)
	}
	if got.LastCheckAt == nil || !got.LastCheckAt.Equal(at) {
		t.Errorf("LastCheckAt = %v, want %v", got.LastCheckAt, at)
	}
}

func TestRecordCheckCoverage(t *testing.T) {
	gdb := newTestDB(t)
	destRepo := NewDestinationRepository(gdb)
	ctx := context.Background()

	dest := &db.Destination{Name: "d", Type: "local", Config: "{}", Enabled: true,
		CheckMode: "rolling", CheckRollingParts: 3, CheckRollingNext: 1}
	if err := destRepo.Create(ctx, dest); err != nil {
		t.Fatalf("create destination: %v", err)
	}
	load := func() *db.Destination {
		t.Helper()
		got, err := destRepo.GetByID(ctx, dest.ID)
		if err != nil {
			t.Fatalf("GetByID: %v", err)
		}
		return got
	}
	record := func(part, parts int, at time.Time) {
		t.Helper()
		if err := destRepo.RecordCheckCoverage(ctx, dest.ID, 0, part, parts, at); err != nil {
			t.Fatalf("RecordCheckCoverage(%d, %d): %v", part, parts, err)
		}
	}
	at := time.Now().UTC().Truncate(time.Second)

	record(1, 3, at)
	record(2, 3, at)
	if got := load(); got.CheckRollingNext != 3 || got.LastFullCoverageAt != nil {
		t.Fatalf("after parts 1 and 2: next %d, coverage %v; want 3, nil", got.CheckRollingNext, got.LastFullCoverageAt)
	}

	// A report for a part the destination is not waiting for, or for another
	// number of parts, changes nothing.
	record(1, 3, at)
	record(3, 4, at)
	if got := load(); got.CheckRollingNext != 3 || got.LastFullCoverageAt != nil {
		t.Fatalf("after stale reports: next %d, coverage %v; want 3, nil", got.CheckRollingNext, got.LastFullCoverageAt)
	}

	// The last part completes the cycle and wraps around.
	record(3, 3, at)
	got := load()
	if got.CheckRollingNext != 1 || got.LastFullCoverageAt == nil || !got.LastFullCoverageAt.Equal(at) {
		t.Fatalf("after part 3: next %d, coverage %v; want 1, %v", got.CheckRollingNext, got.LastFullCoverageAt, at)
	}

	// A full read sets the coverage whatever the mode, and leaves the part.
	later := at.Add(time.Hour)
	record(0, 0, later)
	got = load()
	if got.CheckRollingNext != 1 || got.LastFullCoverageAt == nil || !got.LastFullCoverageAt.Equal(later) {
		t.Fatalf("after a full read: next %d, coverage %v; want 1, %v", got.CheckRollingNext, got.LastFullCoverageAt, later)
	}

	// Save on a stale copy never moves the coverage back.
	got.LastFullCoverageAt = nil
	if err := destRepo.Update(ctx, got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := load(); got.LastFullCoverageAt == nil {
		t.Error("Update cleared LastFullCoverageAt")
	}

	if err := destRepo.RecordCheckCoverage(ctx, dest.ID, 0, 4, 3, at); err == nil {
		t.Error("RecordCheckCoverage accepted part 4 of 3")
	}
}

func TestDashboardCheckCounts(t *testing.T) {
	gdb := newTestDB(t)
	destRepo := NewDestinationRepository(gdb)
	dashRepo := NewDashboardRepository(gdb)
	ctx := context.Background()

	create := func(name string, enabled bool, lastStatus string) {
		t.Helper()
		d := &db.Destination{Name: name, Type: "local", Config: "{}", Enabled: true, CheckEnabled: enabled}
		if err := destRepo.Create(ctx, d); err != nil {
			t.Fatalf("create destination %q: %v", name, err)
		}
		if lastStatus != "" {
			if err := destRepo.UpdateLastCheck(ctx, d.ID, uuid.Must(uuid.NewV7()), lastStatus, time.Now().UTC()); err != nil {
				t.Fatalf("UpdateLastCheck %q: %v", name, err)
			}
		}
	}
	create("ok", true, "succeeded")
	create("broken", true, "failed")
	create("never", true, "")
	create("disabled-broken", false, "failed")

	stats, err := dashRepo.GetStats(ctx)
	if err != nil {
		t.Fatalf("GetStats: %v", err)
	}
	if stats.ChecksEnabled != 3 || stats.ChecksFailed != 1 {
		t.Errorf("checks (enabled, failed) = (%d, %d), want (3, 1)", stats.ChecksEnabled, stats.ChecksFailed)
	}
}
