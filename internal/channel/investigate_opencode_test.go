package channel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/redact"
)

func TestOpencodeInvestigator_RequiresReadOnlyAccount(t *testing.T) {
	srv := inventory.Server{
		Name:   "gz-int-1",
		OS:     "linux",
		Access: inventory.AccessSpec{Type: "opencode", URL: "http://127.0.0.1:4096", Credential: "env:OC"},
	}
	if _, err := NewOpencodeInvestigator(srv, "pw", nil, redact.NewScrubber()); !errors.Is(err, ErrReadOnlyAccountRequired) {
		t.Fatalf("expected ErrReadOnlyAccountRequired when readOnlyAccount=false, got %v", err)
	}
}

func TestOpencodeInvestigator_AutoDeniesPermission_CleansSession_ScrubsReport(t *testing.T) {
	var mu sync.Mutex
	var deniedIDs []string
	var deletedIDs []string
	var receivedDenyBody string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"sess-ro-1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-ro-1/prompt":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"msg-user","type":"user"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-ro-1/permission":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "perm-1", "sessionID": "sess-ro-1", "action": "edit", "resources": []string{"/etc/passwd"}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-ro-1/message":
			longText := strings.Repeat("log line ok\n", 150) + "leaked=sk-1234567890abcdef"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"type": "assistant", "text": longText, "time": map[string]any{"completed": 1}},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-ro-1/permission/perm-1/reply":
			var body struct {
				Decision string `json:"decision"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			deniedIDs = append(deniedIDs, "perm-1")
			receivedDenyBody = body.Decision
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/session/sess-ro-1":
			mu.Lock()
			deletedIDs = append(deletedIDs, "sess-ro-1")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	srv := inventory.Server{
		Name: "gz-int-1",
		OS:   "linux",
		Access: inventory.AccessSpec{
			Type:            "opencode",
			URL:             ts.URL,
			Credential:      "env:OC",
			ReadOnlyAccount: true,
		},
	}

	inv, err := NewOpencodeInvestigator(srv, "secret-oc-pw", ts.Client(), redact.NewScrubber())
	if err != nil {
		t.Fatalf("NewOpencodeInvestigator: %v", err)
	}

	rep, err := inv.Investigate(context.Background(), "查看 portal 为何 502")
	if err != nil {
		t.Fatalf("Investigate: %v", err)
	}
	if rep.Mode != "opencode" {
		t.Fatalf("mode = %q, want opencode", rep.Mode)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deniedIDs) != 1 || deniedIDs[0] != "perm-1" || receivedDenyBody != "reject" {
		t.Fatalf("expected auto-deny of perm-1 with decision=reject, got ids=%v body=%q", deniedIDs, receivedDenyBody)
	}
	if len(deletedIDs) != 1 || deletedIDs[0] != "sess-ro-1" {
		t.Fatalf("expected session cleanup DELETE /api/session/sess-ro-1, got %v", deletedIDs)
	}

	if strings.Contains(rep.Summary, "sk-1234567890abcdef") {
		t.Fatalf("expected secret scrubbed from summary")
	}
	if !strings.Contains(rep.Summary, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in summary, got tail: %q", rep.Summary[max(0, len(rep.Summary)-80):])
	}
	if lines := strings.Count(rep.Summary, "\n") + 1; lines > maxInvestigateReportLines {
		t.Fatalf("expected summary truncated to <= %d lines, got %d", maxInvestigateReportLines, lines)
	}
	if len(rep.Evidence) < 2 || !strings.Contains(rep.Evidence[0], "auto-denied permission id=perm-1") {
		t.Fatalf("expected auto-denied permission recorded in evidence, got %+v", rep.Evidence)
	}
}

func TestRegistry_InvestigatorSelection(t *testing.T) {
	scrubber := redact.NewScrubber()
	creds := NewCredentialResolver(scrubber)
	t.Setenv("OC_PW", "pw-123456")

	roSrv := inventory.Server{
		Name: "gz-ro",
		OS:   "linux",
		Access: inventory.AccessSpec{
			Type:            "opencode",
			URL:             "http://127.0.0.1:4096",
			Credential:      "env:OC_PW",
			ReadOnlyAccount: true,
		},
	}
	noROSrv := inventory.Server{
		Name: "gz-norotag",
		OS:   "linux",
		Access: inventory.AccessSpec{
			Type:            "opencode",
			URL:             "http://127.0.0.1:4096",
			Credential:      "env:OC_PW",
			ReadOnlyAccount: false,
		},
	}

	// allowlist 模式始终返回 AllowlistInvestigator
	regAllow := NewRegistry(creds, nil, scrubber, "allowlist")
	got, err := regAllow.InvestigatorForServer(roSrv)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*AllowlistInvestigator); !ok {
		t.Fatalf("allowlist mode should return AllowlistInvestigator, got %T", got)
	}

	// opencode 模式 + readOnlyAccount=true -> OpencodeInvestigator
	regOC := NewRegistry(creds, nil, scrubber, "opencode")
	got, err = regOC.InvestigatorForServer(roSrv)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.(*OpencodeInvestigator); !ok {
		t.Fatalf("opencode mode with readOnlyAccount=true should return OpencodeInvestigator, got %T", got)
	}

	// opencode 模式 + readOnlyAccount=false -> 拒绝启用，禁止静默回落
	got, err = regOC.InvestigatorForServer(noROSrv)
	if err == nil {
		t.Fatalf("opencode mode without readOnlyAccount must refuse, got %T", got)
	}
	if !errors.Is(err, ErrReadOnlyAccountRequired) {
		t.Fatalf("expected ErrReadOnlyAccountRequired, got %v", err)
	}
}

func TestOpencodeInvestigator_AutoDeniesSubsequentEventStreamPermissions(t *testing.T) {
	var mu sync.Mutex
	var deniedIDs []string
	deniedCh := make(chan string, 2)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"sess-stream-1"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/event":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"type\":\"permission.asked\",\"data\":{\"id\":\"perm-stream-1\",\"sessionID\":\"sess-stream-1\",\"action\":\"bash\",\"resources\":[\"rm -rf /\"]}}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-stream-1/prompt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"id":"msg-user","type":"user"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-stream-1/permission":
			_, _ = w.Write([]byte(`{"data":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/session/sess-stream-1/message":
			select {
			case <-deniedCh:
			case <-time.After(2 * time.Second):
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"type":"assistant","text":"done","time":{"completed":1}}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/session/sess-stream-1/permission/perm-stream-1/reply":
			mu.Lock()
			deniedIDs = append(deniedIDs, "perm-stream-1")
			mu.Unlock()
			select {
			case deniedCh <- "perm-stream-1":
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/session/sess-stream-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	srv := inventory.Server{
		Name: "gz-int-1",
		OS:   "linux",
		Access: inventory.AccessSpec{
			Type:            "opencode",
			URL:             ts.URL,
			Credential:      "env:OC",
			ReadOnlyAccount: true,
		},
	}

	inv, err := NewOpencodeInvestigator(srv, "secret-oc-pw", ts.Client(), redact.NewScrubber())
	if err != nil {
		t.Fatalf("NewOpencodeInvestigator: %v", err)
	}

	rep, err := inv.Investigate(context.Background(), "排查 502")
	if err != nil {
		t.Fatalf("Investigate: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deniedIDs) != 1 || deniedIDs[0] != "perm-stream-1" {
		t.Fatalf("expected subsequent SSE permission perm-stream-1 to be denied, got %v", deniedIDs)
	}
	found := false
	for _, ev := range rep.Evidence {
		if strings.Contains(ev, "auto-denied permission id=perm-stream-1") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected denied SSE permission recorded in evidence, got %+v", rep.Evidence)
	}
}
