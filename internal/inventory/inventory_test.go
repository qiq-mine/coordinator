package inventory

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/qiq-mine/coordinator/internal/redact"
)

func TestValidate_InventoryRules(t *testing.T) {
	validYAML := `
servers:
  - name: gz-prod-1
    address: 10.10.0.11
    os: linux
    access:
      type: opencode
      url: http://10.10.0.11:4096
      credential: env:OC_GZ_PROD_1
    tags: [正式]
projects:
  - name: portal
    type: web
    repo: frontend/portal
    branch: main
    build:
      where: ci
      artifact: https://artifacts.internal/portal/{{version}}.tar.gz
    verify: canary-then-prod
    rollback: 切回上一版本目录
deployments:
  - project: portal
    server: gz-prod-1
    dir: /srv/portal
    port: 8080
    service: portal
`
	inv, err := ParseYAMLStrict([]byte(validYAML))
	if err != nil {
		t.Fatalf("expected valid inventory, got: %v", err)
	}
	if inv.Deployments[0].KeepReleases != 3 {
		t.Errorf("default keepReleases = %d, want 3", inv.Deployments[0].KeepReleases)
	}
	if tags := EffectiveTags(inv.Deployments[0], inv.Servers[0]); !slices.Equal(tags, []string{"正式"}) {
		t.Errorf("EffectiveTags inherit = %v, want [正式]", tags)
	}
	inv.Deployments[0].Tags = []string{"灰度"}
	if tags := EffectiveTags(inv.Deployments[0], inv.Servers[0]); !slices.Equal(tags, []string{"灰度"}) {
		t.Errorf("EffectiveTags override = %v, want [灰度]", tags)
	}

	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "unknown server reference",
			yaml:    strings.ReplaceAll(validYAML, "server: gz-prod-1", "server: missing"),
			wantErr: "unknown server",
		},
		{
			name:    "unknown project reference",
			yaml:    strings.ReplaceAll(validYAML, "project: portal", "project: missing"),
			wantErr: "unknown project",
		},
		{
			name:    "plaintext credential rejected",
			yaml:    strings.ReplaceAll(validYAML, "env:OC_GZ_PROD_1", "plain-secret"),
			wantErr: "env: or file:",
		},
		{
			name:    "ci build missing artifact",
			yaml:    strings.ReplaceAll(validYAML, "artifact: https://artifacts.internal/portal/{{version}}.tar.gz", ""),
			wantErr: "build.artifact",
		},
		{
			name:    "invalid os enum",
			yaml:    strings.ReplaceAll(validYAML, "os: linux", "os: macos"),
			wantErr: "os: invalid",
		},
		{
			name:    "explicit keepReleases 0 rejected",
			yaml:    validYAML + "    keepReleases: 0\n",
			wantErr: "keepReleases",
		},
		{
			name:    "deployment healthUrl must be http",
			yaml:    validYAML + "    healthUrl: file:///etc/passwd\n",
			wantErr: "healthUrl",
		},
		{
			name:    "observed field forbidden",
			yaml:    validYAML + "    observed:\n      version: v1\n",
			wantErr: "观测数据不在清单里",
		},
		{
			name:    "versionCmd semicolon injection rejected",
			yaml:    strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \"cat VERSION; rm -rf /\""),
			wantErr: "versionCmd",
		},
		{
			name:    "versionCmd command substitution rejected",
			yaml:    strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \"echo $(id)\""),
			wantErr: "versionCmd",
		},
		{
			name:    "versionCmd backtick rejected",
			yaml:    strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \"echo `id`\""),
			wantErr: "versionCmd",
		},
		{
			name:    "versionCmd pipe rejected",
			yaml:    strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \"cat VERSION | sh\""),
			wantErr: "versionCmd",
		},
		{
			name:    "versionCmd redirect rejected",
			yaml:    strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \"echo x > /tmp/pwn\""),
			wantErr: "versionCmd",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseYAMLStrict([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q should contain %q", err.Error(), tc.wantErr)
			}
		})
	}

	// 合法的只读 versionCmd 应通过校验
	for _, validCmd := range []string{
		"cat VERSION",
		"git describe --tags --always",
		"./app --version",
		"Get-Content VERSION",
		"Get-Content -Path VERSION",
		"Get-Content C:/portal/VERSION",
		"head -n 1 VERSION",
		"git rev-parse --short HEAD",
	} {
		y := strings.ReplaceAll(validYAML, "rollback: 切回上一版本目录", "rollback: 切回上一版本目录\n    probe:\n      versionCmd: \""+validCmd+"\"")
		if _, err := ParseYAMLStrict([]byte(y)); err != nil {
			t.Errorf("expected valid versionCmd %q to pass, got: %v", validCmd, err)
		}
	}
}

