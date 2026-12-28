package channel

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiq-mine/coordinator/internal/redact"
)

// CredentialResolver 解析 env:VAR 或 file:/path 凭据引用，并将解析值自动注册进 Scrubber。
type CredentialResolver struct {
	getenv     func(string) string
	readFile   func(string) ([]byte, error)
	scrubber   *redact.Scrubber
	secretRoot string
}

// NewCredentialResolver 创建一个新的 CredentialResolver。
// 未配置密钥根目录时 file: 引用默认拒绝（fail-closed）。
func NewCredentialResolver(scrubber *redact.Scrubber) *CredentialResolver {
	return NewCredentialResolverWithRoot(scrubber, "")
}

// NewCredentialResolverWithRoot 创建仅允许读取指定密钥根目录内文件的凭据解析器。
func NewCredentialResolverWithRoot(scrubber *redact.Scrubber, secretRoot string) *CredentialResolver {
	return &CredentialResolver{
		getenv:     os.Getenv,
		readFile:   os.ReadFile,
		scrubber:   scrubber,
		secretRoot: strings.TrimSpace(secretRoot),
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
		resolved, err := r.resolveSecretFile(path)
		if err != nil {
			return "", err
		}
		data, err := r.readFile(resolved)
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

func (r *CredentialResolver) resolveSecretFile(path string) (string, error) {
	if r.secretRoot == "" {
		return "", fmt.Errorf("file credential %q rejected: secret root is not configured (set COORDINATOR_SECRET_ROOT)", path)
	}
	rootAbs, err := filepath.Abs(r.secretRoot)
	if err != nil {
		return "", fmt.Errorf("resolve secret root: %w", err)
	}
	rootResolved, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("resolve secret root: %w", err)
	}
	rootInfo, err := os.Stat(rootResolved)
	if err != nil || !rootInfo.IsDir() {
		return "", fmt.Errorf("secret root is not an accessible directory")
	}

	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(rootResolved, candidate)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve credential file %q: %w", path, err)
	}
	rel, err := filepath.Rel(rootResolved, resolved)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("file credential %q is outside configured secret root", path)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat credential file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("file credential %q is not a regular file", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("file credential %q has insecure permissions %#o (group/other access forbidden; require 0600 or 0400)", path, info.Mode().Perm())
	}
	return resolved, nil
}
