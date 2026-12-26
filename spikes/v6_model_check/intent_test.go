package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validIntentJSON = `{"action":"plan","project":"portal","version":"v1.2.3","intent":{"title":"发布 portal","project":"portal","ref":"v1.2.3","version":"v1.2.3","waves":[{"name":"灰度","servers":["gz-prod-1"],"criteria":"ok"}],"failurePlan":{"stopAt":"当前波次","rollbackTo":"上一版"},"risks":["无"],"uncertainties":["无"],"impact":{"estimatedDuration":60000000000,"downtime":false,"downtimeNote":"无"}}}`

type stubModel struct {
	replies []string
	err     error
	calls   int
}

func (s *stubModel) Complete(context.Context, string, string) (string, error) {
	s.calls++
	if s.err != nil {
		return "", s.err
	}
	if len(s.replies) == 0 {
		return validIntentJSON, nil
	}
	idx := s.calls - 1
	if idx >= len(s.replies) {
		idx = len(s.replies) - 1
	}
	return s.replies[idx], nil
}

func TestParseStructuredIntent_ValidAndInvalid(t *testing.T) {
	if _, err := ParseStructuredIntent(validIntentJSON); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseStructuredIntent("not json"); err == nil {
		t.Fatal("expected invalid JSON to fail")
	}
	if _, err := ParseStructuredIntent(`{"action":"chat","project":"portal"}`); err == nil {
		t.Fatal("expected non-plan action to fail")
	}
}

func TestCheckIntentStability_TenSuccesses(t *testing.T) {
	m := &stubModel{}
	if err := CheckIntentStability(context.Background(), m, 10); err != nil {
		t.Fatal(err)
	}
	if m.calls != 10 {
		t.Fatalf("calls = %d, want 10", m.calls)
	}
}

func TestCheckIntentStability_FailsOnBadRound(t *testing.T) {
	m := &stubModel{replies: []string{validIntentJSON, validIntentJSON, "oops"}}
	err := CheckIntentStability(context.Background(), m, 10)
	if err == nil {
		t.Fatal("expected failure on unparsable round")
	}
	if !strings.Contains(err.Error(), "intent round 3") {
		t.Fatalf("error %q should name round 3", err.Error())
	}
}

func TestCheckIntentStability_PropagatesModelError(t *testing.T) {
	m := &stubModel{err: errors.New("timeout")}
	if err := CheckIntentStability(context.Background(), m, 10); err == nil {
		t.Fatal("expected model error")
	}
}

func TestRun_TenIntentsThenRunbookDraft(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "runbook", "testdata", "release_dir_linux.md"))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "sk-should-not-appear") {
			t.Error("request body leaked API key")
		}
		if strings.Contains(string(body), `"tools"`) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{
						"content": "",
						"tool_calls": []map[string]any{
							{"id": "call-1", "type": "function", "function": map[string]string{"name": "read_inventory", "arguments": "{}"}},
						},
					}},
				},
			})
			return
		}
		content := validIntentJSON
		if strings.Contains(string(body), "只读探测结果") {
			content = string(raw)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": content}},
			},
		})
	}))
	defer srv.Close()

	env := map[string]string{
		"COORDINATOR_MODEL_BASE_URL": srv.URL,
		"COORDINATOR_MODEL_API_KEY":  "sk-should-not-appear",
		"COORDINATOR_MODEL_NAME":     "demo-model",
	}
	var stderr bytes.Buffer
	code := run(func(k string) string { return env[k] }, &stderr)
	if code != 0 {
		t.Fatalf("expected success exit 0, got %d stderr=%s", code, stderr.String())
	}
	if calls != 21 {
		t.Fatalf("model calls = %d, want 21 (10 tool calls + 10 intents + 1 runbook)", calls)
	}
	if strings.Contains(stderr.String(), "sk-should-not-appear") {
		t.Fatal("stderr leaked API key")
	}
}
