package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestV6HTTP_SuccessUnconfiguredAndInvalidJSON(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "runbook", "testdata", "release_dir_linux.md"))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unconfigured", func(t *testing.T) {
		var stderr bytes.Buffer
		code := run(func(string) string { return "" }, &stderr)
		if code == 0 {
			t.Fatal("unconfigured must fail")
		}
		if !strings.Contains(stderr.String(), "拒绝假装通过") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("success", func(t *testing.T) {
		srv := newFakeModelServer(t, func(reqBody string) string {
			if strings.Contains(reqBody, `"tools"`) {
				return ""
			}
			if strings.Contains(reqBody, "只读探测结果") {
				return string(raw)
			}
			return validIntentJSON
		})
		defer srv.Close()
		assertRun(t, srv.URL, "sk-secret-v6-key", 0)
	})

	t.Run("invalid json", func(t *testing.T) {
		srv := newFakeModelServer(t, func(string) string { return "not-json" })
		defer srv.Close()
		stderr := assertRun(t, srv.URL, "sk-secret-v6-key", 1)
		if !strings.Contains(stderr, "结构化意图检查失败") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("missing tool call", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"content": validIntentJSON}},
				},
			})
		}))
		defer srv.Close()
		stderr := assertRun(t, srv.URL, "sk-secret-v6-key", 1)
		if !strings.Contains(stderr, "工具调用检查失败") {
			t.Fatalf("stderr = %q", stderr)
		}
	})
}

func newFakeModelServer(t *testing.T, reply func(reqBody string) string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-secret-v6-key" {
			t.Errorf("Authorization = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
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
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": reply(string(body))}},
			},
		})
	}))
}

func assertRun(t *testing.T, baseURL, apiKey string, wantCode int) string {
	t.Helper()
	env := map[string]string{
		"COORDINATOR_MODEL_BASE_URL": baseURL,
		"COORDINATOR_MODEL_API_KEY":  apiKey,
		"COORDINATOR_MODEL_NAME":     "demo-model",
	}
	var stderr bytes.Buffer
	code := run(func(k string) string { return env[k] }, &stderr)
	if code != wantCode {
		t.Fatalf("exit %d, want %d, stderr=%s", code, wantCode, stderr.String())
	}
	if strings.Contains(stderr.String(), apiKey) {
		t.Fatal("stderr leaked API key")
	}
	return stderr.String()
}
