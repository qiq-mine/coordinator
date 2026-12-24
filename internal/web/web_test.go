package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/redact"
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

	// 带口令 plan -> 200 并返回 prompt
	req = httptest.NewRequest(http.MethodPost, "/api/suggestions/"+id+"/plan", bytes.NewReader([]byte(`{}`)))
	req.RemoteAddr = "10.0.0.21:1111"
	req.Header.Set("Authorization", "Bearer secret-operator-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan suggestion = %d body=%s", rec.Code, rec.Body.String())
	}
	var planned struct {
		Suggestion suggest.Suggestion `json:"suggestion"`
		Prompt     string             `json:"prompt"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &planned); err != nil {
		t.Fatal(err)
	}
	if planned.Suggestion.Status != suggest.StatusPlanned || planned.Prompt == "" {
		t.Fatalf("unexpected planned response: %+v", planned)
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
