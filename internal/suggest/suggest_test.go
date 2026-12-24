package suggest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/qiq-mine/coordinator/internal/store"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("migrate db: %v", err)
	}
	return NewStore(db)
}

func TestDedupeKey_Deterministic(t *testing.T) {
	k1 := DedupeKey(KindUnhealthy, "portal", "gz-prod-1")
	k2 := DedupeKey(KindUnhealthy, "portal", "gz-prod-1")
	k3 := DedupeKey(KindDiskHigh, "portal", "gz-prod-1")
	if k1 != k2 {
		t.Fatalf("expected identical dedupe keys, got %s vs %s", k1, k2)
	}
	if len(k1) != 64 {
		t.Fatalf("expected sha256 hex length 64, got %d", len(k1))
	}
	if k1 == k3 {
		t.Fatalf("expected different dedupe keys for different kinds")
	}
}

func TestUpsert_MergeIncrementAndEvidenceUpdate(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	in := Input{
		Kind:     KindUnhealthy,
		Project:  "portal",
		Server:   "gz-prod-1",
		Severity: "error",
		Title:    "portal 健康检查失败",
		Detail:   "HTTP 502",
		Evidence: []string{"first probe"},
	}

	created, err := st.Upsert(ctx, in)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if !created {
		t.Fatalf("expected created=true on first upsert")
	}

	in.Detail = "HTTP 503"
	in.Evidence = []string{"second probe"}
	created, err = st.Upsert(ctx, in)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if created {
		t.Fatalf("expected created=false on duplicate open upsert")
	}

	list, err := st.List(ctx, StatusOpen, 20)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(list))
	}
	got := list[0]
	if got.Count != 2 {
		t.Fatalf("expected count=2, got %d", got.Count)
	}
	if got.Detail != "HTTP 503" {
		t.Fatalf("expected updated detail HTTP 503, got %q", got.Detail)
	}
	if len(got.Evidence) != 1 || got.Evidence[0] != "second probe" {
		t.Fatalf("expected updated evidence, got %+v", got.Evidence)
	}
}

func TestAutoResolve_RequiresTwoConsecutiveCleanPatrols(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	_, err := st.Upsert(ctx, Input{
		Kind:    KindDiskHigh,
		Project: "api",
		Server:  "gz-prod-2",
		Title:   "磁盘使用率超过 90%",
	})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// 第 1 次巡检恢复正常：尚不置 resolved，consecutive_ok = 1
	resolved, err := st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if err != nil {
		t.Fatalf("auto resolve #1: %v", err)
	}
	if resolved != 0 {
		t.Fatalf("expected 0 resolved after 1st clean patrol, got %d", resolved)
	}

	// 第 2 次巡检仍正常：自动置 resolved
	resolved, err = st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if err != nil {
		t.Fatalf("auto resolve #2: %v", err)
	}
	if resolved != 1 {
		t.Fatalf("expected 1 resolved after 2nd clean patrol, got %d", resolved)
	}

	list, err := st.List(ctx, StatusResolved, 10)
	if err != nil {
		t.Fatalf("list resolved: %v", err)
	}
	if len(list) != 1 || list[0].Status != StatusResolved {
		t.Fatalf("expected 1 resolved suggestion, got %+v", list)
	}
}

func TestAutoResolve_ResetsConsecutiveCounterOnReoccurrence(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	in := Input{
		Kind:    KindUnreachable,
		Project: "worker",
		Server:  "hk-ext-1",
		Title:   "worker 无法连接",
	}
	_, _ = st.Upsert(ctx, in)

	// 1 次恢复
	resolved, _ := st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if resolved != 0 {
		t.Fatalf("expected 0 resolved")
	}

	// 再次出现，consecutive_ok 重置
	_, _ = st.Upsert(ctx, in)

	// 再 1 次恢复仍不应 resolved
	resolved, _ = st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if resolved != 0 {
		t.Fatalf("expected counter reset, got resolved=%d", resolved)
	}

	// 连续第 2 次恢复才 resolved
	resolved, _ = st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if resolved != 1 {
		t.Fatalf("expected 1 resolved after 2 consecutive clean patrols, got %d", resolved)
	}
}

func TestDismissed_SuppressesWhileActive_ReopensAfterRecovery(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	in := Input{
		Kind:    KindOldReleases,
		Project: "portal",
		Server:  "gz-prod-1",
		Title:   "多余旧版本目录",
	}
	_, err := st.Upsert(ctx, in)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	list, _ := st.List(ctx, StatusOpen, 10)
	id := list[0].ID

	// 人工忽略
	if err := st.Transition(ctx, id, StatusDismissed, ""); err != nil {
		t.Fatalf("dismiss: %v", err)
	}

	// 未恢复期间再次上报：保持 dismissed，不重新打开
	created, err := st.Upsert(ctx, in)
	if err != nil {
		t.Fatalf("upsert while dismissed: %v", err)
	}
	if created {
		t.Fatalf("expected created=false while dismissed and unrecovered")
	}
	got, err := st.Get(ctx, id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Status != StatusDismissed {
		t.Fatalf("expected status dismissed while unrecovered, got %s", got.Status)
	}

	// 连续 2 次巡检恢复正常 -> 自动转为 resolved
	_, _ = st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	resolved, _ := st.AutoResolveMissing(ctx, map[string]bool{}, 2)
	if resolved != 1 {
		t.Fatalf("expected dismissed item to resolve after 2 clean patrols, got %d", resolved)
	}

	// 先恢复后复发 -> 允许重新打开为 open
	reopened, err := st.Upsert(ctx, in)
	if err != nil {
		t.Fatalf("reopen upsert: %v", err)
	}
	if !reopened {
		t.Fatalf("expected reopened=true after prior resolution")
	}
	got, err = st.Get(ctx, id)
	if err != nil {
		t.Fatalf("get after reopen: %v", err)
	}
	if got.Status != StatusOpen {
		t.Fatalf("expected status open after recurrence, got %s", got.Status)
	}
	if got.Count != 1 {
		t.Fatalf("expected count reset to 1 on reopen, got %d", got.Count)
	}
}

func TestTransition_PlannedAndInvalidTransitions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	_, _ = st.Upsert(ctx, Input{
		Kind:    KindVersionDrift,
		Project: "portal",
		Title:   "多机版本不一致",
	})
	list, _ := st.List(ctx, StatusOpen, 10)
	id := list[0].ID

	if err := st.Transition(ctx, id, StatusPlanned, "plan-123"); err != nil {
		t.Fatalf("plan transition: %v", err)
	}
	got, _ := st.Get(ctx, id)
	if got.Status != StatusPlanned || got.PlanID != "plan-123" {
		t.Fatalf("expected planned with plan-123, got %+v", got)
	}

	// planned 状态再次上报不回退到 open
	created, err := st.Upsert(ctx, Input{
		Kind:    KindVersionDrift,
		Project: "portal",
		Title:   "多机版本不一致",
	})
	if err != nil || created {
		t.Fatalf("expected no reopen when planned, created=%v err=%v", created, err)
	}
	got, _ = st.Get(ctx, id)
	if got.Status != StatusPlanned {
		t.Fatalf("expected status planned preserved, got %s", got.Status)
	}

	// 非法状态值报错
	if err := st.Transition(ctx, id, Status("invalid"), ""); err == nil {
		t.Fatalf("expected error for invalid status")
	}
}
