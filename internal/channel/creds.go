package channel

import (
	"fmt"
	"os"
	"strings"

	"github.com/qiq-mine/coordinator/internal/redact"
)

// CredentialResolver 解析 env:VAR 或 file:/path 凭据引用，并将解析值自动注册进 Scrubber。
type CredentialResolver struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	scrubber *redact.Scrubber
}

// NewCredentialResolver 创建一个新的 CredentialResolver。
func NewCredentialResolver(scrubber *redact.Scrubber) *CredentialResolver {
	return &CredentialResolver{
		getenv:   os.Getenv,
		readFile: os.ReadFile,
		scrubber: scrubber,
	}
}

// Resolve 解析凭据引用并返回明文值（仅在通道认证瞬间使用，同时自动注册进脱敏器）。
func (r *CredentialResolver) Resolve(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "env:"):
		key := strings.TrimSpace(strings.TrimPrefix(ref, "env:"))
		if key == "" {
			return "", fmt.Errorf("empty env credential reference")
		}
		val := r.getenv(key)
		if val == "" {
			return "", fmt.Errorf("env var %q for credential is empty", key)
		}
		if r.scrubber != nil {
			r.scrubber.Register(val)
		}
		return val, nil
	case strings.HasPrefix(ref, "file:"):
		path := strings.TrimSpace(strings.TrimPrefix(ref, "file:"))
		if path == "" {
			return "", fmt.Errorf("empty file credential reference")
		}
		data, err := r.readFile(path)
		if err != nil {
			return "", fmt.Errorf("read credential file %q: %w", path, err)
		}
		val := strings.TrimSpace(string(data))
		if r.scrubber != nil {
			r.scrubber.Register(val)
		}
		return string(data), nil
	default:
		return "", fmt.Errorf("unsupported credential reference %q (want env: or file:)", ref)
	}
}
