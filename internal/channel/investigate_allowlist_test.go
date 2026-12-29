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

func TestValidateReadOnlyCommand_StrictArgvAndPathPolicy(t *testing.T) {
	allowed := []struct {
		cmd string
		os  string
	}{
		{"journalctl -u portal -n 100 --no-pager", "linux"},
		{"journalctl --unit=portal --lines=50 -o short", "linux"},
		{"cat /var/log/portal.log", "linux"},
		{"cat /srv/portal/VERSION", "linux"},
		{"head -n 20 /var/log/portal.log", "linux"},
		{"ls -la /srv/portal", "linux"},
		{"du -sh /srv/portal", "linux"},
		{"df -P /srv/portal", "linux"},
		{"ps aux", "linux"},
		{"netstat -tlnp", "linux"},
		{"uptime", "linux"},
		{"free -m", "linux"},
		{"Get-Content C:\\logs\\portal.log", "windows"},
		{"Get-Service -Name portal -Status Running", "windows"},
		{"Get-NetTCPConnection -LocalPort 8080 -State Listen", "windows"},
		{"Get-ChildItem -Recurse C:\\srv\\portal", "windows"},
	}
	for _, tc := range allowed {
		if err := ValidateReadOnlyCommand(tc.cmd, tc.os); err != nil {
			t.Errorf("expected %s command allowed: %q, got err: %v", tc.os, tc.cmd, err)
		}
	}

	blocked := []struct {
		cmd string
		os  string
	}{
		{"cat $HOME/.ssh/id_rsa", "linux"},
		{"cat ${HOME}/.ssh/id_rsa", "linux"},
		{"cat $IFS/etc/shadow", "linux"},
		{"cat $(echo /etc/shadow)", "linux"},
		{"cat `echo /etc/shadow`", "linux"},
		{"cat /etc/shadow", "linux"},
		{"cat /var/log/../etc/shadow", "linux"},
		{"tail -f /var/log/portal.log", "linux"},
		{"tail -n 10 /root/.bash_history", "linux"},
		{"head -c 10 /etc/passwd", "linux"},
		{"cat /var/log/a?/secret", "linux"},
		{"cat \"/var/log/portal.log\"", "linux"},
		{"cat '/var/log/portal.log'", "linux"},
		{"journalctl --vacuum-size=1M", "linux"},
		{"journalctl --vacuum-time=1s", "linux"},
		{"journalctl --vacuum-files=1", "linux"},
		{"journalctl --rotate", "linux"},
		{"journalctl --flush", "linux"},
		{"journalctl --sync", "linux"},
		{"journalctl -u portal --unknown", "linux"},
		{"unameevil", "linux"},
		{"systemctl status", "linux"},
		{"systemctl status portal; id", "linux"},
		{"readlink /etc/shadow", "linux"},
		{"free $IFS", "linux"},
		{"Get-Content C:\\Windows\\System32\\config\\SAM", "windows"},
		{"Get-Content C:\\Users\\admin\\.ssh\\id_rsa", "windows"},
		{"Get-Content C:\\logs\\..\\Windows\\win.ini", "windows"},
		{"Get-Content C:\\logs\\*.log", "windows"},
		{"Get-Content 'C:\\logs\\portal.log'", "windows"},
		{"Get-Service $env:PATH", "windows"},
		{"Get-Service portal | Out-File C:\\logs\\x", "windows"},
		{"Get-Service (whoami)", "windows"},
		{"Get-Service {whoami}", "windows"},
		{"Get-Process -ComputerName evil", "windows"},
		{"Get-Service", "darwin"},
	}
	for _, tc := range blocked {
		if err := ValidateReadOnlyCommand(tc.cmd, tc.os); err == nil {
			t.Errorf("expected %s command BLOCKED: %q", tc.os, tc.cmd)
		}
	}
}

func TestValidateReadOnlyCommand_R1ProcessNetworkArgAllowlist(t *testing.T) {
	allowed := []string{
		"ps aux",
		"ps -ef",
		"ps -eo pid,stat,command",
		"ps -p 1234 -o pid,cmd",
		"ps -ef --forest",
		"ss -tulpn",
		"ss -lntp",
		"ss -tan",
		"ss -s",
		"ss -p -t -a",
		"ss state established",
		"ss -A tcp -l",
		"netstat -tulpn",
		"netstat -an",
		"netstat -rn",
	}
	for _, cmd := range allowed {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err != nil {
			t.Errorf("expected read-only command allowed: %q, got %v", cmd, err)
		}
	}
	blocked := []string{
		"ss --kill state established",
		"ss -K dst 10.0.0.1",
		"ss -tK dst 10.0.0.1",
		"ss -Ktn state established",
		"ss --kill",
		"ps --kill 1234",
		"ps -K 1234",
		"netstat -K",
		"netstat --kill",
	}
	for _, cmd := range blocked {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err == nil {
			t.Errorf("expected destructive/unknown command blocked: %q", cmd)
		}
	}
}

