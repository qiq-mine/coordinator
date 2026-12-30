package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	InvestigateAllowlist = "allowlist"
	InvestigateOpencode  = "opencode"
	InvestigateDisabled  = "disabled"
)

// Config 保存协调端全部运行配置。敏感字段在启动时必须注册进 redact.Scrubber。
type Config struct {
	ListenAddr              string
	DataDir                 string
	InventoryRepoURL        string
	GitLabToken             string
	ModelBaseURL            string
	ModelAPIKey             string
	ModelName               string
	ModelThinking           string
	ModelTimeout            time.Duration
	OperatorToken           string
	SecretRoot              string
	ArtifactStoreURL        string
	ArtifactStoreCredential string
	ArtifactStoreSecret     string // 解析后的产物存储凭据，仅用于鉴权与脱敏注册
	InvestigateMode         string
	PatrolInterval          time.Duration
	MinWatchdogThreshold    time.Duration
	StepDefaultTimeout      time.Duration
	RollbackTimeout         time.Duration
}

// LoadFromEnv 从 getenv 函数加载配置并校验必填项与默认值。
func LoadFromEnv(getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}

	get := func(key, def string) string {
		v := strings.TrimSpace(getenv(key))
		if v == "" {
			return def
		}
		return v
	}

	cfg := Config{
		ListenAddr:              get("COORDINATOR_LISTEN_ADDR", "127.0.0.1:8080"),
		DataDir:                 get("COORDINATOR_DATA_DIR", "./data"),
		InventoryRepoURL:        strings.TrimSpace(getenv("COORDINATOR_INVENTORY_REPO_URL")),
		GitLabToken:             strings.TrimSpace(getenv("COORDINATOR_GITLAB_TOKEN")),
		ModelBaseURL:            strings.TrimSpace(getenv("COORDINATOR_MODEL_BASE_URL")),
		ModelAPIKey:             strings.TrimSpace(getenv("COORDINATOR_MODEL_API_KEY")),
		ModelName:               strings.TrimSpace(getenv("COORDINATOR_MODEL_NAME")),
		ModelThinking:           strings.ToLower(strings.TrimSpace(getenv("COORDINATOR_MODEL_THINKING"))),
		OperatorToken:           strings.TrimSpace(getenv("COORDINATOR_OPERATOR_TOKEN")),
		SecretRoot:              strings.TrimSpace(getenv("COORDINATOR_SECRET_ROOT")),
		ArtifactStoreURL:        strings.TrimSpace(getenv("COORDINATOR_ARTIFACT_STORE_URL")),
		ArtifactStoreCredential: strings.TrimSpace(getenv("COORDINATOR_ARTIFACT_STORE_CREDENTIAL")),
		InvestigateMode:         get("COORDINATOR_INVESTIGATE_MODE", InvestigateAllowlist),
	}

	var missing []string
	if cfg.InventoryRepoURL == "" {
		missing = append(missing, "COORDINATOR_INVENTORY_REPO_URL")
	}
	if cfg.OperatorToken == "" {
		missing = append(missing, "COORDINATOR_OPERATOR_TOKEN")
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	switch cfg.InvestigateMode {
	case InvestigateAllowlist, InvestigateOpencode, InvestigateDisabled:
	default:
		return Config{}, fmt.Errorf("invalid COORDINATOR_INVESTIGATE_MODE %q (want allowlist|opencode|disabled)", cfg.InvestigateMode)
	}

	var err error
	if cfg.PatrolInterval, err = parseDuration(getenv, "COORDINATOR_PATROL_INTERVAL", 30*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.MinWatchdogThreshold, err = parseDuration(getenv, "COORDINATOR_MIN_WATCHDOG_THRESHOLD", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.StepDefaultTimeout, err = parseDuration(getenv, "COORDINATOR_STEP_DEFAULT_TIMEOUT", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.RollbackTimeout, err = parseDuration(getenv, "COORDINATOR_ROLLBACK_TIMEOUT", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.ModelTimeout, err = parseDuration(getenv, "COORDINATOR_MODEL_TIMEOUT", 3*time.Minute); err != nil {
		return Config{}, err
	}
	switch cfg.ModelThinking {
	case "", "disabled", "enabled":
	default:
		return Config{}, fmt.Errorf("invalid COORDINATOR_MODEL_THINKING %q (want disabled|enabled)", cfg.ModelThinking)
	}
	if cfg.ModelThinking == "" && strings.Contains(strings.ToLower(cfg.ModelBaseURL), "bigmodel.cn") {
		cfg.ModelThinking = "disabled"
	}

	secret, err := resolveArtifactStoreSecret(cfg.ArtifactStoreCredential, getenv, os.ReadFile)
	if err != nil {
		return Config{}, err
	}
	cfg.ArtifactStoreSecret = secret

	return cfg, nil
}

// Secrets 返回所有需要注册进脱敏器的非空密钥值。
func (c Config) Secrets() []string {
	var out []string
	for _, s := range []string{c.GitLabToken, c.ModelAPIKey, c.OperatorToken, c.ArtifactStoreSecret} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func resolveArtifactStoreSecret(raw string, getenv func(string) string, readFile func(string) ([]byte, error)) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	switch {
	case strings.HasPrefix(raw, "env:"):
		key := strings.TrimSpace(strings.TrimPrefix(raw, "env:"))
		if key == "" {
			return "", fmt.Errorf("COORDINATOR_ARTIFACT_STORE_CREDENTIAL env reference is empty")
		}
		val := strings.TrimSpace(getenv(key))
		if val == "" {
			return "", fmt.Errorf("COORDINATOR_ARTIFACT_STORE_CREDENTIAL references empty env var %q", key)
		}
		return val, nil
	case strings.HasPrefix(raw, "file:"):
		path := strings.TrimSpace(strings.TrimPrefix(raw, "file:"))
		if path == "" {
			return "", fmt.Errorf("COORDINATOR_ARTIFACT_STORE_CREDENTIAL file reference is empty")
		}
		data, err := readFile(path)
		if err != nil {
			return "", fmt.Errorf("read COORDINATOR_ARTIFACT_STORE_CREDENTIAL file: %w", err)
		}
		val := strings.TrimSpace(string(data))
		if val == "" {
			return "", fmt.Errorf("COORDINATOR_ARTIFACT_STORE_CREDENTIAL file %q is empty", path)
		}
		return val, nil
	default:
		return raw, nil
	}
}

func parseDuration(getenv func(string) string, key string, def time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(getenv(key))
	if raw == "" {
		return def, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid duration for %s: %q", key, raw)
	}
	return d, nil
}
