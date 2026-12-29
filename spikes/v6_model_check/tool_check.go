package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const toolCallRounds = 10

const toolSysPrompt = "你是 coordinator 只读助手。需要查看清单时必须调用工具 read_inventory，不要编造机器列表。"
const toolUserPrompt = "请调用 read_inventory 读取当前部署清单，然后用一句话说明你拿到了工具结果。"

// CheckToolCallStability 连续 rounds 次要求模型触发 OpenAI 兼容 tool_calls。
func CheckToolCallStability(ctx context.Context, cfg ModelConfig, rounds int) error {
	if rounds <= 0 {
		rounds = toolCallRounds
	}
	for i := 1; i <= rounds; i++ {
		if err := probeToolCall(ctx, cfg); err != nil {
			return fmt.Errorf("tool-call round %d: %w", i, err)
		}
	}
	return nil
}

func probeToolCall(ctx context.Context, cfg ModelConfig) error {
	reqBody := map[string]any{
		"model": cfg.Name,
		"messages": []map[string]string{
			{"role": "system", "content": toolSysPrompt},
			{"role": "user", "content": toolUserPrompt},
		},
		"temperature": 0.1,
		"tools": []map[string]any{
			{
				"type": "function",
				"function": map[string]any{
					"name":        "read_inventory",
					"description": "读取当前部署清单快照（只读）",
					"parameters": map[string]any{
						"type":       "object",
						"properties": map[string]any{},
					},
				},
			},
		},
		"tool_choice": "auto",
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Thinking)) {
	case "disabled", "enabled":
		reqBody["thinking"] = map[string]string{"type": strings.ToLower(strings.TrimSpace(cfg.Thinking))}
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("model HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil || len(parsed.Choices) == 0 {
		return fmt.Errorf("invalid tool-call response")
	}
	for _, call := range parsed.Choices[0].Message.ToolCalls {
		if call.Function.Name == "read_inventory" {
			return nil
		}
	}
	return fmt.Errorf("model did not call read_inventory")
}
