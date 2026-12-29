package web

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
	"github.com/qiq-mine/coordinator/internal/store"
	"github.com/qiq-mine/coordinator/internal/suggest"
	"github.com/qiq-mine/coordinator/internal/tools"
)

func setupTestServer(t *testing.T) (*Server, *plan.Store, *suggest.Store) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_ = store.Migrate(context.Background(), db)

	invYAML := "servers: []\nprojects: []\ndeployments: []\n"
	_ = os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(invYAML), 0o644)
	repo := inventory.NewGitRepo(dir, "", "main", "", redact.NewScrubber())
	invMgr := inventory.NewManager(repo)
	_, _ = invMgr.Load(context.Background())

	ps := plan.NewStore(db)
	ss := suggest.NewStore(db)
	execEng := newDummyExecutor(db, ps)
	ro := tools.NewReadOnlyToolset(invMgr, nil, nil, nil, nil, ps, nil, redact.NewScrubber())
	ac := tools.NewActionToolset(ps)
	rt := agents.NewRuntime(nil, ro, ac, invMgr, nil, ps, redact.NewScrubber())

	static := fstest.MapFS{
		"index.html": {Data: []byte("<html><body>coordinator-spa</body></html>")},
	}
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Inventory:     invMgr,
		Plans:         ps,
		Suggestions:   ss,
		Agents:        rt,
		Executor:      execEng,
		StaticFS:      static,
	})
	return srv, ps, ss
}

func TestTokenGuard_RejectsQueryAndRateLimits(t *testing.T) {
	srv, _, _ := setupTestServer(t)
	h := srv.Handler()

	// 只读接口免口令
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", rec.Code)
	}

	// SPA fallback
	req = httptest.NewRequest(http.MethodGet, "/plans/plan-1", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "coordinator-spa") {
		t.Fatalf("SPA fallback failed: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// URL query 带口令必须拒绝 401
	req = httptest.NewRequest(http.MethodPost, "/api/chat?token=secret-operator-token", bytes.NewReader([]byte(`{"message":"hi"}`)))
	req.RemoteAddr = "10.0.0.99:1234"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("query token should return 401, got %d", rec.Code)
	}

	// 连续失败触发 429
	for i := 0; i < 4; i++ {
		req = httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader([]byte(`{"message":"hi"}`)))
		req.RemoteAddr = "10.0.0.99:1234"
		req.Header.Set("Authorization", "Bearer wrong")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader([]byte(`{"message":"hi"}`)))
	req.RemoteAddr = "10.0.0.99:1234"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after repeated failures, got %d", rec.Code)
	}
}

type recordingChatModel struct {
	reply string
	got   string
}

func (m *recordingChatModel) Complete(_ context.Context, _, user string) (string, error) {
	m.got = user
	return m.reply, nil
}

func TestChatSSE_SessionIDOptionalAndContinuesAcrossRequests(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_ = store.Migrate(context.Background(), db)
	sdb, err := store.Open(filepath.Join(dir, "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	_ = store.MigrateSessions(context.Background(), sdb)

	invYAML := "servers: []\nprojects: []\ndeployments: []\n"
	_ = os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(invYAML), 0o644)
	repo := inventory.NewGitRepo(dir, "", "main", "", redact.NewScrubber())
	invMgr := inventory.NewManager(repo)
	_, _ = invMgr.Load(context.Background())
	ps := plan.NewStore(db)
	model := &recordingChatModel{reply: "记住了"}
	ro := tools.NewReadOnlyToolset(invMgr, nil, nil, nil, nil, ps, nil, redact.NewScrubber())
	rt := agents.NewRuntime(model, ro, tools.NewActionToolset(ps), invMgr, nil, ps, redact.NewScrubber())
	rt.SetSessions(agents.NewSessionStore(sdb))
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Inventory:     invMgr,
		Plans:         ps,
		Agents:        rt,
		StaticFS:      fstest.MapFS{"index.html": {Data: []byte("ok")}},
	})
	h := srv.Handler()

	post := func(body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader([]byte(body)))
		req.Header.Set("Authorization", "Bearer secret-operator-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/chat = %d body=%s", rec.Code, rec.Body.String())
		}
	}

	post(`{"message":"看看状态"}`)
	post(`{"message":"我叫小舟","sessionId":"sess-web-1"}`)
	post(`{"message":"我叫什么","sessionId":"sess-web-1"}`)
	if !strings.Contains(model.got, "我叫小舟") {
		t.Fatalf("second request in same session missing history:\n%s", model.got)
	}
}

