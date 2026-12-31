package runbook

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalSimPortalRunbook(t *testing.T) {
	simDir := t.TempDir()
	simUser := "sim-operator"
	raw := renderLocalSimTemplate(t, filepath.Join("..", "..", "scripts", "local-sim", "inventory", "runbooks", "portal.md.tmpl"), simDir, simUser)
	if strings.Contains(raw, "/Users/") {
		t.Fatalf("rendered runbook still contains a machine-specific home path")
	}
	if !strings.Contains(raw, filepath.Join(simDir, "bin", "portalctl")) {
		t.Fatalf("rendered runbook missing portalctl under temp sim dir")
	}

	doc, err := Parse(raw, "linux")
	if err != nil {
		t.Fatal(err)
	}
	if HasErrors(LintSafety(doc.Spec, "linux")) {
		t.Fatalf("lint: %+v", LintSafety(doc.Spec, "linux"))
	}
	vars := Vars{
		Dir:            filepath.Join(simDir, "srv", "portal-canary"),
		Port:           "18080",
		Service:        "portal-canary",
		Ref:            "v1.2.3",
		Version:        "v1.2.3",
		HealthURL:      "http://127.0.0.1:18080/healthz",
		PlanID:         "plan-sim",
		ArtifactURL:    "http://127.0.0.1:18090/portal/v1.2.3.tar.gz",
		ArtifactSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	rendered, err := RenderSpec(doc.Spec, vars, "linux")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, step := range rendered.Deploy {
		if strings.Contains(step.Run, filepath.Join(simDir, "bin", "portalctl")) {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("rendered deploy steps missing portalctl path from temp sim dir")
	}
}

func TestLocalSimInventoryTemplate(t *testing.T) {
	simDir := t.TempDir()
	simUser := "sim-operator"
	raw := renderLocalSimTemplate(t, filepath.Join("..", "..", "scripts", "local-sim", "inventory", "inventory.yaml.tmpl"), simDir, simUser)
	if strings.Contains(raw, "/Users/") {
		t.Fatalf("rendered inventory still contains a machine-specific home path")
	}
	if !strings.Contains(raw, "user: "+simUser) {
		t.Fatalf("rendered inventory missing ssh user %q", simUser)
	}
	if !strings.Contains(raw, "file:"+filepath.Join(simDir, "keys", "localhost")) {
		t.Fatalf("rendered inventory missing credential path under temp sim dir")
	}
	if !strings.Contains(raw, filepath.Join(simDir, "srv", "portal-canary")) {
		t.Fatalf("rendered inventory missing canary dir under temp sim dir")
	}
}

func renderLocalSimTemplate(t *testing.T, path, simDir, simUser string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := strings.ReplaceAll(string(raw), "__COORDINATOR_SIM_DIR__", simDir)
	out = strings.ReplaceAll(out, "__COORDINATOR_SIM_USER__", simUser)
	if strings.Contains(out, "__COORDINATOR_SIM_") {
		t.Fatalf("unreplaced placeholder in %s", path)
	}
	return out
}
