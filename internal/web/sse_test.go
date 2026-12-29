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

func TestWriteSSE_ScrubsJSONEscapedSecretBeforeMarshal(t *testing.T) {
	secret := "s3cr\"et\\line\n<&>value"
	scrubber := redact.NewScrubber()
	scrubber.Register(secret)

	rec := httptest.NewRecorder()
	writeSSE(rec, rec, scrubber, "event", map[string]any{
		"message": "prefix " + secret + " suffix",
		"nested": map[string]any{
			"payload": []any{secret, "visible"},
		},
	})
	body := rec.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("SSE body leaked raw secret: %s", body)
	}
	escaped, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	escapedInterior := string(escaped[1 : len(escaped)-1])
	if strings.Contains(body, escapedInterior) {
		t.Fatalf("SSE body leaked JSON-escaped secret %q: %s", escapedInterior, body)
	}
	var payload struct {
		Data map[string]any `json:"data"`
	}
	// SSE line format: event line + data line.
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], "data: ") {
		t.Fatalf("unexpected SSE framing: %s", body)
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[1], "data: ")), &payload.Data); err != nil {
		t.Fatalf("SSE data is not valid JSON: %v\n%s", err, lines[1])
	}
	msg, _ := payload.Data["message"].(string)
	if msg != "prefix [REDACTED] suffix" {
		t.Fatalf("decoded message = %q, want scrubbed placeholder", msg)
	}
	nested, _ := payload.Data["nested"].(map[string]any)
	arr, _ := nested["payload"].([]any)
	if len(arr) != 2 || arr[0] != "[REDACTED]" || arr[1] != "visible" {
		t.Fatalf("nested payload = %#v, want redacted secret and visible value", nested)
	}
}

func TestWriteSSE_NilScrubberStillAppliesPatternRules(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSSE(rec, rec, nil, "event", map[string]any{
		"bearer": "Bearer abcdefghijklmnop",
		"sk":     "sk-1234567890abcdef",
		"pem":    "-----BEGIN PRIVATE KEY-----\nSECRETKEYDATA\n-----END PRIVATE KEY-----",
	})
	body := rec.Body.String()
	for _, leaked := range []string{"abcdefghijklmnop", "sk-1234567890abcdef", "SECRETKEYDATA"} {
		if strings.Contains(body, leaked) {
			t.Fatalf("SSE with nil scrubber leaked %q: %s", leaked, body)
		}
	}
	if !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("expected pattern redaction marker with nil scrubber: %s", body)
	}
}
