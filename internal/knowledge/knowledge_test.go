package knowledge

import (
	"bytes"
	"context"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/redact"
)

func setupGitRepo(t *testing.T) (*inventory.GitRepo, string) {
	t.Helper()
	root := t.TempDir()
	bare := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")

	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	run(root, "init", "--bare", bare)
	run(bare, "symbolic-ref", "HEAD", "refs/heads/main")
	run(root, "clone", bare, work)
	run(work, "checkout", "-b", "main")
	run(work, "config", "user.name", "tester")
	run(work, "config", "user.email", "tester@internal")
	run(work, "commit", "--allow-empty", "-m", "init")
	run(work, "push", "-u", "origin", "main")

	return inventory.NewGitRepo(work, bare, "main", "", redact.NewScrubber()), bare
}

func commitCount(t *testing.T, bare string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-list", "--count", "HEAD")
	cmd.Dir = bare
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rev-list: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestKnowledge_AppendScrubAndReadRecent(t *testing.T) {
	repo, bare := setupGitRepo(t)
	st := NewStore(repo, redact.NewScrubber())
	st.now = func() time.Time { return time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC) }

	ctx := context.Background()
	if err := st.Append(ctx, ScopeProjects, "portal", "下载需走代理 token=sk-1234567890abcdef\n第二行", "plan-1"); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := st.Append(ctx, ScopeProjects, "portal", "nginx 重载前要等待 5 秒", "manual"); err != nil {
		t.Fatalf("append 2: %v", err)
	}

	entries, err := st.ReadRecent(ScopeProjects, "portal", 1)
	if err != nil {
		t.Fatalf("ReadRecent: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 recent entry, got %d", len(entries))
	}
	if entries[0].Raw != "2026-12-25 [manual] nginx 重载前要等待 5 秒" {
		t.Fatalf("unexpected raw entry: %q", entries[0].Raw)
	}

	all, _ := st.ReadRecent(ScopeProjects, "portal", 10)
	if len(all) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(all))
	}
	if strings.Contains(all[0].Raw, "sk-1234567890abcdef") || !strings.Contains(all[0].Raw, "[REDACTED]") {
		t.Fatalf("expected scrubbed secret in entry 0, got %q", all[0].Raw)
	}
	if got := commitCount(t, bare); got != "3" {
		t.Fatalf("expected 3 commits (init + 2 appends), got %s", got)
	}

	// 路径穿越防护
	if err := st.Append(ctx, ScopeProjects, "../evil", "bad", "manual"); err == nil {
		t.Fatalf("expected error for path traversal name")
	}
}

func TestKnowledge_RejectsLowQualityEntries(t *testing.T) {
	repo, bare := setupGitRepo(t)
	st := NewStore(repo, redact.NewScrubber())
	ctx := context.Background()
	before := commitCount(t, bare)

	for _, text := range []string{"太短", "不知道", "诊断结论：无法判断", "aaaaaaaaaaaa"} {
		if err := st.Append(ctx, ScopeProjects, "portal", text, "diag"); err == nil {
			t.Fatalf("expected quality rejection for %q", text)
		}
	}
	if err := st.Append(ctx, ScopeProjects, "portal", "gz-prod-1 发布后 healthz 返回 503，回滚后恢复", "diag"); err != nil {
		t.Fatalf("expected concrete diagnosis to pass: %v", err)
	}
	if got := commitCount(t, bare); got != before && got != "2" {
		// init + 1 successful append
		if got != "2" {
			t.Fatalf("expected only the valid append to commit, got %s (before %s)", got, before)
		}
	}
}

