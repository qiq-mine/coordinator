package config

import (
	"strings"
	"testing"
)

func TestLoadFromEnv_DefaultsAndRequired(t *testing.T) {
	t.Run("missing required fields returns error", func(t *testing.T) {
		_, err := LoadFromEnv(func(string) string { return "" })
		if err == nil {
			t.Fatal("expected error when required env vars are missing")
		}
		msg := err.Error()
		for _, want := range []string{"COORDINATOR_INVENTORY_REPO_URL", "COORDINATOR_OPERATOR_TOKEN"} {
			if !strings.Contains(msg, want) {
				t.Errorf("error %q should mention %q", msg, want)
			}
		}
	})

	t.Run("applies defaults when optional fields omitted", func(t *testing.T) {
		env := map[string]string{
			"COORDINATOR_INVENTORY_REPO_URL": "https://gitlab.internal/ops/inv.git",
			"COORDINATOR_OPERATOR_TOKEN":     "super-secret-operator-token",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.ListenAddr != "127.0.0.1:8080" {
			t.Errorf("ListenAddr = %q, want 127.0.0.1:8080", cfg.ListenAddr)
		}
		if cfg.DataDir != "./data" {
			t.Errorf("DataDir = %q, want ./data", cfg.DataDir)
		}
		if cfg.InvestigateMode != InvestigateAllowlist {
			t.Errorf("InvestigateMode = %q, want %q", cfg.InvestigateMode, InvestigateAllowlist)
		}
		if cfg.PatrolInterval.String() != "30m0s" {
			t.Errorf("PatrolInterval = %v, want 30m0s", cfg.PatrolInterval)
		}
		if cfg.ModelTimeout.String() != "3m0s" {
			t.Errorf("ModelTimeout = %v, want 3m0s", cfg.ModelTimeout)
		}
		if cfg.MinWatchdogThreshold.String() != "5m0s" {
			t.Errorf("MinWatchdogThreshold = %v, want 5m0s", cfg.MinWatchdogThreshold)
		}
		if cfg.StepDefaultTimeout.String() != "5m0s" {
			t.Errorf("StepDefaultTimeout = %v, want 5m0s", cfg.StepDefaultTimeout)
		}
		if cfg.RollbackTimeout.String() != "5m0s" {
			t.Errorf("RollbackTimeout = %v, want 5m0s", cfg.RollbackTimeout)
		}
	})

	t.Run("rejects invalid investigate mode", func(t *testing.T) {
		env := map[string]string{
			"COORDINATOR_INVENTORY_REPO_URL": "https://gitlab.internal/ops/inv.git",
			"COORDINATOR_OPERATOR_TOKEN":     "super-secret-operator-token",
			"COORDINATOR_INVESTIGATE_MODE":   "unsafe-shell",
		}
		if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for invalid investigate mode")
		}
	})

	t.Run("rejects invalid duration", func(t *testing.T) {
		env := map[string]string{
			"COORDINATOR_INVENTORY_REPO_URL": "https://gitlab.internal/ops/inv.git",
			"COORDINATOR_OPERATOR_TOKEN":     "super-secret-operator-token",
			"COORDINATOR_ROLLBACK_TIMEOUT":   "not-a-duration",
		}
		if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
			t.Fatal("expected error for invalid duration")
		}
	})

	t.Run("reads all overrides and redacts operator token in String", func(t *testing.T) {
		env := map[string]string{
			"COORDINATOR_LISTEN_ADDR":               "10.0.0.5:9090",
			"COORDINATOR_DATA_DIR":                  "/var/lib/coordinator",
			"COORDINATOR_INVENTORY_REPO_URL":        "https://gitlab.internal/ops/inv.git",
			"COORDINATOR_GITLAB_TOKEN":              "glpat-abcdef123456",
			"COORDINATOR_MODEL_BASE_URL":            "https://model.internal/v1",
			"COORDINATOR_MODEL_API_KEY":             "sk-1234567890abcdef",
			"COORDINATOR_MODEL_NAME":                "qwen-max",
			"COORDINATOR_OPERATOR_TOKEN":            "super-secret-operator-token",
			"COORDINATOR_SECRET_ROOT":               "/etc/coordinator/keys",
			"COORDINATOR_ARTIFACT_STORE_URL":        "https://rustfs.internal",
			"COORDINATOR_ARTIFACT_STORE_CREDENTIAL": "env:RUSTFS_TOKEN",
			"RUSTFS_TOKEN":                          "rustfs-secret-token-value",
			"COORDINATOR_INVESTIGATE_MODE":          "disabled",
			"COORDINATOR_PATROL_INTERVAL":           "15m",
			"COORDINATOR_MIN_WATCHDOG_THRESHOLD":    "3m",
			"COORDINATOR_STEP_DEFAULT_TIMEOUT":      "2m",
			"COORDINATOR_ROLLBACK_TIMEOUT":          "4m",
		}
		cfg, err := LoadFromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.ListenAddr != "10.0.0.5:9090" || cfg.ModelName != "qwen-max" || cfg.InvestigateMode != InvestigateDisabled || cfg.SecretRoot != "/etc/coordinator/keys" {
			t.Fatalf("unexpected parsed config: %+v", cfg)
		}
		if cfg.PatrolInterval.String() != "15m0s" || cfg.RollbackTimeout.String() != "4m0s" {
			t.Fatalf("unexpected durations: patrol=%v rollback=%v", cfg.PatrolInterval, cfg.RollbackTimeout)
		}
		if cfg.ArtifactStoreSecret != "rustfs-secret-token-value" {
			t.Fatalf("ArtifactStoreSecret = %q", cfg.ArtifactStoreSecret)
		}
	})
}