func TestApproveAndChatSSE_DeterministicCard(t *testing.T) {
	srv, ps, _ := setupTestServer(t)
	h := srv.Handler()

	p := &plan.Plan{
		ID:      "plan-card-1",
		Title:   "发布 portal",
		Project: "portal",
		Ref:     "v1.2.3",
		Version: "v1.2.3",
		Impact:  plan.Impact{EstimatedDuration: 2 * time.Minute},
	}
	_ = ps.CreateDraft(context.Background(), p)
	_ = ps.MarkPendingApproval(context.Background(), p.ID)

	// 确定性卡片视图
	req := httptest.NewRequest(http.MethodGet, "/api/plans/plan-card-1", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET plan = %d", rec.Code)
	}
	var card PlanCardView
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if card.Hash != p.Hash || card.ShortHash != p.Hash[:12] {
		t.Fatalf("card hash mismatch: %+v", card)
	}

	// 对话 SSE
	req = httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader([]byte(`{"message":"看看状态"}`)))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"event: tool_trace", "event: plan_card", "event: text", "event: done"} {
		if !strings.Contains(body, want) {
			t.Errorf("SSE response missing %q:\n%s", want, body)
		}
	}

	// 批准接口
	approveBody, _ := json.Marshal(map[string]string{"hash": p.Hash})
	req = httptest.NewRequest(http.MethodPost, "/api/plans/plan-card-1/approve", bytes.NewReader(approveBody))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d body=%s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, _ := ps.Get(context.Background(), p.ID)
		if got != nil && (got.Status == plan.StatusSucceeded || got.Status == plan.StatusFailed || got.Status == plan.StatusHalted) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("approved plan did not finish execution, status=%v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newDummyExecutor(db *sql.DB, ps *plan.Store) *executor.Engine {
	return executor.NewEngine(db, ps, nil, nil, nil, nil, nil, redact.NewScrubber(), executor.NewEventBus(), executor.Config{})
}

func TestApprovePlan_RejectsWhenProjectBusy(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	// Seed project_locks row to simulate running execution
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO project_locks(project, plan_id, acquired_at) VALUES(?, ?, ?)`,
		"portal", "plan-running", time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}

	ps := plan.NewStore(db)
	p := &plan.Plan{
		ID:      "plan-waiting",
		Title:   "发布 portal",
		Project: "portal",
		Ref:     "v1.2.4",
		Version: "v1.2.4",
		Impact:  plan.Impact{EstimatedDuration: time.Minute},
	}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}

	// Wire executor backed by the same DB
	execEng := newDummyExecutor(db, ps)
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Plans:         ps,
		Executor:      execEng,
	})

	approveBody, _ := json.Marshal(map[string]string{"hash": p.Hash})
	req := httptest.NewRequest(http.MethodPost, "/api/plans/plan-waiting/approve", bytes.NewReader(approveBody))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when project busy, got %d body=%s", rec.Code, rec.Body.String())
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusPendingApproval {
		t.Fatalf("plan must remain pending_approval when rejected due to busy, got %s", got.Status)
	}
}

func TestSuggestionsAPI_PublicReadAndProtectedWrites(t *testing.T) {
	srv, _, ss := setupTestServer(t)
	h := srv.Handler()

	_, err := ss.Upsert(context.Background(), suggest.Input{
		Kind:     suggest.KindUnhealthy,
		Project:  "portal",
		Server:   "gz-prod-1",
		Severity: "error",
		Title:    "portal 健康检查异常",
		Detail:   "token=sk-1234567890abcdef",
		Evidence: []string{"HTTP 502"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// GET 免口令且已脱敏
	req := httptest.NewRequest(http.MethodGet, "/api/suggestions", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/suggestions = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "sk-1234567890abcdef") {
		t.Fatalf("expected scrubbed response, got %s", rec.Body.String())
	}
	var listed struct {
		Suggestions []suggest.Suggestion `json:"suggestions"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Suggestions) != 1 {
		t.Fatalf("expected 1 suggestion, got %d", len(listed.Suggestions))
	}
	id := listed.Suggestions[0].ID

	// 未带口令 dismiss -> 401
	req = httptest.NewRequest(http.MethodPost, "/api/suggestions/"+id+"/dismiss", nil)
	req.RemoteAddr = "10.0.0.20:1111"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated dismiss, got %d", rec.Code)
	}

	// 未带口令 plan -> 401
	req = httptest.NewRequest(http.MethodPost, "/api/suggestions/"+id+"/plan", bytes.NewReader([]byte(`{}`)))
	req.RemoteAddr = "10.0.0.21:1111"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated plan, got %d", rec.Code)
	}

	// 未配置模型时带口令 plan -> 422，且建议必须保持 open
	req = httptest.NewRequest(http.MethodPost, "/api/suggestions/"+id+"/plan", bytes.NewReader([]byte(`{}`)))
	req.RemoteAddr = "10.0.0.21:1111"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 when model not configured, got %d body=%s", rec.Code, rec.Body.String())
	}
	stillOpen, err := ss.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if stillOpen.Status != suggest.StatusOpen || stillOpen.PlanID != "" {
		t.Fatalf("suggestion must remain open on planning failure, got %+v", stillOpen)
	}

	// 带口令 dismiss -> 200
	req = httptest.NewRequest(http.MethodPost, "/api/suggestions/"+id+"/dismiss", nil)
	req.RemoteAddr = "10.0.0.21:1111"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss suggestion = %d body=%s", rec.Code, rec.Body.String())
	}
}