func TestKnowledge_ExecutorHooks_NormalSuccessDoesNotCommit(t *testing.T) {
	repo, bare := setupGitRepo(t)
	st := NewStore(repo, redact.NewScrubber())
	hooks := st.ExecutorHooks()

	p := &plan.Plan{
		ID:      "plan-ok",
		Project: "portal",
		Impact:  plan.Impact{EstimatedDuration: 120 * time.Second},
	}

	// 常规无异常成功（偏差 10s <= 60s）绝不提交
	hooks.OnSucceeded(context.Background(), p, 130*time.Second)
	if got := commitCount(t, bare); got != "1" {
		t.Fatalf("normal success MUST NOT create a git commit, got count=%s", got)
	}

	// 耗时偏差 > 30% 且 > 60s（120s -> 200s, diff=80s, 66.7%）必须提交
	hooks.OnSucceeded(context.Background(), p, 200*time.Second)
	if got := commitCount(t, bare); got != "2" {
		t.Fatalf("duration anomaly SHOULD create a git commit, got count=%s", got)
	}

	// 停下/回滚必须提交
	hooks.OnHalted(context.Background(), p, "verify", "HTTP 502")
	if got := commitCount(t, bare); got != "3" {
		t.Fatalf("halted SHOULD create a git commit, got count=%s", got)
	}
}

func TestKnowledge_FormatContext_EnforcesCaps(t *testing.T) {
	repo, _ := setupGitRepo(t)
	st := NewStore(repo, redact.NewScrubber())
	ctx := context.Background()

	for i := 1; i <= 18; i++ {
		if err := st.Append(ctx, ScopeProjects, "portal", "proj-note 发布前先核对健康检查", "manual"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 12; i++ {
		if err := st.Append(ctx, ScopeServers, "gz-prod-1", "srv-note 磁盘水位需要观察", "manual"); err != nil {
			t.Fatal(err)
		}
	}

	text := st.FormatContext("portal", []string{"gz-prod-1"})
	projCount := strings.Count(text, "proj-note")
	srvCount := strings.Count(text, "srv-note")
	if projCount != MaxProjectEntries {
		t.Fatalf("expected project cap %d, got %d", MaxProjectEntries, projCount)
	}
	if srvCount != MaxServerEntries {
		t.Fatalf("expected server cap %d, got %d", MaxServerEntries, srvCount)
	}
}

func TestKnowledge_RecordRestartRecovery_SingleCommitAndLogsFailure(t *testing.T) {
	repo, bare := setupGitRepo(t)
	st := NewStore(repo, redact.NewScrubber())
	ctx := context.Background()

	before := commitCount(t, bare)
	if before != "1" {
		t.Fatalf("expected initial commit count 1, got %s", before)
	}

	plans := []*plan.Plan{
		{ID: "plan-a", Project: "portal"},
		{ID: "plan-b", Project: "portal"},
		{ID: "plan-c", Project: "api"},
	}
	if err := st.RecordRestartRecovery(ctx, plans); err != nil {
		t.Fatalf("RecordRestartRecovery failed: %v", err)
	}
	// 3 个遗留计划跨 2 个项目，仅产生 1 条汇总 Git 提交
	if got := commitCount(t, bare); got != "2" {
		t.Fatalf("expected single summary commit (count=2), got %s", got)
	}

	portalEntries, err := st.ReadRecent(ScopeProjects, "portal", 10)
	if err != nil || len(portalEntries) != 1 || !strings.Contains(portalEntries[0].Raw, "plan-a, plan-b") {
		t.Fatalf("unexpected portal entries: err=%v entries=%+v", err, portalEntries)
	}
	apiEntries, err := st.ReadRecent(ScopeProjects, "api", 10)
	if err != nil || len(apiEntries) != 1 || !strings.Contains(apiEntries[0].Raw, "plan-c") {
		t.Fatalf("unexpected api entries: err=%v entries=%+v", err, apiEntries)
	}

	// 提交失败必须打日志
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	badStore := NewStore(nil, redact.NewScrubber())
	if err := badStore.RecordRestartRecovery(ctx, plans); err == nil {
		t.Fatal("expected error when repo is nil")
	}
	if !strings.Contains(buf.String(), "knowledge restart recovery failed") {
		t.Fatalf("expected failure log, got %q", buf.String())
	}
}
