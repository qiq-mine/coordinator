package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/redact"
)

const defaultModelTimeout = 3 * time.Minute

// ErrModelNotConfigured 表示未配置模型接口环境变量，系统将以离线安全模式降级。
var ErrModelNotConfigured = errors.New("model endpoint not configured")

// ChatModel 抽象 OpenAI 兼容 Chat Completions 接口，便于测试与对接 ADK/openaimodel。
type ChatModel interface {
	Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error)
}

// StreamingChatModel 在 Complete 之外提供 SSE 增量输出。
type StreamingChatModel interface {
	ChatModel
	Stream(ctx context.Context, systemPrompt, userPrompt string, onDelta func(string) error) (string, error)
}

// OpenAICompatModel 实现 OpenAI Chat Completions 协议调用。
type OpenAICompatModel struct {
	BaseURL  string
	APIKey   string
	Model    string
	Thinking string // disabled | enabled；空值表示不向接口发送 thinking 字段
	Timeout  time.Duration
	Client   *http.Client
	Scrubber *redact.Scrubber
}

func (m *OpenAICompatModel) Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if strings.TrimSpace(m.BaseURL) == "" || strings.TrimSpace(m.Model) == "" {
		return "", ErrModelNotConfigured
	}
	client := m.httpClient()
	scrubber := m.scrubber()

	raw, err := json.Marshal(m.requestBody(systemPrompt, userPrompt, false))
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(m.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if m.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("model request failed: %s", scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("model HTTP %d: %s", resp.StatusCode, scrubber.Scrub(string(body)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", fmt.Errorf("invalid model response: %s", scrubber.Scrub(string(body)))
	}
	return parsed.Choices[0].Message.Content, nil
}

// Stream 以 OpenAI 兼容 SSE 调用 Chat Completions，按 delta 回调增量文本并返回完整拼接结果。
// 部分国内模型（如智谱 GLM）会把思考过程放在 reasoning_content，content 可能为空；此时回退到非流式 Complete。
func (m *OpenAICompatModel) Stream(ctx context.Context, systemPrompt, userPrompt string, onDelta func(string) error) (string, error) {
	if strings.TrimSpace(m.BaseURL) == "" || strings.TrimSpace(m.Model) == "" {
		return "", ErrModelNotConfigured
	}
	client := m.httpClient()
	scrubber := m.scrubber()

	raw, err := json.Marshal(m.requestBody(systemPrompt, userPrompt, true))
	if err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(m.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if m.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("model stream request failed: %s", scrubber.Scrub(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return "", fmt.Errorf("model HTTP %d: %s", resp.StatusCode, scrubber.Scrub(string(body)))
	}

	var full strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return full.String(), fmt.Errorf("invalid model stream chunk: %s", scrubber.Scrub(payload))
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta.Content
		if delta == "" {
			continue
		}
		full.WriteString(delta)
		if onDelta != nil {
			if err := onDelta(delta); err != nil {
				return full.String(), err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return full.String(), fmt.Errorf("read model stream: %s", scrubber.Scrub(err.Error()))
	}
	if strings.TrimSpace(full.String()) == "" {
		log.Printf("model stream returned empty content; falling back to non-stream Complete")
		content, err := m.Complete(ctx, systemPrompt, userPrompt)
		if err != nil {
			return "", err
		}
		if onDelta != nil && content != "" {
			if err := onDelta(content); err != nil {
				return content, err
			}
		}
		return content, nil
	}
	return full.String(), nil
}

func (m *OpenAICompatModel) requestBody(systemPrompt, userPrompt string, stream bool) map[string]any {
	body := map[string]any{
		"model": m.Model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.1,
	}
	if stream {
		body["stream"] = true
	}
	switch strings.ToLower(strings.TrimSpace(m.Thinking)) {
	case "disabled", "enabled":
		body["thinking"] = map[string]string{"type": strings.ToLower(strings.TrimSpace(m.Thinking))}
	}
	return body
}

func (m *OpenAICompatModel) httpClient() *http.Client {
	if m.Client != nil {
		return m.Client
	}
	timeout := m.Timeout
	if timeout <= 0 {
		timeout = defaultModelTimeout
	}
	return &http.Client{Timeout: timeout}
}

func (m *OpenAICompatModel) scrubber() *redact.Scrubber {
	if m.Scrubber != nil {
		return m.Scrubber
	}
	return redact.NewScrubber()
}
