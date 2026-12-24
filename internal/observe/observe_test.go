package observe

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/store"
)

func TestUpsertAndLatest(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "obs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	ctx := context.Background()
	cell := inventory.CellKey{Project: "portal", Server: "gz-1"}

	t1 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	if err := s.Upsert(ctx, []probe.CellReport{
		{Cell: cell, Version: "v1.0.0", Status: probe.StatusUnhealthy, WeakVerify: true, DiskUsedPct: 80, CheckedAt: t1},
		{Cell: cell, Version: "v1.1.0", Status: probe.StatusHealthy, WeakVerify: false, DiskUsedPct: 82, Releases: []string{"v1.0.0", "v1.1.0"}, CheckedAt: t2},
	}); err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}

	latest, err := s.Latest(ctx)
	if err != nil {
		t.Fatalf("Latest failed: %v", err)
	}
	got, ok := latest[cell]
	if !ok {
		t.Fatal("expected cell in Latest")
	}
	if got.Version != "v1.1.0" || got.Status != probe.StatusHealthy || got.DiskUsedPct != 82 {
		t.Fatalf("unexpected latest report: %+v", got)
	}

	hist, err := s.History(ctx, cell, 10)
	if err != nil {
		t.Fatalf("History failed: %v", err)
	}
	if len(hist) != 2 || hist[0].Version != "v1.1.0" || hist[1].Version != "v1.0.0" {
		t.Fatalf("unexpected history: %+v", hist)
	}
}
