package plan

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/runbook"
	"github.com/qiq-mine/coordinator/internal/store"
)

const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func sampleInvAndPlan(now time.Time) (*inventory.Inventory, *Plan) {
	inv := &inventory.Inventory{
		Servers: []inventory.Server{
			{Name: "gz-1", OS: "linux", Tags: []string{"灰度"}},
			{Name: "gz-2", OS: "linux", Tags: []string{"正式"}},
			{Name: "gz-3", OS: "linux", Tags: []string{"正式"}},
		},
		Projects: []inventory.Project{
			{
				Name:      "portal",
				Type:      "web",
				Repo:      "fe/portal",
				Branch:    "main",
				Build:     inventory.BuildSpec{Where: "ci", Artifact: "https://art.internal/portal/{{version}}.tar.gz"},
				Verify:    "canary-then-prod",
				HealthURL: "http://127.0.0.1:8080/healthz",
				DependsOn: []string{"api"},
			},
		},
		Deployments: []inventory.Deployment{
			{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
			{Project: "portal", Server: "gz-2", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
			{Project: "portal", Server: "gz-3", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
		},
	}

	step := func(name, run string) runbook.Step { return runbook.Step{Name: name, Run: run} }
	p := &Plan{
		ID:      "plan-001",
		Title:   "publish portal v1.2.3",
		Project: "portal",
		Ref:     "v1.2.3",
		Version: "v1.2.3",
		Basis: []BasisItem{
			{Cell: inventory.CellKey{Project: "portal", Server: "gz-1"}, Version: "v1.2.2", Status: probe.StatusHealthy, CheckedAt: now},
			{Cell: inventory.CellKey{Project: "portal", Server: "gz-2"}, Version: "v1.2.2", Status: probe.StatusHealthy, CheckedAt: now},
			{Cell: inventory.CellKey{Project: "portal", Server: "gz-3"}, Version: "v1.2.2", Status: probe.StatusHealthy, CheckedAt: now},
		},
		Waves: []Wave{
			{Index: 0, Name: "灰度", Targets: []TargetSnapshot{{Server: "gz-1", OS: "linux", Dir: "/srv/portal", Deploy: []runbook.Step{step("d", "echo d")}, Verify: []runbook.Step{step("v", "echo v")}, Rollback: []runbook.Step{step("r", "echo r")}}}},
			{Index: 1, Name: "正式", Targets: []TargetSnapshot{
				{Server: "gz-2", OS: "linux", Dir: "/srv/portal", Deploy: []runbook.Step{step("d", "echo d")}, Verify: []runbook.Step{step("v", "echo v")}, Rollback: []runbook.Step{step("r", "echo r")}},
				{Server: "gz-3", OS: "linux", Dir: "/srv/portal", Deploy: []runbook.Step{step("d", "echo d")}, Verify: []runbook.Step{step("v", "echo v")}, Rollback: []runbook.Step{step("r", "echo r")}},
			}},
		},
		FailurePlan:   FailurePlan{StopAt: "当前波次", RollbackTo: "v1.2.2"},
		Risks:         []string{"无"},
		Uncertainties: []string{"无"},
		Impact:        Impact{EstimatedDuration: 3 * time.Minute, Downtime: false, DowntimeNote: "无停机"},
		Artifact:      &artifact.Meta{URL: "https://art.internal/portal/v1.2.3.tar.gz", SHA256: testSHA, Size: 1024, Source: "ci"},
	}
	return inv, p
}

func TestComputeHash_CoversExecutionSnapshot(t *testing.T) {
	now := time.Now().UTC()
	_, base := sampleInvAndPlan(now)
	baseHash, err := ComputeHash(base)
	if err != nil {
		t.Fatal(err)
	}

	// 元信息变化不改变哈希
	_, metaChanged := sampleInvAndPlan(now)
	metaChanged.Title = "different title"
	metaChanged.ApprovedBy = "someone"
	metaChanged.Status = StatusApproved
	h, _ := ComputeHash(metaChanged)
	if h != baseHash {
		t.Fatalf("metadata change should not alter hash: %s vs %s", h, baseHash)
	}

	mutations := []struct {
		name   string
		mutate func(*Plan)
	}{
		{"project", func(p *Plan) { p.Project = "other" }},
		{"ref", func(p *Plan) { p.Ref = "v1.2.4" }},
		{"version", func(p *Plan) { p.Version = "v1.2.4" }},
		{"basis", func(p *Plan) { p.Basis[0].Version = "v1.0.0" }},
		{"target dir", func(p *Plan) { p.Waves[0].Targets[0].Dir = "/srv/other" }},
		{"step cmd", func(p *Plan) { p.Waves[0].Targets[0].Deploy[0].Run = "echo evil" }},
		{"untouched", func(p *Plan) {
			p.Untouched = []UntouchedItem{{Cell: inventory.CellKey{Project: "portal", Server: "gz-4"}, Reason: "skip"}}
		}},
		{"failurePlan", func(p *Plan) { p.FailurePlan.StopAt = "other" }},
		{"deviations", func(p *Plan) { p.Deviations = []Deviation{{Step: "d", Reason: "special"}} }},
		{"artifact sha256", func(p *Plan) { p.Artifact.SHA256 = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff" }},
		{"artifact url", func(p *Plan) { p.Artifact.URL = "https://evil.internal/x.tar.gz" }},
		{"irreversible", func(p *Plan) { p.Irreversible = []Irreversible{{Step: "m", FailureHandling: "manual"}} }},
		{"estimatedDuration", func(p *Plan) { p.Impact.EstimatedDuration = 10 * time.Minute }},
		{"runbookDraft", func(p *Plan) { p.RunbookDraft = "# new" }},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			_, cp := sampleInvAndPlan(now)
			tc.mutate(cp)
			got, err := ComputeHash(cp)
			if err != nil {
				t.Fatal(err)
			}
			if got == baseHash {
				t.Fatalf("mutation %q did not change hash", tc.name)
			}
		})
	}
}

func TestValidate_Rules(t *testing.T) {
	now := time.Now().UTC()
	depHealthy := map[string][]probe.CellReport{"api": {{Status: probe.StatusHealthy}}}

	inv, okPlan := sampleInvAndPlan(now)
	if errs := Validate(okPlan, inv, depHealthy, now); len(errs) != 0 {
		t.Fatalf("expected valid plan, got errors: %v", errs)
	}

	// 1. 缺 Artifact
	_, p := sampleInvAndPlan(now)
	p.Artifact = nil
	if errs := Validate(p, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when artifact missing")
	}

	// 2. build.where: target 无风险说明
	invTarget, pTarget := sampleInvAndPlan(now)
	invTarget.Projects[0].Build.Where = "target"
	pTarget.Artifact = nil
	pTarget.Risks = []string{"无"}
	if errs := Validate(pTarget, invTarget, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when build.where=target lacks risk note")
	}

	// 3. 无 healthUrl 未说明弱验证
	invNoH, pNoH := sampleInvAndPlan(now)
	invNoH.Projects[0].HealthURL = ""
	if errs := Validate(pNoH, invNoH, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when missing healthUrl lacks weak verify uncertainty")
	}

	invOverride, pOverride := sampleInvAndPlan(now)
	invOverride.Projects[0].HealthURL = ""
	for i := range invOverride.Deployments {
		invOverride.Deployments[i].HealthURL = "http://127.0.0.1:18080/healthz"
	}
	if errs := Validate(pOverride, invOverride, depHealthy, now); len(errs) != 0 {
		t.Errorf("deployment healthUrl override should satisfy health check requirement, got %v", errs)
	}

	// 4. 不可逆步骤无失败处理
	_, pIrr := sampleInvAndPlan(now)
	pIrr.Waves[0].Targets[0].Deploy[0].Irreversible = true
	if errs := Validate(pIrr, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when irreversible step lacks failureHandling")
	}

	// 5. Basis 过期 (>10m)
	_, pOld := sampleInvAndPlan(now)
	pOld.Basis[0].CheckedAt = now.Add(-15 * time.Minute)
	if errs := Validate(pOld, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when basis is stale")
	}

	_, pUnreach := sampleInvAndPlan(now)
	pUnreach.Basis[0].Status = probe.StatusUnreachable
	pUnreach.Basis[0].Version = probe.StatusUnknown
	if errs := Validate(pUnreach, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when basis is unreachable or version unknown")
	}

	// 5b. untouched 与 waves 重叠必须硬拦
	_, pTouch := sampleInvAndPlan(now)
	pTouch.Untouched = []UntouchedItem{{Cell: inventory.CellKey{Project: "portal", Server: "gz-1"}, Reason: "按人工要求不动"}}
	if errs := Validate(pTouch, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when untouched cell also appears in waves")
	} else {
		found := false
		for _, e := range errs {
			if e.Field == "untouched" {
				found = true
			}
		}
		if !found {
			t.Errorf("expected untouched overlap error, got %v", errs)
		}
	}

	// 6. 灰度不在第一波
	_, pWave := sampleInvAndPlan(now)
	pWave.Waves[0], pWave.Waves[1] = pWave.Waves[1], pWave.Waves[0]
	if errs := Validate(pWave, inv, depHealthy, now); len(errs) == 0 {
		t.Error("expected error when canary is not in wave 0")
	}

	// 7. 依赖项目不健康无风险明示
	depBad := map[string][]probe.CellReport{"api": {{Status: probe.StatusUnhealthy}}}
	if errs := Validate(okPlan, inv, depBad, now); len(errs) == 0 {
		t.Error("expected error when unhealthy dependsOn not noted in risks")
	}
}

func TestStore_ApproveConcurrencyAndTransitions(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := NewStore(db)
	ctx := context.Background()
	authCtx := auth.WithPrincipal(ctx, auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})

	_, p := sampleInvAndPlan(time.Now().UTC())
	if err := ps.CreateDraft(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(ctx, p.ID); err != nil {
		t.Fatal(err)
	}

	// 未认证必须失败
	if err := ps.ApprovePlan(ctx, p.ID, p.Hash); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized, got %v", err)
	}
	// 错误哈希必须失败
	if err := ps.ApprovePlan(authCtx, p.ID, "wrong-hash"); !errors.Is(err, ErrHashMismatch) {
		t.Fatalf("expected ErrHashMismatch, got %v", err)
	}

	// 10 goroutine 并发批准，恰好 1 个成功
	var okCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err == nil {
				okCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if okCount.Load() != 1 {
		t.Fatalf("expected exactly 1 approval success, got %d", okCount.Load())
	}

	got, err := ps.Get(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusApproved || got.ApprovedBy != "口令持有人 (10.0.0.9)" {
		t.Fatalf("unexpected approved plan: status=%s by=%q", got.Status, got.ApprovedBy)
	}

	// approved -> cancelled
	if err := ps.CancelApproved(authCtx, p.ID); err != nil {
		t.Fatalf("CancelApproved failed: %v", err)
	}

	// failed -> resolved
	_, p2 := sampleInvAndPlan(time.Now().UTC())
	p2.ID = "plan-002"
	_ = ps.CreateDraft(ctx, p2)
	_ = ps.MarkPendingApproval(ctx, p2.ID)
	_ = ps.ApprovePlan(authCtx, p2.ID, p2.Hash)
	_ = ps.SetStatus(ctx, p2.ID, []PlanStatus{StatusApproved}, StatusRunning)
	_ = ps.SetStatus(ctx, p2.ID, []PlanStatus{StatusRunning}, StatusFailed)
	// 正常执行失败路径已由执行器释放项目锁；无处置在跑时 Resolve 行为不变。
	if _, err := db.ExecContext(ctx, `DELETE FROM project_locks WHERE plan_id = ?`, p2.ID); err != nil {
		t.Fatal(err)
	}
	if err := ps.ResolveFailed(authCtx, p2.ID, "手动切回并恢复"); err != nil {
		t.Fatalf("ResolveFailed failed: %v", err)
	}
}

func TestValidate_RejectsConcreteRenderedDirDeletionInRollback(t *testing.T) {
	now := time.Now().UTC()
	depHealthy := map[string][]probe.CellReport{"api": {{Status: probe.StatusHealthy}}}
	inv, p := sampleInvAndPlan(now)
	p.Waves[0].Targets[0].Rollback[0].Run = "rm -r -f /srv/portal"
	if errs := Validate(p, inv, depHealthy, now); len(errs) == 0 {
		t.Fatal("expected post-render lint to reject concrete dir deletion inside rollback")
	}
}

func TestStore_ApprovePlanAtomicallyReservesProjectLock(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "plan-lock.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := NewStore(db)
	ctx := context.Background()
	authCtx := auth.WithPrincipal(ctx, auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.9", Authenticated: true})

	for _, id := range []string{"plan-lock-a", "plan-lock-b"} {
		p := &Plan{ID: id, Project: "portal", Ref: "v1", Version: "v1"}
		if err := ps.CreateDraft(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := ps.MarkPendingApproval(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	planA, _ := ps.Get(ctx, "plan-lock-a")
	planB, _ := ps.Get(ctx, "plan-lock-b")

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, item := range []*Plan{planA, planB} {
		wg.Add(1)
		go func(p *Plan) {
			defer wg.Done()
			errs <- ps.ApprovePlan(authCtx, p.ID, p.Hash)
		}(item)
	}
	wg.Wait()
	close(errs)

	var okCount, busyCount int
	for err := range errs {
		if err == nil {
			okCount++
		} else if errors.Is(err, ErrProjectBusy) {
			busyCount++
		} else {
			t.Fatalf("unexpected approve error: %v", err)
		}
	}
	if okCount != 1 || busyCount != 1 {
		t.Fatalf("ok=%d busy=%d, want exactly one success and one ErrProjectBusy", okCount, busyCount)
	}

	gotA, _ := ps.Get(ctx, "plan-lock-a")
	gotB, _ := ps.Get(ctx, "plan-lock-b")
	winner := gotA
	loser := gotB
	if gotB.Status == StatusApproved {
		winner, loser = gotB, gotA
	}
	if winner.Status != StatusApproved || loser.Status != StatusPendingApproval {
		t.Fatalf("winner=%s loser=%s, want approved/pending_approval", winner.Status, loser.Status)
	}
	var lockPlanID string
	if err := db.QueryRowContext(ctx, `SELECT plan_id FROM project_locks WHERE project = ?`, "portal").Scan(&lockPlanID); err != nil {
		t.Fatalf("expected one project lock: %v", err)
	}
	if lockPlanID != winner.ID {
		t.Fatalf("project lock owned by %q, want winner %q", lockPlanID, winner.ID)
	}

	// 撤回已批准计划必须释放占位锁，允许下一份计划批准。
	if err := ps.CancelApproved(authCtx, winner.ID); err != nil {
		t.Fatalf("CancelApproved: %v", err)
	}
	var locks int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(1) FROM project_locks WHERE project = ?`, "portal").Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("project_locks after cancel = %d, want 0", locks)
	}
	if err := ps.ApprovePlan(authCtx, loser.ID, loser.Hash); err != nil {
		t.Fatalf("approve loser after cancel: %v", err)
	}
}

func TestBuildFromIntent_LogsInvalidRunbookDraftFallback(t *testing.T) {
	dir := t.TempDir()
	rb := "# portal\n\n```yaml coordinator-runbook\nos:\n  linux:\n    deploy:\n      - name: 记录当前版本\n        run: |\n          set -e\n          cd {{dir}}\n          if [ -L current ]; then readlink current > previous.{{planID}}; else echo none > previous.{{planID}}; fi\n      - name: 切换\n        run: echo deploy {{version}}\n    verify:\n      - name: health\n        run: echo ok\n    rollback:\n      - name: revert\n        run: echo rollback\n```\n"
	if err := os.MkdirAll(filepath.Join(dir, "runbooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runbooks", "portal.md"), []byte(rb), 0o644); err != nil {
		t.Fatal(err)
	}
	store := runbook.NewStore(inventory.NewGitRepo(dir, "", "main", "", nil))

	inv := &inventory.Inventory{
		Servers: []inventory.Server{
			{Name: "gz-1", Address: "127.0.0.1", OS: "linux", Access: inventory.AccessSpec{Type: "ssh", User: "deploy", Port: 22, Credential: "env:SSH_GZ_1"}},
		},
		Projects: []inventory.Project{
			{Name: "portal", Type: "web", Repo: "fe/portal", Branch: "main", Build: inventory.BuildSpec{Where: "ci", Artifact: "https://art.internal/portal/{{version}}.tar.gz"}, Verify: "canary-then-prod", HealthURL: "http://127.0.0.1:8080/healthz"},
		},
		Deployments: []inventory.Deployment{
			{Project: "portal", Server: "gz-1", Dir: "/srv/portal", Port: 8080, Service: "portal", KeepReleases: 3},
		},
	}
	intent := Intent{
		Title:        "发布 portal v2.0.0",
		Project:      "portal",
		Ref:          "v2.0.0",
		Version:      "v2.0.0",
		Waves:        []IntentWave{{Name: "正式", Servers: []string{"gz-1"}}},
		RunbookDraft: "# not a real runbook",
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	p, err := BuildFromIntent(intent, inv, nil, store, nil, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if p == nil || len(p.Waves) != 1 || len(p.Waves[0].Targets) != 1 {
		t.Fatalf("expected fallback plan, got %+v", p)
	}
	got := logBuf.String()
	if !strings.Contains(got, "parse runbookDraft for portal (linux) failed:") {
		t.Fatalf("expected parse error in log, got %q", got)
	}
	if !strings.Contains(got, "falling back to stored runbook runbooks/portal.md") {
		t.Fatalf("expected stored runbook fallback in log, got %q", got)
	}
}
