package web

import (
	"bytes"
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
	if scrubber == nil {
		// 即使未配置全局 scrubber，也必须执行 Bearer/PEM/sk-/glpat- 等模式规则。
		scrubber = redact.NewScrubber()
	}
	payload, err := scrubJSONPayload(payload, scrubber)
	if err != nil {
		return
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	// 字段值已在 marshal 前脱敏，避免密钥中的引号/反斜杠/换行/<>& 被 JSON 转义后漏过匹配。
	// 再对最终文本做一次模式规则兜底，覆盖事件名或对象键等非值位置。
	text := scrubber.Scrub(string(data))
	event = scrubber.Scrub(event)
	if event != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", event)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", text)
	flusher.Flush()
}

func scrubJSONPayload(payload any, scrubber *redact.Scrubber) (any, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return scrubJSONValue(v, scrubber), nil
}

func scrubJSONValue(v any, scrubber *redact.Scrubber) any {
	switch x := v.(type) {
	case string:
		return scrubber.Scrub(x)
	case []any:
		for i := range x {
			x[i] = scrubJSONValue(x[i], scrubber)
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = scrubJSONValue(val, scrubber)
		}
		return x
	default:
		return v
	}
}
