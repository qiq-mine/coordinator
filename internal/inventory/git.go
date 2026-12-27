package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/qiq-mine/coordinator/internal/redact"
)

// ErrConflict 表示 git rebase 或 push 遭遇冲突，工作区已自动恢复干净状态。
var ErrConflict = errors.New("inventory git conflict: aborted and reset to remote")

// GitRepo 串行管理清单仓库的本地克隆。凭据通过 GIT_ASKPASS 注入，不写入 URL 或 .git/config。
type GitRepo struct {
	mu       sync.Mutex
	dir      string
	remote   string
	branch   string
	token    string
	scrubber *redact.Scrubber
}

// NewGitRepo 创建清单仓库管理器。
func NewGitRepo(dir, remote, branch, token string, scrubber *redact.Scrubber) *GitRepo {
	if branch == "" {
		branch = "main"
	}
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if token != "" {
		scrubber.Register(token)
	}
	return &GitRepo{
		dir:      dir,
		remote:   remote,
		branch:   branch,
		token:    token,
		scrubber: scrubber,
	}
}

// Dir 返回本地仓库目录。
func (g *GitRepo) Dir() string {
	return g.dir
}

// HasRemote 表示该仓库配置了可拉取的远端。
func (g *GitRepo) HasRemote() bool {
	return g != nil && strings.TrimSpace(g.remote) != ""
}

// EnsureCloned 若本地目录尚未克隆则执行 git clone；否则执行 git pull --rebase。
func (g *GitRepo) EnsureCloned(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := os.Stat(filepath.Join(g.dir, ".git")); err == nil {
		return g.pullLocked(ctx)
	}
	if err := os.MkdirAll(filepath.Dir(g.dir), 0o755); err != nil {
		return fmt.Errorf("mkdir repo parent: %w", err)
	}
	if _, err := g.runGit(ctx, filepath.Dir(g.dir), "clone", "--branch", g.branch, g.remote, g.dir); err != nil {
		return fmt.Errorf("git clone: %w", err)
	}
	return nil
}

// Pull 串行拉取远端最新提交。
func (g *GitRepo) Pull(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pullLocked(ctx)
}

func (g *GitRepo) pullLocked(ctx context.Context) error {
	if _, err := g.runGit(ctx, g.dir, "fetch", "origin", g.branch); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	if _, err := g.runGit(ctx, g.dir, "pull", "--rebase", "origin", g.branch); err != nil {
		_, _ = g.runGit(ctx, g.dir, "rebase", "--abort")
		_, _ = g.runGit(ctx, g.dir, "reset", "--hard", "origin/"+g.branch)
		_, _ = g.runGit(ctx, g.dir, "clean", "-fd")
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return nil
}

// ReadFile 读取仓库内指定相对路径文件（防止路径穿越）。
func (g *GitRepo) ReadFile(relPath string) ([]byte, error) {
	full, err := g.safeJoin(relPath)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return os.ReadFile(full)
}

// WriteFile 写入仓库内指定相对路径文件（不提交）。
func (g *GitRepo) WriteFile(relPath string, content []byte) error {
	full, err := g.safeJoin(relPath)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, content, 0o644)
}

// CommitAndPush 串行执行 rebase → 写入文件(可选) → add → commit → push；冲突时自动 abort + reset 并返回 ErrConflict。
func (g *GitRepo) CommitAndPush(ctx context.Context, files map[string][]byte, message string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	// 先同步远端
	if err := g.pullLocked(ctx); err != nil {
		return err
	}

	paths := make([]string, 0, len(files))
	for rel, data := range files {
		full, err := g.safeJoin(rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(rel))
	}

	if len(paths) == 0 {
		return nil
	}
	addArgs := append([]string{"add", "--"}, paths...)
	if _, err := g.runGit(ctx, g.dir, addArgs...); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	if _, err := g.runGit(ctx, g.dir, "commit", "-m", message); err != nil {
		// 如果没有实际差异则直接返回 nil
		if strings.Contains(err.Error(), "nothing to commit") {
			return nil
		}
		g.resetClean(ctx)
		return fmt.Errorf("git commit: %w", err)
	}
	if _, err := g.runGit(ctx, g.dir, "push", "origin", "HEAD:"+g.branch); err != nil {
		g.resetClean(ctx)
		return fmt.Errorf("%w: push failed: %v", ErrConflict, err)
	}
	return nil
}

func (g *GitRepo) resetClean(ctx context.Context) {
	_, _ = g.runGit(ctx, g.dir, "rebase", "--abort")
	_, _ = g.runGit(ctx, g.dir, "reset", "--hard", "origin/"+g.branch)
	_, _ = g.runGit(ctx, g.dir, "clean", "-fd")
}

func (g *GitRepo) safeJoin(relPath string) (string, error) {
	clean := filepath.Clean(relPath)
	if filepath.IsAbs(clean) || clean == "." || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("invalid repo path %q", relPath)
	}
	full := filepath.Join(g.dir, clean)
	rel, err := filepath.Rel(g.dir, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path escapes repo root: %q", relPath)
	}
	return full, nil
}

func (g *GitRepo) runGit(ctx context.Context, cwd string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cwd
	env := os.Environ()
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=coordinator",
		"GIT_AUTHOR_EMAIL=coordinator@internal",
		"GIT_COMMITTER_NAME=coordinator",
		"GIT_COMMITTER_EMAIL=coordinator@internal",
	)
	if g.token != "" {
		// 使用临时 GIT_ASKPASS 脚本注入令牌，绝不写入 remote URL 或 .git/config。
		askpass, cleanup, err := writeAskpassScript()
		if err != nil {
			return "", err
		}
		defer cleanup()
		env = append(env,
			"GIT_ASKPASS="+askpass,
			"COORDINATOR_GIT_ASKPASS_TOKEN="+g.token,
		)
	}
	cmd.Env = env

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := g.scrubber.Scrub(strings.TrimSpace(buf.String()))
	if err != nil {
		return out, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return out, nil
}

func writeAskpassScript() (string, func(), error) {
	f, err := os.CreateTemp("", "coordinator-askpass-*.sh")
	if err != nil {
		return "", nil, err
	}
	script := "#!/bin/sh\ncase \"$1\" in\n*Username*) echo oauth2 ;;\n*) echo \"$COORDINATOR_GIT_ASKPASS_TOKEN\" ;;\nesac\n"
	if _, err := f.WriteString(script); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	if err := f.Chmod(0o700); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(f.Name())
		return "", nil, err
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}
