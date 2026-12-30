package agents

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAICompatModel_StreamParsesSSEDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"stream":true`) {
			t.Errorf("expected stream=true, body=%s", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{"你", "好", "，世界"}
		for _, c := range chunks {
			payload, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{
					{"delta": map[string]string{"content": c}},
				},
			})
			_, _ = w.Write([]byte("data: " + string(payload) + "\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	m := &OpenAICompatModel{BaseURL: srv.URL, APIKey: "sk-stream-test", Model: "demo"}
	var deltas []string
	full, err := m.Stream(context.Background(), "sys", "hi", func(d string) error {
		deltas = append(deltas, d)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if full != "你好，世界" {
		t.Fatalf("full = %q", full)
	}
	if len(deltas) != 3 || deltas[0] != "你" || deltas[2] != "，世界" {
		t.Fatalf("deltas = %#v", deltas)
	}
}

func TestOpenAICompatModel_StreamUnconfigured(t *testing.T) {
	m := &OpenAICompatModel{}
	if _, err := m.Stream(context.Background(), "s", "u", nil); err != ErrModelNotConfigured {
		t.Fatalf("err = %v", err)
	}
}

func TestOpenAICompatModel_SendsThinkingAndFallsBackWhenStreamHasNoContent(t *testing.T) {
	var sawThinking bool
	var completeCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"thinking":{"type":"disabled"}`) {
			sawThinking = true
		}
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		completeCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]string{"content": "fallback-ok"}},
			},
		})
	}))
	defer srv.Close()

	m := &OpenAICompatModel{BaseURL: srv.URL, APIKey: "sk-stream-test", Model: "glm-5.3-flash", Thinking: "disabled"}
	full, err := m.Stream(context.Background(), "sys", "hi", nil)
	if err != nil {
		t.Fatal(err)
	}
	if full != "fallback-ok" {
		t.Fatalf("full = %q, want fallback-ok", full)
	}
	if !sawThinking {
		t.Fatal("expected thinking disabled in request body")
	}
	if completeCalls != 1 {
		t.Fatalf("completeCalls = %d, want 1", completeCalls)
	}
}
