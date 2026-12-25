package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/redact"
)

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
	Client   *http.Client
	Scrubber *redact.Scrubber
}

func (m *OpenAICompatModel) Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if strings.TrimSpace(m.BaseURL) == "" || strings.TrimSpace(m.Model) == "" {
		return "", ErrModelNotConfigured
	}
	client := m.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	scrubber := m.Scrubber
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}

	reqBody := map[string]any{
		"model": m.Model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.1,
	}
	raw, err := json.Marshal(reqBody)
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
func (m *OpenAICompatModel) Stream(ctx context.Context, systemPrompt, userPrompt string, onDelta func(string) error) (string, error) {
	if strings.TrimSpace(m.BaseURL) == "" || strings.TrimSpace(m.Model) == "" {
		return "", ErrModelNotConfigured
	}
	client := m.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	scrubber := m.Scrubber
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}

	reqBody := map[string]any{
		"model": m.Model,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
		"temperature": 0.1,
		"stream":      true,
	}
	raw, err := json.Marshal(reqBody)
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
	return full.String(), nil
}
