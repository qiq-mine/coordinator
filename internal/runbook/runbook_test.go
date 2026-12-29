package runbook

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qiq-mine/coordinator/internal/inventory"
)

func sampleVars(osName string) Vars {
	dir := "/srv/portal"
	if osName == "windows" {
		dir = `C:\srv\portal`
	}
	return Vars{
		Dir:             dir,
		Port:            "8080",
		Service:         "portal",
		Ref:             "v1.2.3",
		Version:         "v1.2.3",
		HealthURL:       "http://127.0.0.1:8080/healthz",
		PreviousVersion: "v1.2.2",
		PlanID:          "plan-001",
		ArtifactURL:     "https://artifacts.internal/portal/v1.2.3.tar.gz",
		ArtifactSHA256:  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
}

func TestParse_GoldenSamplesAndIrreversible(t *testing.T) {
	linuxMD, err := os.ReadFile(filepath.Join("testdata", "release_dir_linux.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(string(linuxMD), "linux")
	if err != nil {
		t.Fatalf("Parse linux failed: %v", err)
	}
	if len(doc.Spec.Deploy) != 4 || len(doc.Spec.Rollback) != 1 {
		t.Fatalf("unexpected step counts: deploy=%d rollback=%d", len(doc.Spec.Deploy), len(doc.Spec.Rollback))
	}
	rendered, err := RenderSpec(doc.Spec, sampleVars("linux"), "linux")
	if err != nil {
		t.Fatalf("RenderSpec linux failed: %v", err)
	}
	if issues := LintSafety(doc.Spec, "linux"); HasErrors(issues) {
		t.Fatalf("unexpected linux lint errors: %+v", issues)
	}
	// 使用 bash -n 校验渲染后的 Linux 脚本语法合法
	if bash, err := exec.LookPath("bash"); err == nil {
		for _, st := range append(append(rendered.Precheck, rendered.Deploy...), rendered.Rollback...) {
			cmd := exec.Command(bash, "-n")
			cmd.Stdin = strings.NewReader(st.Run)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("bash -n failed for step %q: %v\n%s\nscript:\n%s", st.Name, err, string(out), st.Run)
			}
		}
	}

	winMD, err := os.ReadFile(filepath.Join("testdata", "release_dir_windows.md"))
	if err != nil {
		t.Fatal(err)
	}
	wdoc, err := Parse(string(winMD), "windows")
	if err != nil {
		t.Fatalf("Parse windows failed: %v", err)
	}
	if _, err := RenderSpec(wdoc.Spec, sampleVars("windows"), "windows"); err != nil {
		t.Fatalf("RenderSpec windows failed: %v", err)
	}
	if issues := LintSafety(wdoc.Spec, "windows"); HasErrors(issues) {
		t.Fatalf("unexpected windows lint errors: %+v", issues)
	}

	// Test irreversible parsing
	irrMD := "# irr\n```yaml coordinator-runbook\ndeploy:\n  - name: db migrate\n    irreversible: true\n    run: echo migrate\nverify:\n  - name: ok\n    run: echo ok\nrollback:\n  - name: noop\n    run: echo noop\n```\n"
	idoc, err := Parse(irrMD, "linux")
	if err != nil {
		t.Fatalf("Parse irreversible failed: %v", err)
	}
	if !idoc.Spec.Deploy[0].Irreversible {
		t.Fatal("expected deploy[0].Irreversible to be true")
	}
}

func TestParse_AcceptsScalarOSWithTopLevelSteps(t *testing.T) {
	md := "# scalar os\n```yaml coordinator-runbook\nos: linux\ndeploy:\n  - name: d\n    run: echo deploy {{version}}\nverify:\n  - name: v\n    run: echo ok\nrollback:\n  - name: r\n    run: echo rollback\n```\n"
	doc, err := Parse(md, "linux")
	if err != nil {
		t.Fatalf("Parse scalar os failed: %v", err)
	}
	if len(doc.Spec.Deploy) != 1 {
		t.Fatalf("deploy steps = %d, want 1", len(doc.Spec.Deploy))
	}
	if _, err := Parse(md, "windows"); err == nil {
		t.Fatal("windows parse should fail when scalar os is linux")
	}
}

func TestRenderSpec_InjectionRejected(t *testing.T) {
	cases := []struct {
		name   string
		tmpl   string
		mutate func(*Vars)
	}{
		{"ref semicolon", "echo {{ref}}", func(v *Vars) { v.Ref = "v1.0; rm -rf /" }},
		{"ref dash prefix", "echo {{ref}}", func(v *Vars) { v.Ref = "--upload-pack=evil" }},
		{"version slash", "echo {{version}}", func(v *Vars) { v.Version = "a/b" }},
		{"dir root", "cd {{dir}}", func(v *Vars) { v.Dir = "/" }},
		{"dir traversal", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/../etc" }},
		{"dir semicolon", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/portal;rm -rf /" }},
		{"dir dollar", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/$HOME" }},
		{"dir single quote", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/portal'x" }},
		{"dir double quote", "cd {{dir}}", func(v *Vars) { v.Dir = `/srv/portal"x` }},
		{"dir backtick", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/`id`" }},
		{"dir pipe", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/portal|x" }},
		{"dir space", "cd {{dir}}", func(v *Vars) { v.Dir = "/srv/portal app" }},
		{"healthUrl file scheme", "curl {{healthUrl}}", func(v *Vars) { v.HealthURL = "file:///etc/passwd" }},
		{"healthUrl quote", "curl {{healthUrl}}", func(v *Vars) { v.HealthURL = `http://127.0.0.1:8080/healthz"x` }},
		{"healthUrl semicolon", "curl {{healthUrl}}", func(v *Vars) { v.HealthURL = "http://127.0.0.1:8080/healthz;id" }},
		{"healthUrl dollar", "curl {{healthUrl}}", func(v *Vars) { v.HealthURL = "http://127.0.0.1:8080/$HOME" }},
		{"artifactUrl newline", "curl {{artifactUrl}}", func(v *Vars) { v.ArtifactURL = "https://a.internal/x\nwhoami" }},
		{"artifactUrl backtick", "curl {{artifactUrl}}", func(v *Vars) { v.ArtifactURL = "https://a.internal/`id`" }},
		{"artifactSha256 invalid", "echo {{artifactSha256}}", func(v *Vars) { v.ArtifactSHA256 = "not-a-sha" }},
		{"port injection", "echo {{port}}", func(v *Vars) { v.Port = "8080; id" }},
		{"quoted placeholder single", "cd '{{dir}}'", func(v *Vars) {}},
		{"quoted placeholder double", `cd "{{dir}}"`, func(v *Vars) {}},
		{"placeholder nested in outer quotes", `echo "prefix {{version}} suffix"`, func(v *Vars) {}},
		{"unknown placeholder", "echo {{unknownVar}}", func(v *Vars) {}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := sampleVars("linux")
			tc.mutate(&v)
			spec := Spec{
				Deploy:   []Step{{Name: "d", Run: tc.tmpl}},
				Verify:   []Step{{Name: "v", Run: "echo ok"}},
				Rollback: []Step{{Name: "r", Run: "echo ok"}},
			}
			if _, err := RenderSpec(spec, v, "linux"); err == nil {
				t.Fatalf("expected injection/validation error for %s", tc.name)
			}
		})
	}
}

func TestLintSafety_RejectsDangerousRollback(t *testing.T) {
	spec := Spec{
		Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
		Verify:   []Step{{Name: "verify", Run: "echo ok"}},
		Rollback: []Step{{Name: "wipe", Run: "rm -rf {{dir}}"}},
	}
	issues := LintSafety(spec, "linux")
	if !HasErrors(issues) {
		t.Fatalf("expected error lint issue for rm -rf {{dir}}, got %+v", issues)
	}
}

func TestExampleRunbooks_ParseAndLintSafety(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Join(filepath.Dir(file), "..", "..", "examples", "runbooks")
	cases := []struct {
		file string
		os   string
	}{
		{"portal.md", "linux"},
		{"api.md", "linux"},
		{"api.md", "windows"},
	}
	for _, tc := range cases {
		raw, err := os.ReadFile(filepath.Join(dir, tc.file))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := Parse(string(raw), tc.os)
		if err != nil {
			t.Fatalf("%s %s Parse: %v", tc.file, tc.os, err)
		}
		if HasErrors(LintSafety(doc.Spec, tc.os)) {
			t.Fatalf("%s %s LintSafety errors: %+v", tc.file, tc.os, LintSafety(doc.Spec, tc.os))
		}
	}
}

func TestLintSafety_RejectsSplitAndConcreteDangerousRollback(t *testing.T) {
	cases := []struct {
		name string
		run  string
		dir  string
	}{
		{name: "rm rf template", run: "rm -rf {{dir}}"},
		{name: "rm split r f template", run: "rm -r -f {{dir}}"},
		{name: "rm split f r releases", run: "rm -f -r {{dir}}/releases"},
		{name: "rm long flags", run: "rm --recursive --force {{dir}}"},
		{name: "sudo rm split flags", run: "sudo rm -r -f {{dir}}"},
		{name: "rm rendered concrete dir", run: "rm -r -f '/srv/portal'", dir: "/srv/portal"},
		{name: "rm concrete releases", run: "rm -r -f /srv/portal/releases/v1", dir: "/srv/portal"},
		{name: "remove-item recurse after path", run: "Remove-Item {{dir}} -Recurse -Force"},
		{name: "remove-item recurse before path", run: "Remove-Item -Recurse -Force {{dir}}"},
		{name: "remove-item literalpath", run: "Remove-Item -LiteralPath 'C:\\srv\\portal' -Recurse", dir: `C:\srv\portal`},
		{name: "powershell alias", run: "ri -Recurse 'C:\\srv\\portal'", dir: `C:\srv\portal`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{
				Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
				Verify:   []Step{{Name: "verify", Run: "echo ok"}},
				Rollback: []Step{{Name: "wipe", Run: tc.run}},
			}
			if issues := LintSafetyWithDir(spec, "linux", tc.dir); !HasErrors(issues) {
				t.Fatalf("expected error lint issue for %q, got %+v", tc.run, issues)
			}
		})
	}

	safe := Spec{
		Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
		Verify:   []Step{{Name: "verify", Run: "echo ok"}},
		Rollback: []Step{{Name: "restore", Run: "ln -sfn releases/v1 current && rm -f current.new"}},
	}
	if issues := LintSafetyWithDir(safe, "linux", "/srv/portal"); HasErrors(issues) {
		t.Fatalf("safe rollback must not be rejected: %+v", issues)
	}
}

func TestRenderSpec_LintRunsBeforeTemplateReplacement(t *testing.T) {
	spec := Spec{
		Deploy:   []Step{{Name: "d", Run: "echo deploy"}},
		Verify:   []Step{{Name: "v", Run: "echo ok"}},
		Rollback: []Step{{Name: "r", Run: "rm -r -f {{dir}}"}},
	}
	if _, err := RenderSpec(spec, sampleVars("linux"), "linux"); err == nil {
		t.Fatal("expected RenderSpec to reject dangerous rollback before rendering {{dir}}")
	}
}

func TestStoreLoad_LintsDangerousRunbook(t *testing.T) {
	dir := t.TempDir()
	repo := inventory.NewGitRepo(dir, "", "main", "", nil)
	bad := "# bad\n```yaml coordinator-runbook\ndeploy:\n  - name: d\n    run: echo deploy\nverify:\n  - name: v\n    run: echo ok\nrollback:\n  - name: wipe\n    run: rm -r -f {{dir}}\n```\n"
	if err := repo.WriteFile("runbooks/portal.md", []byte(bad)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(repo).Load("portal", "linux"); err == nil {
		t.Fatal("expected Store.Load to reject dangerous rollback runbook")
	}
}

func TestLintSafety_RejectsDeletionBypassesAndKeepsBroadPolicy(t *testing.T) {
	dir := "/opt/app"
	windowsDir := `C:\srv\portal`
	cases := []struct {
		name string
		run  string
		dir  string
	}{
		{name: "basename rm", run: "/bin/rm -rf {{dir}}", dir: dir},
		{name: "escaped rm prefix", run: `\rm -rf {{dir}}`, dir: dir},
		{name: "escaped rm middle", run: `r\m -rf {{dir}}`, dir: dir},
		{name: "GNU long option prefix", run: "rm --rec --force {{dir}}", dir: dir},
		{name: "IFS expanded single token", run: "rm${IFS}-rf${IFS}{{dir}}", dir: dir},
		{name: "variable assignment then delete", run: "d={{dir}}; rm -rf $d", dir: dir},
		{name: "cd then delete dot", run: "cd {{dir}} && rm -rf .", dir: dir},
		{name: "recursive wildcard", run: "rm -rf *", dir: dir},
		{name: "find delete", run: "find {{dir}} -delete", dir: dir},
		{name: "find exec rm", run: "find {{dir}} -exec rm -rf {} +", dir: dir},
		{name: "find exec rm semicolon", run: `find {{dir}} -exec /bin/rm -rf {} \;`, dir: dir},
		{name: "windows Remove-Item -Rec prefix", run: `Remove-Item -Rec 'C:\srv\portal'`, dir: windowsDir},
		{name: "dotnet Directory.Delete", run: `[IO.Directory]::Delete('C:\srv\portal', $true)`, dir: windowsDir},
		{name: "robocopy MIR", run: `robocopy C:\empty C:\srv\portal /MIR`, dir: windowsDir},
		{name: "path clean dot segment", run: "rm -rf /opt/./app", dir: dir},
		{name: "path clean duplicate slash", run: "rm -rf //opt/app", dir: dir},
		{name: "broad subdir deletion retained", run: "rm -rf {{dir}}/tmp-cache", dir: dir},
		{name: "broad releases deletion retained", run: "rm -rf /srv/portal/releases/v1", dir: "/srv/portal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{
				Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
				Verify:   []Step{{Name: "verify", Run: "echo ok"}},
				Rollback: []Step{{Name: "wipe", Run: tc.run}},
			}
			if issues := LintSafetyWithDir(spec, "linux", tc.dir); !HasErrors(issues) {
				t.Fatalf("expected dangerous rollback rejected: %q", tc.run)
			}
		})
	}

	safe := []string{
		"ln -sfn releases/v1 current && echo switched",
		"systemctl restart portal",
		"rm -f current.new",
		"find {{dir}} -name '*.tmp' -print",
	}
	for _, run := range safe {
		spec := Spec{
			Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
			Verify:   []Step{{Name: "verify", Run: "echo ok"}},
			Rollback: []Step{{Name: "restore", Run: run}},
		}
		if issues := LintSafetyWithDir(spec, "linux", dir); HasErrors(issues) {
			t.Fatalf("safe rollback %q should be allowed, got %+v", run, issues)
		}
	}
}

func TestLintSafety_RejectsVariableAndShellInterpreterBypasses(t *testing.T) {
	dir := "/opt/app"
	windowsDir := `C:\srv\portal`
	cases := []struct {
		name string
		run  string
		dir  string
	}{
		{name: "posix braced variable under dir", run: "d={{dir}}; rm -rf ${d}/cache", dir: dir},
		{name: "posix braced variable releases", run: "d={{dir}}; rm -rf ${d}/releases", dir: dir},
		{name: "powershell spaced assignment", run: `$d = "{{dir}}"; Remove-Item -Recurse $d`, dir: windowsDir},
		{name: "powershell compact assignment", run: `$d="{{dir}}"; Remove-Item -Recurse $d`, dir: windowsDir},
		{name: "remove-item literalpath colon", run: `Remove-Item -Recurse -LiteralPath:{{dir}}`, dir: windowsDir},
		{name: "remove-item path colon", run: `Remove-Item -Recurse -Path:{{dir}}`, dir: windowsDir},
		{name: "sh -c quoted delete", run: `sh -c "rm -rf {{dir}}"`, dir: dir},
		{name: "bash -lc quoted delete", run: `bash -lc "rm -rf {{dir}}"`, dir: dir},
		{name: "eval delete", run: `eval "rm -rf {{dir}}"`, dir: dir},
		{name: "xargs downstream delete", run: `printf '{{dir}}\n' | xargs rm -rf`, dir: dir},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{
				Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
				Verify:   []Step{{Name: "verify", Run: "echo ok"}},
				Rollback: []Step{{Name: "wipe", Run: tc.run}},
			}
			if issues := LintSafetyWithDir(spec, "linux", tc.dir); !HasErrors(issues) {
				t.Fatalf("expected error lint issue for %q, got %+v", tc.run, issues)
			}
		})
	}
	// 合法回滚仍放行。
	for _, run := range []string{"ln -sfn releases/v1 current", "systemctl restart portal", "rm -f current.new"} {
		spec := Spec{
			Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
			Verify:   []Step{{Name: "verify", Run: "echo ok"}},
			Rollback: []Step{{Name: "restore", Run: run}},
		}
		if issues := LintSafetyWithDir(spec, "linux", dir); HasErrors(issues) {
			t.Fatalf("safe rollback %q should be allowed, got %+v", run, issues)
		}
	}
	// 既有子目录缓存清理拦截口径维持不变。
	spec := Spec{
		Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
		Verify:   []Step{{Name: "verify", Run: "echo ok"}},
		Rollback: []Step{{Name: "wipe", Run: "rm -rf {{dir}}/tmp-cache"}},
	}
	if issues := LintSafetyWithDir(spec, "linux", dir); !HasErrors(issues) {
		t.Fatalf("existing broad subdir deletion policy must remain blocked, got %+v", issues)
	}
}

func TestLintSafety_RejectsPowerShellColonPrefixAndAssignmentSpacingVariants(t *testing.T) {
	windowsDir := `C:\srv\portal`
	cases := []struct {
		name string
		run  string
	}{
		{name: "literalpath colon variable", run: `$d = "{{dir}}"; Remove-Item -Recurse -LiteralPath:$d`},
		{name: "path colon variable", run: `$d = "{{dir}}"; Remove-Item -Recurse -Path:$d`},
		{name: "literalpath prefix Lit", run: `Remove-Item -Recurse -Lit:{{dir}}`},
		{name: "path prefix Pa", run: `Remove-Item -Recurse -Pa:{{dir}}`},
		{name: "literalpath prefix Liter", run: `Remove-Item -Recurse -Liter:{{dir}}`},
		{name: "path prefix Pat", run: `Remove-Item -Recurse -Pat:{{dir}}`},
		{name: "assignment equal space before value", run: `$d= "{{dir}}"; Remove-Item -Recurse $d`},
		{name: "assignment equal attached value with leading space", run: `$d ="{{dir}}"; Remove-Item -Recurse $d`},
		{name: "assignment spaced equals", run: `$d = "{{dir}}"; Remove-Item -Recurse $d`},
		{name: "assignment literalpath variable compact", run: `$d="{{dir}}"; Remove-Item -Recurse -Lit:$d`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{
				Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
				Verify:   []Step{{Name: "verify", Run: "echo ok"}},
				Rollback: []Step{{Name: "wipe", Run: tc.run}},
			}
			if issues := LintSafetyWithDir(spec, "windows", windowsDir); !HasErrors(issues) {
				t.Fatalf("expected dangerous rollback rejected: %q, got %+v", tc.run, issues)
			}
		})
	}
	// 合法回滚仍放行。
	for _, run := range []string{"ln -sfn releases/v1 current", "systemctl restart portal", "rm -f current.new"} {
		spec := Spec{
			Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
			Verify:   []Step{{Name: "verify", Run: "echo ok"}},
			Rollback: []Step{{Name: "restore", Run: run}},
		}
		if issues := LintSafetyWithDir(spec, "windows", windowsDir); HasErrors(issues) {
			t.Fatalf("safe rollback %q should be allowed, got %+v", run, issues)
		}
	}
	// 既有子目录缓存清理拦截口径维持不变。
	cacheSpec := Spec{
		Deploy:   []Step{{Name: "deploy", Run: "ln -sfn releases/v1 current"}},
		Verify:   []Step{{Name: "verify", Run: "echo ok"}},
		Rollback: []Step{{Name: "wipe", Run: "Remove-Item -Recurse C:\\srv\\portal\\tmp-cache"}},
	}
	if issues := LintSafetyWithDir(cacheSpec, "windows", windowsDir); !HasErrors(issues) {
		t.Fatalf("existing broad subdir deletion policy must remain blocked, got %+v", issues)
	}
}