type stubChatModel struct {
	reply string
	err   error
}

func (m *stubChatModel) Complete(_ context.Context, _, _ string) (string, error) {
	return m.reply, m.err
}

type fakeWebProbeChannel struct{ out string }

func (f fakeWebProbeChannel) Exec(context.Context, string, time.Duration) (channel.ExecResult, error) {
	return channel.ExecResult{Output: f.out, ExitCode: 0}, nil
}

type fakeWebProbeProvider struct{ ch channel.Channel }

func (f fakeWebProbeProvider) ForServer(inventory.Server) (channel.Channel, error) { return f.ch, nil }

func TestPlanSuggestion_GeneratesPlanOrKeepsOpen(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "sug_plan.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	invYAML := `servers:
  - name: gz-prod-1
    os: linux
    address: 10.0.0.1
    access:
      type: opencode
      url: http://10.0.0.1:4096
      credential: env:SSH_KEY
    tags: [正式]
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: target
    verify: smoke
    healthUrl: http://127.0.0.1:8080/healthz
deployments:
  - project: portal
    server: gz-prod-1
    dir: /opt/portal
    port: 8080
    service: portal
    keepReleases: 3
`
	rbMD := "# portal\n\n```yaml coordinator-runbook\nos:\n  linux:\n    deploy:\n      - name: switch\n        run: \"echo deploy {{version}}\"\n    verify:\n      - name: health\n        run: \"echo ok\"\n    rollback:\n      - name: restore\n        run: \"echo rollback\"\n```\n"
	if err := os.MkdirAll(filepath.Join(dir, "runbooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(invYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runbooks", "portal.md"), []byte(rbMD), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := inventory.NewGitRepo(dir, "", "main", "", redact.NewScrubber())
	invMgr := inventory.NewManager(repo)
	if _, err := invMgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	rbStore := runbook.NewStore(repo)
	ps := plan.NewStore(db)
	ss := suggest.NewStore(db)
	prober := probe.NewProber(fakeWebProbeProvider{ch: fakeWebProbeChannel{
		out: "---VERSION---\nv1.0.0\n---DISK---\n20\n---SERVICE---\nactive\n---HEALTH---\n200\n---RELEASES---\nv1.0.0\n",
	}}, 5*time.Second)
	ro := tools.NewReadOnlyToolset(invMgr, rbStore, prober, nil, nil, ps, nil, redact.NewScrubber())
	ac := tools.NewActionToolset(ps)

	validReply := `{"action":"plan","project":"portal","version":"v1.2.3","intent":{"title":"修复 portal 健康检查","request":"据此出计划","project":"portal","ref":"v1.2.3","version":"v1.2.3","waves":[{"name":"波次1","servers":["gz-prod-1"],"criteria":"健康检查通过"}],"failurePlan":{"stopAt":"波次1失败即停","rollbackTo":"上一版"},"risks":["在正式机现场构建（build.where=target）"],"uncertainties":["无"],"impact":{"estimatedDuration":60000000000,"downtime":false,"downtimeNote":"无"}}}`
	model := &stubChatModel{reply: validReply}
	rt := agents.NewRuntime(model, ro, ac, invMgr, rbStore, ps, redact.NewScrubber())

	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Inventory:     invMgr,
		Plans:         ps,
		Suggestions:   ss,
		Agents:        rt,
	})
	h := srv.Handler()

	_, err = ss.Upsert(context.Background(), suggest.Input{
		Kind:     suggest.KindUnhealthy,
		Project:  "portal",
		Server:   "gz-prod-1",
		Severity: "error",
		Title:    "portal 健康检查异常",
		Detail:   "HTTP 502",
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := ss.List(context.Background(), suggest.StatusOpen, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 open suggestion, err=%v len=%d", err, len(list))
	}
	sugID := list[0].ID

	// 1. 规划成功 -> 生成 pending_approval 计划，建议变为 planned 且写入对应 planId
	req := httptest.NewRequest(http.MethodPost, "/api/suggestions/"+sugID+"/plan", bytes.NewReader([]byte(`{}`)))
	req.RemoteAddr = "10.0.0.30:1111"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on successful plan suggestion, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Suggestion suggest.Suggestion `json:"suggestion"`
		Plan       PlanCardView       `json:"plan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Suggestion.Status != suggest.StatusPlanned {
		t.Fatalf("expected suggestion planned, got %s", resp.Suggestion.Status)
	}
	if resp.Plan.ID == "" || resp.Suggestion.PlanID != resp.Plan.ID {
		t.Fatalf("expected suggestion.planId=%q to match generated plan id", resp.Plan.ID)
	}
	if resp.Plan.Status != plan.StatusPendingApproval {
		t.Fatalf("expected generated plan pending_approval, got %s", resp.Plan.Status)
	}
}

func TestReloadInventory_RequiresTokenAndPicksUpChanges(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "reload.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_ = store.Migrate(context.Background(), db)

	invYAML := `servers:
  - name: gz-1
    os: linux
    address: 10.0.0.1
    access:
      type: opencode
      url: http://10.0.0.1:4096
      credential: env:OC1
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: target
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
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Inventory:     invMgr,
		Plans:         plan.NewStore(db),
	})
	h := srv.Handler()

	req := httptest.NewRequest(http.MethodPost, "/api/inventory/reload", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("reload without token = %d, want 401", rec.Code)
	}

	updated := strings.Replace(invYAML, "gz-1", "gz-9", -1)
	if err := os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(updated), 0o644); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/inventory/reload", nil)
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("reload = %d body=%s", rec.Code, rec.Body.String())
	}
	if invMgr.Current().Servers[0].Name != "gz-9" {
		t.Fatalf("expected reloaded server gz-9, got %s", invMgr.Current().Servers[0].Name)
	}
}

