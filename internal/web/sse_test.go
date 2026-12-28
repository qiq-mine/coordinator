package web

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiq-mine/coordinator/internal/redact"
)

func TestWriteSSE_ScrubsRegisteredSecretsAndPatterns(t *testing.T) {
	scrubber := redact.NewScrubber()
	scrubber.Register("super-secret-token-value")

	rec := httptest.NewRecorder()
	flusher, ok := any(rec).(interface{ Flush() })
	if !ok {
		t.Fatal("test recorder must support Flush")
	}
	writeSSE(rec, flusher, scrubber, "event-super-secret-token-value", map[string]any{
		"message": "token=super-secret-token-value",
		"auth":    "Bearer abcdefghijklmnop",
		"model":   "sk-1234567890abcdef",
	})
	body := rec.Body.String()
	for _, leaked := range []string{"super-secret-token-value", "abcdefghijklmnop", "sk-1234567890abcdef"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("SSE body leaked %q:\n%s", leaked, body)
		}
	}
	if !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("expected redaction marker in SSE body:\n%s", body)
	}
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "event: ") || !strings.HasPrefix(lines[1], "data: ") {
		t.Fatalf("unexpected SSE framing:\n%s", body)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &payload); err != nil {
		t.Fatalf("scrubbed SSE data must remain valid JSON: %v\n%s", err, lines[1])
	}
	if payload["message"] != "token=[REDACTED]" {
		t.Fatalf("unexpected scrubbed payload: %+v", payload)
	}
}
