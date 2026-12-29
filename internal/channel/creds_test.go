package channel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiq-mine/coordinator/internal/redact"
)

func writeSecretFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialResolver_FileSecretRootAndPermissions(t *testing.T) {
	root := t.TempDir()
	key := filepath.Join(root, "keys", "portal-token")
	writeSecretFile(t, key, "super-secret-token-value\n", 0o600)

	r := NewCredentialResolverWithRoot(redact.NewScrubber(), root)
	got, err := r.Resolve("file:" + key)
	if err != nil {
		t.Fatalf("expected valid file credential, got %v", err)
	}
	if got != "super-secret-token-value\n" {
		t.Fatalf("unexpected secret value %q", got)
	}
	relGot, err := r.Resolve("file:keys/portal-token")
	if err != nil || relGot != got {
		t.Fatalf("relative file ref inside root failed: got=%q err=%v", relGot, err)
	}

	readonly := filepath.Join(root, "readonly-token")
	writeSecretFile(t, readonly, "readonly-secret", 0o400)
	if _, err := r.Resolve("file:" + readonly); err != nil {
		t.Fatalf("0400 secret should be allowed: %v", err)
	}

	// 未配置根目录必须 fail-closed。
	noRoot := NewCredentialResolver(redact.NewScrubber())
	if _, err := noRoot.Resolve("file:" + key); err == nil || !strings.Contains(err.Error(), "secret root") {
		t.Fatalf("expected unconfigured secret root rejection, got %v", err)
	}

	// 根目录外任意文件必须拒绝。
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "coordinator.env")
	writeSecretFile(t, outside, "outside-secret-value", 0o600)
	if _, err := r.Resolve("file:" + outside); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("expected outside-root rejection, got %v", err)
	}
	// 相对路径穿越必须拒绝。
	sibling := filepath.Join(filepath.Dir(root), "sibling-secret")
	writeSecretFile(t, sibling, "sibling-secret-value", 0o600)
	if _, err := r.Resolve("file:../sibling-secret"); err == nil {
		t.Fatalf("expected traversal rejection")
	}
	// 根目录内符号链接指向外部必须拒绝。
	link := filepath.Join(root, "escape-link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve("file:" + link); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("expected symlink escape rejection, got %v", err)
	}

	// 非 0600/0400 权限（组或其他用户可访问）必须拒绝。
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o666, 0o660} {
		p := filepath.Join(root, "insecure-"+mode.String())
		writeSecretFile(t, p, "insecure-secret-value", mode)
		if _, err := r.Resolve("file:" + p); err == nil || !strings.Contains(err.Error(), "insecure permissions") {
			t.Errorf("mode %#o should be rejected, got %v", mode, err)
		}
	}

	// 目录与不存在文件拒绝。
	if _, err := r.Resolve("file:" + filepath.Join(root, "keys")); err == nil {
		t.Fatalf("expected directory rejection")
	}
	if _, err := r.Resolve("file:" + filepath.Join(root, "missing")); err == nil {
		t.Fatalf("expected missing file rejection")
	}
}

func TestCredentialResolver_RejectsHardLinkedSecretFile(t *testing.T) {
	root := t.TempDir()
	original := filepath.Join(root, "original-token")
	writeSecretFile(t, original, "hardlinked-secret\n", 0o600)
	link := filepath.Join(root, "hardlink-token")
	if err := os.Link(original, link); err != nil {
		t.Skipf("hard links not supported on this filesystem: %v", err)
	}
	r := NewCredentialResolverWithRoot(redact.NewScrubber(), root)
	_, err := r.Resolve("file:" + link)
	if err == nil || !strings.Contains(err.Error(), "hard link") {
		t.Fatalf("expected hard-linked secret file rejected, got %v", err)
	}
}

func TestCredentialResolver_RejectsOversizedSecretFile(t *testing.T) {
	root := t.TempDir()
	big := filepath.Join(root, "oversized-token")
	writeSecretFile(t, big, strings.Repeat("A", maxCredentialFileBytes+1), 0o600)
	r := NewCredentialResolverWithRoot(redact.NewScrubber(), root)
	if _, err := r.Resolve("file:" + big); err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
		t.Fatalf("expected oversize secret rejection, got %v", err)
	}
}
