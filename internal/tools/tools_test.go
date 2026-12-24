package tools

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/store"
)

func TestProbeCache_SnapshotIsolation(t *testing.T) {
	cache := NewProbeCache()
	k := inventory.CellKey{Project: "portal", Server: "gz-1"}
	cache.Put(probe.CellReport{Cell: k, Version: "v1.0.0", Status: probe.StatusHealthy, CheckedAt: time.Now()})
	snap := cache.Snapshot()
	if snap[k].Version != "v1.0.0" {
		t.Fatalf("unexpected cached version: %+v", snap[k])
	}
}

func TestActionToolset_AuthAndAmbiguity(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tools.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	actions := NewActionToolset(ps)
	ctx := context.Background()
	authCtx := auth.WithPrincipal(ctx, auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.5", Authenticated: true})

	for _, id := range []string{"plan-a", "plan-b"} {
		p := &plan.Plan{ID: id, Project: "portal", Ref: "v1", Version: "v1"}
		if err := ps.CreateDraft(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := ps.MarkPendingApproval(ctx, id); err != nil {
			t.Fatal(err)
		}
	}

	// 未认证拒绝
	if _, err := actions.ApprovePlan(ctx, "plan-a"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	if err := actions.RejectPlan(ctx, "plan-a", "no"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on reject, got %v", err)
	}
	if err := actions.Note(ctx, "projects", "portal", "记一条"); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on note, got %v", err)
	}

	// 多份待批计划未指定 ID 报歧义
	if _, err := actions.ApprovePlan(authCtx, ""); !errors.Is(err, ErrAmbiguousPendingPlan) {
		t.Fatalf("expected ErrAmbiguousPendingPlan, got %v", err)
	}

	// 指定 ID 使用锁定快照批准
	approved, err := actions.ApprovePlan(authCtx, "plan-a")
	if err != nil {
		t.Fatalf("ApprovePlan failed: %v", err)
	}
	if approved.Status != plan.StatusApproved {
		t.Fatalf("status = %s, want approved", approved.Status)
	}
}
