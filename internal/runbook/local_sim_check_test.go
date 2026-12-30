package runbook

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalSimPortalRunbook(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "local-sim", "inventory", "runbooks", "portal.md"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := Parse(string(raw), "linux")
	if err != nil {
		t.Fatal(err)
	}
	if HasErrors(LintSafety(doc.Spec, "linux")) {
		t.Fatalf("lint: %+v", LintSafety(doc.Spec, "linux"))
	}
	vars := Vars{
		Dir:            "/Users/lume/coordinator-sim/srv/portal-canary",
		Port:           "18080",
		Service:        "portal-canary",
		Ref:            "v1.2.3",
		Version:        "v1.2.3",
		HealthURL:      "http://127.0.0.1:18080/healthz",
		PlanID:         "plan-sim",
		ArtifactURL:    "http://127.0.0.1:18090/portal/v1.2.3.tar.gz",
		ArtifactSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	if _, err := RenderSpec(doc.Spec, vars, "linux"); err != nil {
		t.Fatal(err)
	}
}
