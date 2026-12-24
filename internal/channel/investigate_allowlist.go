package channel

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/redact"
)

var (
	// 拒绝常见命令拼接、重定向、命令替换与反引号。
	reShellMeta = regexp.MustCompile(`[;&|` + "`" + `><\r\n]|\$\(`)

	linuxReadOnlyPrefixes = []string{
		"systemctl status ",
		"systemctl is-active ",
		"journalctl ",
		"tail ",
		"head ",
		"cat ",
		"ls ",
		"df ",
		"du ",
		"ps ",
		"ss ",
		"netstat ",
		"readlink ",
		"uname",
		"uptime",
		"free",
	}

	windowsReadOnlyPrefixes = []string{
		"Get-Service",
		"Get-Process",
		"Get-Content",
		"Get-Item",
		"Get-ChildItem",
		"Get-NetTCPConnection",
		"Get-EventLog",
		"Get-WinEvent",
	}

	reDangerousFlags = regexp.MustCompile(`(?i)\b(sed\s+.*-i|find\s+.*-delete|rm\s+|mv\s+|cp\s+|chmod\s+|chown\s+|kill\s+|pkill\s+|systemctl\s+(restart|stop|start|enable|disable)|Remove-Item|Set-Content|Add-Content|Restart-Service|Stop-Service|Start-Service)\b`)
)

// ValidateReadOnlyCommand 硬校验一条只读排查命令是否符合白名单。
func ValidateReadOnlyCommand(cmd, osName string) error {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return fmt.Errorf("empty command")
	}
	if reShellMeta.MatchString(trimmed) {
		return fmt.Errorf("command contains forbidden shell metacharacters: %q", trimmed)
	}
	if reDangerousFlags.MatchString(trimmed) {
		return fmt.Errorf("command contains forbidden mutating operation: %q", trimmed)
	}

	prefixes := linuxReadOnlyPrefixes
	if osName == "windows" {
		prefixes = windowsReadOnlyPrefixes
	}
	for _, p := range prefixes {
		if strings.HasPrefix(trimmed, p) {
			return nil
		}
	}
	return fmt.Errorf("command not in %s read-only allowlist: %q", osName, trimmed)
}

// AllowlistInvestigator 通过协调端硬校验的只读命令白名单进行现场排查。
type AllowlistInvestigator struct {
	ch       Channel
	osName   string
	scrubber *redact.Scrubber
	commands []string
}

// NewAllowlistInvestigator 创建一个只读白名单排查器。
func NewAllowlistInvestigator(ch Channel, osName string, scrubber *redact.Scrubber, commands []string) *AllowlistInvestigator {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if len(commands) == 0 {
		if osName == "windows" {
			commands = []string{"Get-Service", "Get-Process | Select-Object -First 20"}
			// 默认命令必须通过自身白名单（不含管道）
			commands = []string{"Get-Service", "Get-NetTCPConnection"}
		} else {
			commands = []string{"uptime", "free -m", "df -h", "ss -tulpn"}
		}
	}
	return &AllowlistInvestigator{
		ch:       ch,
		osName:   osName,
		scrubber: scrubber,
		commands: commands,
	}
}

func (a *AllowlistInvestigator) Investigate(ctx context.Context, question string) (Report, error) {
	report := Report{
		Mode:    "allowlist",
		Summary: fmt.Sprintf("read-only allowlist investigation for: %s", a.scrubber.Scrub(question)),
	}
	for _, cmd := range a.commands {
		if err := ValidateReadOnlyCommand(cmd, a.osName); err != nil {
			report.Evidence = append(report.Evidence, fmt.Sprintf("[BLOCKED] %s: %v", cmd, err))
			continue
		}
		res, err := a.ch.Exec(ctx, cmd, 15*time.Second)
		if err != nil {
			report.Evidence = append(report.Evidence, fmt.Sprintf("[ERR] %s: %s", cmd, a.scrubber.Scrub(err.Error())))
			continue
		}
		out := redact.TailLines(a.scrubber.Scrub(res.Output), 40, 4096)
		report.Evidence = append(report.Evidence, fmt.Sprintf("$ %s (rc=%d)\n%s", cmd, res.ExitCode, out))
	}
	return report, nil
}
