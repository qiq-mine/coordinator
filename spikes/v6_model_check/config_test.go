package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestLoadModelConfig_RequiresAllVars(t *testing.T) {
	_, err := LoadModelConfig(func(string) string { return "" })
	if err == nil {
		t.Fatal("expected error when model env vars are missing")
	}
	msg := err.Error()
	for _, want := range []string{"COORDINATOR_MODEL_BASE_URL", "COORDINATOR_MODEL_API_KEY", "COORDINATOR_MODEL_NAME", "拒绝假装通过"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q should mention %q", msg, want)
		}
	}
}

func TestLoadModelConfig_ReadsTrimmedValues(t *testing.T) {
	env := map[string]string{
		"COORDINATOR_MODEL_BASE_URL": " https://model.example/v1 ",
		"COORDINATOR_MODEL_API_KEY":  " sk-test-secret-key ",
		"COORDINATOR_MODEL_NAME":     " demo-model ",
	}
	cfg, err := LoadModelConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BaseURL != "https://model.example/v1" || cfg.Name != "demo-model" || cfg.APIKey != "sk-test-secret-key" {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if cfg.Thinking != "" {
		t.Fatalf("Thinking = %q, want empty for generic endpoint", cfg.Thinking)
	}
	if strings.Contains(cfg.PublicSummary(), cfg.APIKey) {
		t.Fatal("PublicSummary must not include API key")
	}
}

func TestLoadModelConfig_ZhipuDefaultsThinkingDisabled(t *testing.T) {
	env := map[string]string{
		"COORDINATOR_MODEL_BASE_URL": "https://open.bigmodel.cn/api/paas/v4",
		"COORDINATOR_MODEL_API_KEY":  "sk-test-secret-key",
		"COORDINATOR_MODEL_NAME":     "glm-5.3-flash",
	}
	cfg, err := LoadModelConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Thinking != "disabled" {
		t.Fatalf("Thinking = %q, want disabled", cfg.Thinking)
	}
}

func TestRun_UnconfiguredExitsNonZeroWithoutLeaking(t *testing.T) {
	var stderr bytes.Buffer
	code := run(func(string) string { return "" }, &stderr)
	if code == 0 {
		t.Fatal("unconfigured V6 check must not exit 0")
	}
	if !strings.Contains(stderr.String(), "COORDINATOR_MODEL_BASE_URL") {
		t.Fatalf("stderr should name missing vars, got %q", stderr.String())
	}
}

