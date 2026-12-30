package main

import (
	"fmt"
	"strings"
)

// ModelConfig 保存 V6 实测所需的模型接口配置。APIKey 不得写入日志。
type ModelConfig struct {
	BaseURL  string
	APIKey   string
	Name     string
	Thinking string
}

// LoadModelConfig 从 getenv 读取 COORDINATOR_MODEL_BASE_URL / COORDINATOR_MODEL_API_KEY / COORDINATOR_MODEL_NAME。
// 任一未配置时返回明确错误，调用方不得把缺失配置当成通过。
func LoadModelConfig(getenv func(string) string) (ModelConfig, error) {
	if getenv == nil {
		return ModelConfig{}, fmt.Errorf("getenv is nil")
	}
	cfg := ModelConfig{
		BaseURL:  strings.TrimSpace(getenv("COORDINATOR_MODEL_BASE_URL")),
		APIKey:   strings.TrimSpace(getenv("COORDINATOR_MODEL_API_KEY")),
		Name:     strings.TrimSpace(getenv("COORDINATOR_MODEL_NAME")),
		Thinking: strings.ToLower(strings.TrimSpace(getenv("COORDINATOR_MODEL_THINKING"))),
	}
	if cfg.Thinking == "" && strings.Contains(strings.ToLower(cfg.BaseURL), "bigmodel.cn") {
		cfg.Thinking = "disabled"
	}
	var missing []string
	if cfg.BaseURL == "" {
		missing = append(missing, "COORDINATOR_MODEL_BASE_URL")
	}
	if cfg.APIKey == "" {
		missing = append(missing, "COORDINATOR_MODEL_API_KEY")
	}
	if cfg.Name == "" {
		missing = append(missing, "COORDINATOR_MODEL_NAME")
	}
	if len(missing) > 0 {
		return ModelConfig{}, fmt.Errorf("V6 未配置模型接口，拒绝假装通过：缺少 %s", strings.Join(missing, ", "))
	}
	return cfg, nil
}

// PublicSummary 返回可写入日志的配置摘要，不含 API key。
func (c ModelConfig) PublicSummary() string {
	return fmt.Sprintf("baseURL=%s model=%s apiKey=set", c.BaseURL, c.Name)
}
