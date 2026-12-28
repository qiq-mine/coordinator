package web

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/qiq-mine/coordinator/internal/redact"
)

func prepareSSE(w http.ResponseWriter) (http.Flusher, bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return nil, false
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	return flusher, true
}

func writeSSE(w http.ResponseWriter, flusher http.Flusher, scrubber *redact.Scrubber, event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	text := string(data)
	if scrubber != nil {
		text = scrubber.Scrub(text)
		event = scrubber.Scrub(event)
	}
	if event != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", event)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", text)
	flusher.Flush()
}
