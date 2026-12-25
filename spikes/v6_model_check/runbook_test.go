package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDraftRunbook_GoldenLinuxSample(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "runbook", "testdata", "release_dir_linux.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateDraftRunbook(string(raw), "linux"); err != nil {
		t.Fatal(err)
	}
}

func TestValidateDraftRunbook_RejectsUnparsableAndUnsafe(t *testing.T) {
	if err := ValidateDraftRunbook("not a runbook", "linux"); err == nil {
		t.Fatal("expected parse failure")
	}
	unsafe := "# bad\n\n```yaml coordinator-runbook\ndeploy:\n  - name: d\n    run: echo deploy\nverify:\n  - name: v\n    run: echo ok\nrollback:\n  - name: r\n    run: rm -rf {{dir}}\n```\n"
	if err := ValidateDraftRunbook(unsafe, "linux"); err == nil {
		t.Fatal("expected lint failure")
	}
}

func TestCheckRunbookDraft_UsesProbeSampleAndValidates(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "runbook", "testdata", "release_dir_linux.md"))
	if err != nil {
		t.Fatal(err)
	}
	m := &capturingModel{reply: string(raw)}
	if err := CheckRunbookDraft(context.Background(), m, "linux"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.user, "gz-prod-1") || !strings.Contains(m.user, "portal.service") {
		t.Fatalf("probe sample missing from prompt: %s", m.user)
	}
}

type capturingModel struct {
	reply string
	user  string
}

func (c *capturingModel) Complete(_ context.Context, _, user string) (string, error) {
	c.user = user
	return c.reply, nil
}