func TestValidateVersionCmd_RejectsGroupingAndNonAllowlistedReads(t *testing.T) {
	blocked := []string{
		"(cat VERSION)",
		"cat VERSION)",
		"echo {id}",
		"echo hi}",
		"cat ${HOME}/.ssh/id_rsa",
		"cat $HOME/.ssh/id_rsa",
		"cat VERSION | sh",
		"cat VERSION; rm -rf /",
		"rm -rf /",
		"cat /etc/shadow",
		"cat ../secret",
		"cat /var/log/portal.log",
		"./app --version; id",
		"./app --output=/tmp/x",
		"git -c core.pager=sh describe --tags",
		"git log --oneline",
		"echo $(id)",
		"Get-Content C:\\Windows\\System32\\config\\SAM",
		"Get-Content C:\\logs\\..\\Windows\\win.ini",
		"Get-Content VERSION; whoami",
		"Get-Content -Path VERSION -Raw",
	}
	for _, cmd := range blocked {
		if err := ValidateVersionCmd(cmd); err == nil {
			t.Errorf("expected versionCmd BLOCKED: %q", cmd)
		}
	}
}

func runCmd(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=tester",
		"GIT_AUTHOR_EMAIL=tester@internal",
		"GIT_COMMITTER_NAME=tester",
		"GIT_COMMITTER_EMAIL=tester@internal",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, string(out))
	}
}

func setupBareAndClone(t *testing.T) (bareDir, cloneDir string) {
	t.Helper()
	root := t.TempDir()
	bareDir = filepath.Join(root, "bare.git")
	seedDir := filepath.Join(root, "seed")
	cloneDir = filepath.Join(root, "clone")

	runCmd(t, root, "git", "init", "--bare", bareDir)
	runCmd(t, bareDir, "git", "symbolic-ref", "HEAD", "refs/heads/main")
	runCmd(t, root, "git", "clone", bareDir, seedDir)
	runCmd(t, seedDir, "git", "checkout", "-b", "main")
	invContent := "servers: []\nprojects: []\ndeployments: []\n"
	if err := os.WriteFile(filepath.Join(seedDir, "inventory.yaml"), []byte(invContent), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, seedDir, "git", "add", "inventory.yaml")
	runCmd(t, seedDir, "git", "commit", "-m", "init inventory")
	runCmd(t, seedDir, "git", "push", "origin", "HEAD:main")
	return bareDir, cloneDir
}

func TestGitRepo_ConcurrentWritesAndCommitRunbook(t *testing.T) {
	bareDir, cloneDir := setupBareAndClone(t)
	ctx := context.Background()
	token := "glpat-super-secret-token"
	repo := NewGitRepo(cloneDir, bareDir, "main", token, redact.NewScrubber())
	if err := repo.EnsureCloned(ctx); err != nil {
		t.Fatalf("EnsureCloned: %v", err)
	}

	// Verify .git/config does not contain token
	cfgBytes, err := os.ReadFile(filepath.Join(cloneDir, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgBytes), token) {
		t.Fatal(".git/config leaked git token")
	}

	mgr := NewManager(repo)
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := "proj-" + string(rune('a'+idx))
			errs <- mgr.CommitRunbook(ctx, name, []byte("# "+name+"\n"), "plan-"+string(rune('0'+idx)))
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent CommitRunbook failed: %v", err)
		}
	}

	// Verify CommitRunbook commit message mentions planID
	out, err := exec.Command("git", "-C", bareDir, "log", "--oneline", "-n", "5").CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v %s", err, string(out))
	}
	if !strings.Contains(string(out), "plan-") {
		t.Errorf("expected commit log to contain planID, got:\n%s", string(out))
	}
}

