package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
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

func TestResolveArtifact_UsesConfiguredStoreCredential(t *testing.T) {
	const wantSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var gotAuth atomic.Value
	gotAuth.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/portal/v9.tar.gz" && r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "128")
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/portal/v9.tar.gz.sha256" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(wantSHA + "\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	invYAML := `
servers:
  - name: gz-1
    address: 10.0.0.1
    os: linux
    access:
      type: ssh
      user: deploy
      credential: env:SSH_KEY
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: ci
      artifact: ` + srv.URL + `/portal/{{version}}.tar.gz
    verify: smoke
deployments:
  - project: portal
    server: gz-1
    dir: /srv/portal
    port: 8080
    service: portal
`
	if err := os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(invYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := inventory.NewGitRepo(dir, "", "main", "", redact.NewScrubber())
	invMgr := inventory.NewManager(repo)
	if _, err := invMgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	ro := NewReadOnlyToolset(invMgr, nil, nil, nil, nil, nil, nil, redact.NewScrubber())
	ro.SetArtifactStore(srv.URL, "wired-store-token")
	meta, err := ro.ResolveArtifact(context.Background(), "portal", "v9")
	if err != nil {
		t.Fatal(err)
	}
	if meta.SHA256 != wantSHA {
		t.Fatalf("sha = %s", meta.SHA256)
	}
	if got := gotAuth.Load().(string); got != "Bearer wired-store-token" {
		t.Fatalf("Authorization = %q", got)
	}
}

func TestActionToolset_ConcurrentApproveSameProjectOneWinner(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tools-lock.db"))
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
	for _, id := range []string{"plan-tool-a", "plan-tool-b"} {
		p := &plan.Plan{ID: id, Project: "portal", Ref: "v1", Version: "v1"}
		if err := ps.CreateDraft(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := ps.MarkPendingApproval(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"plan-tool-a", "plan-tool-b"} {
		wg.Add(1)
		go func(planID string) {
			defer wg.Done()
			_, err := actions.ApprovePlan(authCtx, planID)
			results <- err
		}(id)
	}
	wg.Wait()
	close(results)
	var okCount, busyCount int
	for err := range results {
		if err == nil {
			okCount++
			continue
		}
		if strings.Contains(err.Error(), "is busy") {
			busyCount++
			continue
		}
		t.Fatalf("unexpected error: %v", err)
	}
	if okCount != 1 || busyCount != 1 {
		t.Fatalf("ok=%d busy=%d, want exactly one success and one busy rejection", okCount, busyCount)
	}
	gotA, _ := ps.Get(ctx, "plan-tool-a")
	gotB, _ := ps.Get(ctx, "plan-tool-b")
	approvedCount := 0
	for _, p := range []*plan.Plan{gotA, gotB} {
		if p.Status == plan.StatusApproved {
			approvedCount++
		}
	}
	if approvedCount != 1 {
		t.Fatalf("approved count = %d, want 1", approvedCount)
	}
}