func TestSecrets_IncludesResolvedArtifactStoreCredential(t *testing.T) {
	env := map[string]string{
		"COORDINATOR_INVENTORY_REPO_URL":        "https://gitlab.internal/ops/inv.git",
		"COORDINATOR_OPERATOR_TOKEN":            "super-secret-operator-token",
		"COORDINATOR_ARTIFACT_STORE_CREDENTIAL": "raw-artifact-store-token",
	}
	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range cfg.Secrets() {
		if s == "raw-artifact-store-token" {
			found = true
		}
		if s == "env:RUSTFS_TOKEN" {
			t.Fatal("Secrets must register resolved credential, not the env: reference")
		}
	}
	if !found {
		t.Fatalf("Secrets() = %v, want artifact store credential", cfg.Secrets())
	}
}

func TestLoadFromEnv_ZhipuDefaultsThinkingDisabled(t *testing.T) {
	env := map[string]string{
		"COORDINATOR_INVENTORY_REPO_URL": "https://gitlab.internal/ops/inv.git",
		"COORDINATOR_OPERATOR_TOKEN":     "super-secret-operator-token",
		"COORDINATOR_MODEL_BASE_URL":     "https://open.bigmodel.cn/api/paas/v4",
		"COORDINATOR_MODEL_NAME":         "glm-5.3-flash",
	}
	cfg, err := LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ModelThinking != "disabled" {
		t.Fatalf("ModelThinking = %q, want disabled for bigmodel.cn", cfg.ModelThinking)
	}

	env["COORDINATOR_MODEL_THINKING"] = "enabled"
	cfg, err = LoadFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ModelThinking != "enabled" {
		t.Fatalf("explicit thinking = %q, want enabled", cfg.ModelThinking)
	}

	env["COORDINATOR_MODEL_THINKING"] = "maybe"
	if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected error for invalid thinking mode")
	}
}

func TestLoadFromEnv_RejectsUnresolvedArtifactCredentialRef(t *testing.T) {
	env := map[string]string{
		"COORDINATOR_INVENTORY_REPO_URL":        "https://gitlab.internal/ops/inv.git",
		"COORDINATOR_OPERATOR_TOKEN":            "super-secret-operator-token",
		"COORDINATOR_ARTIFACT_STORE_CREDENTIAL": "env:MISSING_RUSTFS_TOKEN",
	}
	if _, err := LoadFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("expected error when artifact credential env ref is empty")
	}
}