func TestGitRepo_ConflictResetsClean(t *testing.T) {
	bareDir, cloneDir := setupBareAndClone(t)
	ctx := context.Background()
	repo := NewGitRepo(cloneDir, bareDir, "main", "", redact.NewScrubber())
	if err := repo.EnsureCloned(ctx); err != nil {
		t.Fatalf("EnsureCloned: %v", err)
	}

	// Simulate another clone advancing the same file on bare remote
	other := filepath.Join(t.TempDir(), "other")
	runCmd(t, filepath.Dir(other), "git", "clone", bareDir, other)
	if err := os.WriteFile(filepath.Join(other, "runbooks.md"), []byte("remote line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, other, "git", "add", "runbooks.md")
	runCmd(t, other, "git", "commit", "-m", "remote change")
	runCmd(t, other, "git", "push", "origin", "HEAD:main")

	// Make a conflicting local uncommitted commit (bypassing pullLocked)
	if err := os.WriteFile(filepath.Join(cloneDir, "runbooks.md"), []byte("local conflicting line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, cloneDir, "git", "add", "runbooks.md")
	runCmd(t, cloneDir, "git", "commit", "-m", "local conflicting change")

	err := repo.Pull(ctx)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}

	// Working tree must be clean
	status, err := exec.Command("git", "-C", cloneDir, "status", "--porcelain").CombinedOutput()
	if err != nil {
		t.Fatalf("git status: %v", err)
	}
	if strings.TrimSpace(string(status)) != "" {
		t.Errorf("expected clean working tree after conflict, got:\n%s", string(status))
	}
}

func TestManager_ReloadPicksUpInventoryChanges(t *testing.T) {
	dir := t.TempDir()
	first := `
servers:
  - name: gz-1
    address: 10.0.0.1
    os: linux
    access:
      type: ssh
      user: deploy
      credential: env:SSH1
projects:
  - name: portal
    type: web
    repo: fe/portal
    branch: main
    build:
      where: target
    verify: smoke
deployments:
  - project: portal
    server: gz-1
    dir: /srv/portal
    port: 8080
    service: portal
`
	if err := os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(NewGitRepo(dir, "", "main", "", redact.NewScrubber()))
	inv, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Servers) != 1 {
		t.Fatalf("servers = %d, want 1", len(inv.Servers))
	}
	second := strings.Replace(first, "gz-1", "gz-2", -1)
	second = strings.Replace(second, "10.0.0.1", "10.0.0.2", 1)
	if err := os.WriteFile(filepath.Join(dir, "inventory.yaml"), []byte(second), 0o644); err != nil {
		t.Fatal(err)
	}
	if mgr.Current().Servers[0].Name != "gz-1" {
		t.Fatal("Current should stay stale until Reload")
	}
	reloaded, err := mgr.Reload(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Servers) != 1 || reloaded.Servers[0].Name != "gz-2" {
		t.Fatalf("reload did not pick up new inventory: %+v", reloaded.Servers)
	}
}

func TestExampleInventoryYAML_Validates(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), "..", "..", "examples", "inventory.yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := ParseYAMLStrict(raw)
	if err != nil {
		t.Fatalf("examples/inventory.yaml must pass inventory validation: %v", err)
	}
	if err := Validate(inv); err != nil {
		t.Fatal(err)
	}
}