func TestEventsSSE_ClosesWhenShutdownSignalFires(t *testing.T) {
	for _, withExecutor := range []bool{false, true} {
		name := "without-executor"
		if withExecutor {
			name = "connected-executor"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db, err := store.Open(filepath.Join(dir, "sse.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := store.Migrate(context.Background(), db); err != nil {
				t.Fatal(err)
			}
			ps := plan.NewStore(db)
			cfg := Config{
				OperatorToken: "secret-operator-token",
				Scrubber:      redact.NewScrubber(),
				Plans:         ps,
			}
			stopCtx, cancel := context.WithCancel(context.Background())
			cfg.ShutdownCtx = stopCtx
			if withExecutor {
				cfg.Executor = newDummyExecutor(db, ps)
			}
			srv := NewServer(cfg)
			ts := httptest.NewServer(srv.Handler())
			t.Cleanup(ts.Close)

			req, err := http.NewRequest(http.MethodGet, ts.URL+"/api/events", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			br := bufio.NewReader(resp.Body)
			// Wait until the handler has registered the stream and flushed the initial event (through its blank line).
			wantEvent := "event: ping"
			if withExecutor {
				wantEvent = "event: connected"
			}
			sawEvent := false
			for {
				line, readErr := br.ReadString('\n')
				if readErr != nil {
					t.Fatalf("SSE stream closed before initial event: %v", readErr)
				}
				if strings.TrimSpace(line) == wantEvent {
					sawEvent = true
					continue
				}
				if sawEvent && strings.TrimSpace(line) == "" {
					break
				}
			}

			cancel()
			eof := make(chan error, 1)
			go func() {
				_, readErr := br.ReadByte()
				eof <- readErr
			}()
			select {
			case readErr := <-eof:
				if readErr == nil {
					t.Fatal("expected SSE stream to close on shutdown signal")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("SSE stream stayed open after shutdown signal")
			}
		})
	}
}

type blockingExecChannel struct {
	release chan struct{}
}

func (c *blockingExecChannel) Exec(ctx context.Context, _ string, _ time.Duration) (channel.ExecResult, error) {
	select {
	case <-c.release:
		return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
	case <-ctx.Done():
		return channel.ExecResult{ExitCode: -1, TimedOut: true}, ctx.Err()
	}
}

type blockingChannelProvider struct {
	ch *blockingExecChannel
}

func (p *blockingChannelProvider) ForServer(inventory.Server) (channel.Channel, error) {
	return p.ch, nil
}

func TestApprovePlan_ConcurrentSameProjectOnlyOneSucceeds(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "approve-race.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy: []runbook.Step{{Name: "deploy", Run: "sleep"}},
	}}}}
	for _, id := range []string{"plan-race-a", "plan-race-b"} {
		p := &plan.Plan{ID: id, Project: "portal", Ref: "v1", Version: "v1", Waves: wave}
		if err := ps.CreateDraft(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		if err := ps.MarkPendingApproval(context.Background(), id); err != nil {
			t.Fatal(err)
		}
	}
	planA, _ := ps.Get(context.Background(), "plan-race-a")
	planB, _ := ps.Get(context.Background(), "plan-race-b")
	bch := &blockingExecChannel{release: make(chan struct{})}
	eng := executor.NewEngine(db, ps, nil, &blockingChannelProvider{ch: bch}, nil, nil, executor.PassThroughVerifier{}, redact.NewScrubber(), executor.NewEventBus(), executor.Config{})
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Plans:         ps,
		Executor:      eng,
	})
	h := srv.Handler()

	codes := make(chan int, 2)
	var wg sync.WaitGroup
	for _, p := range []*plan.Plan{planA, planB} {
		wg.Add(1)
		go func(p *plan.Plan) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]string{"hash": p.Hash})
			req := httptest.NewRequest(http.MethodPost, "/api/plans/"+p.ID+"/approve", bytes.NewReader(body))
			req.RemoteAddr = "10.0.0.10:5555"
			req.Header.Set("Authorization", "Bearer secret-operator-token")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			codes <- rec.Code
		}(p)
	}
	wg.Wait()
	close(codes)
	var okCount, conflictCount int
	for code := range codes {
		switch code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected HTTP status %d", code)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("200=%d 409=%d, want exactly one winner", okCount, conflictCount)
	}
	gotA, _ := ps.Get(context.Background(), "plan-race-a")
	gotB, _ := ps.Get(context.Background(), "plan-race-b")
	pendingCount := 0
	var winnerID string
	for _, p := range []*plan.Plan{gotA, gotB} {
		if p.Status == plan.StatusPendingApproval {
			pendingCount++
		} else {
			winnerID = p.ID
		}
	}
	if pendingCount != 1 {
		t.Fatalf("loser must remain pending_approval, pending=%d", pendingCount)
	}
	close(bch.release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ := ps.Get(context.Background(), winnerID)
		if got != nil && got.Status == plan.StatusSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("winner %s did not finish after unblock, status=%v", winnerID, got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartApprovedPlan_RecordsDeterministicStartupFailure(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "start-fail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	p := &plan.Plan{
		ID:      "plan-start-fail",
		Title:   "发布 portal",
		Project: "portal",
		Ref:     "v1.2.4",
		Version: "v1.2.4",
		Impact:  plan.Impact{EstimatedDuration: time.Minute},
	}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.10", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	// 模拟确定性启动失败：批准后数据库中的锁定哈希被破坏，Execute 将稳定返回哈希不匹配。
	if _, err := db.ExecContext(context.Background(), `UPDATE plans SET hash = 'tampered-hash' WHERE id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}

	eng := executor.NewEngine(db, ps, nil, nil, nil, nil, nil, redact.NewScrubber(), executor.NewEventBus(), executor.Config{})
	srv := NewServer(Config{
		Scrubber: redact.NewScrubber(),
		Plans:    ps,
		Executor: eng,
	})
	ch, cancel := eng.Events().Subscribe()
	defer cancel()
	srv.startApprovedPlan(p.ID)

	var got executor.Event
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == "plan_failed" && ev.Phase == "execute_start" && ev.PlanID == p.ID {
				got = ev
				goto found
			}
		case <-deadline:
			t.Fatal("expected SSE startup failure alert event")
		}
	}
found:
	if !strings.Contains(got.Message, "hash mismatch") {
		t.Fatalf("alert message = %q, want hash mismatch detail", got.Message)
	}
	after, err := ps.Get(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != plan.StatusFailed {
		t.Fatalf("plan status = %s, want failed after deterministic startup failure", after.Status)
	}
	var locks int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("startup failure left %d approval lock(s)", locks)
	}
	var runStatus, runPhase, runErr string
	if err := db.QueryRowContext(context.Background(), `SELECT status, phase, error FROM plan_runs WHERE plan_id = ? ORDER BY started_at DESC LIMIT 1`, p.ID).Scan(&runStatus, &runPhase, &runErr); err != nil {
		t.Fatalf("expected failed startup run record: %v", err)
	}
	if runStatus != string(plan.StatusFailed) || runPhase != "execute_start" || !strings.Contains(runErr, "hash mismatch") {
		t.Fatalf("startup run record = (%s,%s,%q)", runStatus, runPhase, runErr)
	}
}

func TestStartApprovedPlan_ShutdownKeepsApprovalReservation(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "start-shutdown.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	p := &plan.Plan{ID: "plan-start-shutdown", Project: "portal", Ref: "v1", Version: "v1"}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.10", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	eng := executor.NewEngine(db, ps, nil, nil, nil, nil, nil, redact.NewScrubber(), executor.NewEventBus(), executor.Config{})
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := eng.RecordStartupFailure(context.Background(), p.ID, executor.ErrShuttingDown); err != nil {
		t.Fatalf("transient shutdown startup failure should not fail recording: %v", err)
	}
	after, _ := ps.Get(context.Background(), p.ID)
	if after.Status != plan.StatusApproved {
		t.Fatalf("approved reservation during shutdown must stay approved, got %s", after.Status)
	}
	var locks int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 1 {
		t.Fatalf("shutdown startup failure must keep approval lock, got %d", locks)
	}
}

func TestApprovePlan_NoExecutorExplicitErrorAndRelease(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "no-exec.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	p := &plan.Plan{ID: "plan-no-exec", Project: "portal", Ref: "v1", Version: "v1"}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	srv := NewServer(Config{OperatorToken: "secret-operator-token", Scrubber: redact.NewScrubber(), Plans: ps})
	body, _ := json.Marshal(map[string]string{"hash": p.Hash})
	req := httptest.NewRequest(http.MethodPost, "/api/plans/"+p.ID+"/approve", bytes.NewReader(body))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("approve without executor = %d body=%s, want 503 explicit error", rec.Code, rec.Body.String())
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusPendingApproval {
		t.Fatalf("approve without executor must keep pending_approval, got %s", got.Status)
	}

	// 兼容异步/对话批准回调先落库 approved 的路径：startApprovedPlan 必须释放占位锁。
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.10", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	srv.startApprovedPlan(p.ID)
	got, _ = ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("approved plan without executor should be failed after callback, got %s", got.Status)
	}
	var locks int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("approved plan without executor leaked %d project lock(s)", locks)
	}
}

func TestDisposePlan_ReturnsBusyErrorInsteadOfSilent200(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "dispose-busy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	p := &plan.Plan{ID: "plan-dispose-web-busy", Project: "portal", Ref: "v1", Version: "v1"}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.SetStatus(context.Background(), p.ID, []plan.PlanStatus{plan.StatusDraft}, plan.StatusHalted); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(),
		`INSERT INTO project_locks(project, plan_id, acquired_at) VALUES(?, ?, ?)`,
		"portal", "plan-other-running", time.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		t.Fatal(err)
	}
	eng := newDummyExecutor(db, ps)
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Plans:         ps,
		Executor:      eng,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/plans/"+p.ID+"/dispose", bytes.NewReader([]byte(`{"action":"rollback"}`)))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("dispose busy HTTP = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "busy") && !strings.Contains(rec.Body.String(), "running") && !strings.Contains(rec.Body.String(), "项目") {
		t.Fatalf("dispose busy error should explain project busy: %s", rec.Body.String())
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusHalted {
		t.Fatalf("busy dispose changed plan status to %s", got.Status)
	}
}

type blockingChatModel struct {
	started chan struct{}
}

func (m *blockingChatModel) Complete(ctx context.Context, _, _ string) (string, error) {
	close(m.started)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestChatSSE_UsesShutdownContext(t *testing.T) {
	model := &blockingChatModel{started: make(chan struct{})}
	rt := agents.NewRuntime(model, nil, tools.NewActionToolset(nil), nil, nil, nil, redact.NewScrubber())
	shutdownCtx, cancel := context.WithCancel(context.Background())
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Agents:        rt,
		ShutdownCtx:   shutdownCtx,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", bytes.NewReader([]byte(`{"message":"看看状态"}`)))
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		srv.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	select {
	case <-model.started:
	case <-time.After(2 * time.Second):
		t.Fatal("chat model did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("chat SSE did not stop when shutdown signal fired")
	}
	if !strings.Contains(rec.Body.String(), "event: done") {
		t.Fatalf("chat SSE should finish cleanly after shutdown, body=%s", rec.Body.String())
	}
}

func TestStartApprovedPlan_ManualEndpointRecoversRetainedReservation(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "manual-start.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	wave := []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
		Server: "gz-1", OS: "linux", Dir: "/srv/portal",
		Deploy:   []runbook.Step{{Name: "deploy", Run: "echo deploy"}},
		Verify:   []runbook.Step{{Name: "verify", Run: "echo verify"}},
		Rollback: []runbook.Step{{Name: "rollback", Run: "echo rollback"}},
	}}}}
	p := &plan.Plan{ID: "plan-manual-start", Project: "portal", Ref: "v1", Version: "v1", Waves: wave}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.10", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	eng := executor.NewEngine(db, ps, nil, fakeWebProbeProvider{ch: fakeWebProbeChannel{out: "ok"}}, nil, nil,
		executor.PassThroughVerifier{}, redact.NewScrubber(), executor.NewEventBus(), executor.Config{
			StepDefaultTimeout:   2 * time.Second,
			MinWatchdogThreshold: time.Second,
			RollbackTimeout:      2 * time.Second,
		})
	// 模拟 R11 可重试启动失败：计划仍 approved 且保留批准占位锁。
	if err := eng.RecordStartupFailure(context.Background(), p.ID, executor.ErrProjectBusy); err != nil {
		t.Fatal(err)
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusApproved {
		t.Fatalf("retryable failure status = %s, want approved", got.Status)
	}
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Plans:         ps,
		Executor:      eng,
	})
	h := srv.Handler()

	// 非 approved 计划不能通过手动启动入口执行。
	pending := &plan.Plan{ID: "plan-not-approved", Project: "other", Ref: "v1", Version: "v1"}
	if err := ps.CreateDraft(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/plans/"+pending.ID+"/start", nil)
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("start non-approved = %d body=%s, want 409", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/plans/"+p.ID+"/start", nil)
	req.RemoteAddr = "10.0.0.10:5555"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("start approved retained plan = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, _ = ps.Get(context.Background(), p.ID)
		if got != nil && got.Status == plan.StatusSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("manual start did not execute retained approved plan: status=%v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	var locks int
	if err := db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE project = ?`, p.Project).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("manual start left %d project lock(s)", locks)
	}
}

