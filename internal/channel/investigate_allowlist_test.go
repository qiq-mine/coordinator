package channel

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiq-mine/coordinator/internal/redact"
)

func TestValidateReadOnlyCommand(t *testing.T) {
	allowedLinux := []string{
		"systemctl status portal",
		"tail -n 100 /var/log/portal.log",
		"ss -tulpn",
		"readlink /srv/portal/current",
		"df -h",
	}
	for _, cmd := range allowedLinux {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err != nil {
			t.Errorf("expected linux command allowed: %q, got err: %v", cmd, err)
		}
	}

	if err := ValidateReadOnlyCommand("Get-Service portal", "windows"); err != nil {
		t.Errorf("expected windows Get-Service allowed, got err: %v", err)
	}

	blocked := []string{
		"cat /etc/hostname > /tmp/pwn",
		"echo $(touch /tmp/pwn)",
		"cat /etc/hostname; rm -rf /",
		"ls /tmp && touch /tmp/x",
		"cat /etc/hostname `id`",
		"find / -delete",
		"sed -i 's/a/b/' x",
		"rm -rf /",
		"systemctl restart portal",
	}
	for _, cmd := range blocked {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err == nil {
			t.Errorf("expected command BLOCKED: %q", cmd)
		}
	}
}

type fakeInvestigateChan struct {
	cmds []string
}

func (f *fakeInvestigateChan) Exec(_ context.Context, cmd string, _ time.Duration) (ExecResult, error) {
	f.cmds = append(f.cmds, cmd)
	return ExecResult{Output: "secret=sk-1234567890abcdef ok", ExitCode: 0}, nil
}

func TestAllowlistInvestigator_BlocksUnsafeAndRedacts(t *testing.T) {
	ch := &fakeInvestigateChan{}
	inv := NewAllowlistInvestigator(ch, "linux", redact.NewScrubber(), []string{
		"df -h",
		"cat /etc/shadow > /tmp/pwn",
	})
	rep, err := inv.Investigate(context.Background(), "why unhealthy")
	if err != nil {
		t.Fatalf("Investigate failed: %v", err)
	}
	if len(ch.cmds) != 1 || ch.cmds[0] != "df -h" {
		t.Fatalf("expected only safe command executed, got %v", ch.cmds)
	}
	joined := strings.Join(rep.Evidence, "\n")
	if strings.Contains(joined, "sk-1234567890abcdef") {
		t.Fatalf("expected secret redacted in evidence, got:\n%s", joined)
	}
	if !strings.Contains(joined, "[BLOCKED]") {
		t.Fatalf("expected blocked command recorded in evidence, got:\n%s", joined)
	}
}
