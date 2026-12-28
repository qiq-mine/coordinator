package channel

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiq-mine/coordinator/internal/redact"
)

const maxCredentialFileBytes = 64 * 1024

// CredentialResolver 解析 env:VAR 或 file:/path 凭据引用，并将解析值自动注册进 Scrubber。
type CredentialResolver struct {
	getenv     func(string) string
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
		scrubber:   scrubber,
		secretRoot: strings.TrimSpace(secretRoot),
	}
}

// Resolve 解析凭据引用并返回明文值（仅在通道认证瞬间使用，同时自动注册进脱敏器）。
//
// R10 安全边界：
//   - file: 凭据要求配置 COORDINATOR_SECRET_ROOT，解析符号链接后必须仍位于根内；
//   - 仅打开一次 fd，在同一 fd 上 fstat 校验普通文件与 0600/0400 权限，再读取；
//   - Unix 上拒绝 Nlink != 1 的硬链接文件；不支持链接计数的平台保留残余硬链接风险；
//   - 文件读取大小上限 64 KiB，避免超大文件导致内存/脱敏注册异常；
//   - 残余风险：resolveSecretFile 的 EvalSymlinks 与 os.Open 之间仍存在符号链接替换窗口，
//     若密钥根目录可被非受信主体写入，可在窗口内换成根外链接；彻底关闭需 openat2
//     RESOLVE_BENEATH 或打开后按同一 fd 比对 inode/路径，当前依赖密钥根仅受信管理员可写；
//   - 逐级校验 secret root 及其上级目录权限被省略：/、/etc、/tmp 等公共祖先通常带
//     组/其他读或粘滞位，强制检查会拒绝合法部署；根目录由运维通过
//     COORDINATOR_SECRET_ROOT 指定并用文件系统权限保护，秘密文件本身 0600/0400
//     已阻止其他用户直接读取，协调端进程仍须以受信账号运行。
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
		// 只打开一次 fd，并在同一 fd 上 fstat、校验权限/文件类型/链接数后再读取，
		// 避免旧实现 os.Stat(path) 与 os.ReadFile(path) 两次路径解析之间的 TOCTOU
		// （校验后被替换为符号链接或权限更宽的文件）。
		f, err := os.Open(resolved)
		if err != nil {
			return "", fmt.Errorf("open credential file %q: %w", path, err)
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return "", fmt.Errorf("stat credential file %q: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("file credential %q is not a regular file", path)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("file credential %q has insecure permissions %#o (group/other access forbidden; require 0600 or 0400)", path, info.Mode().Perm())
		}
		if nlink, ok := fileLinkCount(info); ok && nlink != 1 {
			return "", fmt.Errorf("file credential %q has %d hard links (require exactly 1; hard-linked secret files are rejected)", path, nlink)
		}
		data, err := io.ReadAll(io.LimitReader(f, maxCredentialFileBytes+1))
		if err != nil {
			return "", fmt.Errorf("read credential file %q: %w", path, err)
		}
		if len(data) > maxCredentialFileBytes {
			return "", fmt.Errorf("file credential %q exceeds maximum size %d bytes", path, maxCredentialFileBytes)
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
	return resolved, nil
}
