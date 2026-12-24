package agents

import (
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