func TestValidateReadOnlyCommand_R8SymlinkFlagsAndSensitiveFilenames(t *testing.T) {
	for _, cmd := range []string{
		"ls -la /srv/portal",
		"ls -lah /srv/portal",
		"du -sh /srv/portal",
		"cat /srv/portal/VERSION",
		"head -n 20 /var/log/portal.log",
		"Get-Content C:\\logs\\portal.log",
		"Get-ChildItem C:\\srv\\portal",
	} {
		osName := "linux"
		if strings.HasPrefix(cmd, "Get-") {
			osName = "windows"
		}
		if err := ValidateReadOnlyCommand(cmd, osName); err != nil {
			t.Errorf("expected read-only command allowed: %q, got %v", cmd, err)
		}
	}

	blocked := []struct {
		cmd string
		os  string
	}{
		{"ls -L /srv/portal", "linux"},
		{"ls -lL /srv/portal", "linux"},
		{"ls --dereference /srv/portal", "linux"},
		{"du -L -sh /srv/portal", "linux"},
		{"du --dereference -sh /srv/portal", "linux"},
		{"cat /opt/app/.env", "linux"},
		{"cat /srv/portal/.env.production", "linux"},
		{"cat /srv/portal/id_rsa", "linux"},
		{"cat /srv/portal/id_ed25519.pub", "linux"},
		{"cat /srv/portal/server.key", "linux"},
		{"cat /opt/app/private.pem", "linux"},
		{"cat /opt/app/credentials.json", "linux"},
		{"head -n 10 /srv/portal/.netrc", "linux"},
		{"ls /srv/portal/.ssh", "linux"},
		{"ls /opt/app/.ssh/id_ed25519", "linux"},
		{"Get-Content C:\\srv\\portal\\.env", "windows"},
		{"Get-Content C:\\portal\\.env.local", "windows"},
		{"Get-Content C:\\portal\\id_rsa", "windows"},
		{"Get-Content C:\\logs\\server.pem", "windows"},
		{"Get-ChildItem C:\\srv\\portal\\.ssh", "windows"},
		{"Get-Content C:\\portal\\credentials.json", "windows"},
	}
	for _, tc := range blocked {
		if err := ValidateReadOnlyCommand(tc.cmd, tc.os); err == nil {
			t.Errorf("expected %s command blocked: %q", tc.os, tc.cmd)
		}
	}
}

func TestValidateReadOnlyCommand_MinorRejectUnboundedSampling(t *testing.T) {
	allowed := []string{
		"journalctl -u portal -n 100 --no-pager",
		"journalctl --unit=portal --lines=20",
		"free -m",
		"free -c 1",
		"free --count 3",
	}
	for _, cmd := range allowed {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err != nil {
			t.Errorf("expected bounded read-only command allowed: %q, got %v", cmd, err)
		}
	}
	blocked := []string{
		"journalctl -f",
		"journalctl --follow",
		"journalctl -u portal -f",
		"journalctl --follow --unit portal",
		"free -s 1",
		"free --seconds 1",
		"free --seconds=1",
		"free -s1",
	}
	for _, cmd := range blocked {
		if err := ValidateReadOnlyCommand(cmd, "linux"); err == nil {
			t.Errorf("expected unbounded command blocked: %q", cmd)
		}
	}
}

func TestValidateReadOnlyCommand_S5LsHAndSensitiveVariantsAndBounds(t *testing.T) {
	allowed := []struct {
		cmd string
		os  string
	}{
		{"ls -la /srv/portal", "linux"},
		{"ls -Ahl /srv/portal", "linux"},
		{"df -H /srv/portal", "linux"},
		{"cat /srv/portal/portal.log", "linux"},
		{"cat /opt/app/app.conf", "linux"},
		{"head -n 20 /srv/portal/config.json", "linux"},
		{"Get-Content C:\\logs\\portal.log", "windows"},
		{"Get-Content C:\\srv\\portal\\app.conf", "windows"},
		{"journalctl -u portal -n 20", "linux"},
		{"free -c 1", "linux"},
		{"free -c 100", "linux"},
	}
	for _, tc := range allowed {
		if err := ValidateReadOnlyCommand(tc.cmd, tc.os); err != nil {
			t.Errorf("expected %s command allowed: %q, got %v", tc.os, tc.cmd, err)
		}
	}
	blocked := []struct {
		cmd string
		os  string
	}{
		{"ls -H /srv/portal", "linux"},
		{"ls -lH /srv/portal", "linux"},
		{"ls -AHl /srv/portal", "linux"},
		{"cat /opt/app/prod.env", "linux"},
		{"cat /srv/portal/app.env", "linux"},
		{"cat /opt/app/.envrc", "linux"},
		{"cat /srv/portal/secret.json", "linux"},
		{"cat /srv/portal/secrets.txt", "linux"},
		{"cat /srv/portal/token.txt", "linux"},
		{"cat /srv/portal/tokens.json", "linux"},
		{"cat /srv/portal/password.txt", "linux"},
		{"cat /srv/portal/id_rsa", "linux"},
		{"cat /srv/portal/id_rsa.pub", "linux"},
		{"cat /srv/portal/id_rsa_backup", "linux"},
		{"Get-Content C:\\logs\\prod.env", "windows"},
		{"Get-Content C:\\srv\\portal\\.envrc", "windows"},
		{"Get-ChildItem C:\\srv\\portal\\id_rsa_backup", "windows"},
		{"journalctl -u portal", "linux"},
		{"journalctl --unit=portal --no-pager", "linux"},
		{"journalctl --since today", "linux"},
		{"free -c 0", "linux"},
		{"free -c 101", "linux"},
		{"free -c 99999", "linux"},
	}
	for _, tc := range blocked {
		if err := ValidateReadOnlyCommand(tc.cmd, tc.os); err == nil {
			t.Errorf("expected %s command blocked: %q", tc.os, tc.cmd)
		}
	}
}