type funcExecChannel struct {
	fn func(ctx context.Context, cmd string) (channel.ExecResult, error)
}

func (c *funcExecChannel) Exec(ctx context.Context, cmd string, _ time.Duration) (channel.ExecResult, error) {
	return c.fn(ctx, cmd)
}

type singleChannelProvider struct{ ch channel.Channel }

func (p singleChannelProvider) ForServer(inventory.Server) (channel.Channel, error) { return p.ch, nil }

func TestResolvePlan_RejectedWhileDisposeRollbackInProgress(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "resolve-dispose.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	ps := plan.NewStore(db)
	var phase atomic.Int32
	rollbackStarted := make(chan struct{})
	releaseRollback := make(chan struct{})
	var startOnce sync.Once
	ch := &funcExecChannel{fn: func(_ context.Context, cmd string) (channel.ExecResult, error) {
		switch {
		case strings.Contains(cmd, "echo deploy-fail"):
			return channel.ExecResult{ExitCode: 1}, nil
		case strings.Contains(cmd, "echo rollback-step"):
			if phase.Load() == 1 {
				startOnce.Do(func() { close(rollbackStarted) })
				<-releaseRollback
			}
			return channel.ExecResult{ExitCode: 1}, nil
		default:
			return channel.ExecResult{ExitCode: 0, Output: "ok"}, nil
		}
	}}
	eng := executor.NewEngine(db, ps, nil, singleChannelProvider{ch: ch}, nil, nil,
		executor.PassThroughVerifier{}, redact.NewScrubber(), executor.NewEventBus(), executor.Config{
			StepDefaultTimeout:   2 * time.Second,
			MinWatchdogThreshold: time.Second,
			RollbackTimeout:      3 * time.Second,
		})
	p := &plan.Plan{
		ID: "plan-resolve-dispose", Project: "portal", Ref: "v1", Version: "v1",
		Waves: []plan.Wave{{Index: 0, Name: "灰度", Targets: []plan.TargetSnapshot{{
			Server: "gz-1", OS: "linux", Dir: "/srv/portal",
			Deploy:   []runbook.Step{{Name: "deploy", Run: "echo deploy-fail"}},
			Verify:   []runbook.Step{{Name: "verify", Run: "echo verify"}},
			Rollback: []runbook.Step{{Name: "rollback", Run: "echo rollback-step"}},
		}}}},
	}
	if err := ps.CreateDraft(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := ps.MarkPendingApproval(context.Background(), p.ID); err != nil {
		t.Fatal(err)
	}
	authCtx := auth.WithPrincipal(context.Background(), auth.Principal{Actor: "口令持有人", SourceIP: "10.0.0.10", Authenticated: true})
	if err := ps.ApprovePlan(authCtx, p.ID, p.Hash); err != nil {
		t.Fatal(err)
	}
	// 真实执行失败（自动回滚也失败）进入 failed，执行器释放项目锁。
	if err := eng.Execute(context.Background(), p.ID); err == nil {
		t.Fatal("expected setup deploy/rollback failure")
	}
	got, _ := ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("setup status = %s, want failed", got.Status)
	}
	var locks int
	if err := db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 0 {
		t.Fatalf("setup failed plan left %d lock(s)", locks)
	}

	phase.Store(1)
	disposeDone := make(chan error, 1)
	go func() { disposeDone <- eng.Dispose(context.Background(), p.ID, "rollback") }()
	select {
	case <-rollbackStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("Dispose rollback did not start")
	}
	srv := NewServer(Config{
		OperatorToken: "secret-operator-token",
		Scrubber:      redact.NewScrubber(),
		Plans:         ps,
		Executor:      eng,
	})
	resolveReq := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/plans/"+p.ID+"/resolve", bytes.NewReader([]byte(`{"note":"人工确认恢复"}`)))
		req.RemoteAddr = "10.0.0.10:5555"
		req.Header.Set("Authorization", "Bearer secret-operator-token")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	rec := resolveReq()
	if rec.Code != http.StatusConflict {
		t.Fatalf("resolve during Dispose rollback = %d body=%s, want 409", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Dispose") && !strings.Contains(rec.Body.String(), "busy") && !strings.Contains(rec.Body.String(), "项目正忙") {
		t.Fatalf("resolve busy body should explain Dispose rollback: %s", rec.Body.String())
	}
	got, _ = ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusFailed {
		t.Fatalf("rejected resolve changed status to %s, want failed", got.Status)
	}
	if err := db.QueryRow(`SELECT COUNT(1) FROM project_locks WHERE plan_id = ?`, p.ID).Scan(&locks); err != nil {
		t.Fatal(err)
	}
	if locks != 1 {
		t.Fatalf("Dispose rollback lock count = %d, want 1", locks)
	}

	close(releaseRollback)
	if err := <-disposeDone; err == nil {
		t.Fatal("expected Dispose rollback command failure")
	}
	// Dispose 失败结束后锁已释放，人工闭环恢复正常。
	rec = resolveReq()
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve after Dispose rollback = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	got, _ = ps.Get(context.Background(), p.ID)
	if got.Status != plan.StatusResolved {
		t.Fatalf("status after resolve = %s, want resolved", got.Status)
	}
}
