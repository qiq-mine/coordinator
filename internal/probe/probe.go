package probe

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/inventory"
)

const (
	StatusHealthy     = "healthy"
	StatusUnhealthy   = "unhealthy"
	StatusUnreachable = "unreachable"
	StatusUnknown     = "unknown"
)

// CellReport 是单个部署格子的只读探测快照，写入 coordinator.db 的 observations 表。
type CellReport struct {
	Cell          inventory.CellKey `json:"cell"`
	Version       string            `json:"version"`
	Status        string            `json:"status"`
	WeakVerify    bool              `json:"weakVerify"`
	DiskUsedPct   int               `json:"diskUsedPct"`
	ServiceStatus string            `json:"serviceStatus"`
	Releases      []string          `json:"releases"`
	Error         string            `json:"error,omitempty"`
	CheckedAt     time.Time         `json:"checkedAt"`
}

// ChannelProvider 根据服务器提供只读探测通道（通常由 channel.Registry 实现）。
type ChannelProvider interface {
	ForServer(srv inventory.Server) (channel.Channel, error)
}

// Prober 对目标机部署格子执行只读状态探测。
type Prober struct {
	channels ChannelProvider
	timeout  time.Duration
}

// NewProber 创建一个 Prober。
func NewProber(channels ChannelProvider, timeout time.Duration) *Prober {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Prober{channels: channels, timeout: timeout}
}

// ProbeCells 批量探测多个部署格子。
func (p *Prober) ProbeCells(ctx context.Context, cells []inventory.CellView) []CellReport {
	out := make([]CellReport, len(cells))
	for i, c := range cells {
		out[i] = p.ProbeCell(ctx, c)
	}
	return out
}

// ProbeCell 对单个部署格子执行只读探测，返回版本、健康、磁盘、服务状态与版本目录列表。
func (p *Prober) ProbeCell(ctx context.Context, cell inventory.CellView) CellReport {
	report := CellReport{
		Cell:      cell.Key,
		Version:   StatusUnknown,
		Status:    StatusUnknown,
		CheckedAt: time.Now().UTC(),
	}

	if err := inventory.ValidateVersionCmd(cell.Project.Probe.VersionCmd); err != nil {
		report.Status = StatusUnknown
		report.Error = "invalid probe.versionCmd: " + err.Error()
		return report
	}

	ch, err := p.channels.ForServer(cell.Server)
	if err != nil {
		report.Status = StatusUnreachable
		report.Error = err.Error()
		return report
	}

	script := buildProbeScript(cell)
	res, err := ch.Exec(ctx, script, p.timeout)
	if err != nil {
		report.Status = StatusUnreachable
		report.Error = err.Error()
		return report
	}

	parseProbeOutput(&report, res.Output, cell)
	return report
}

func buildProbeScript(cell inventory.CellView) string {
	dir := cell.Deployment.Dir
	port := cell.Deployment.Port
	svc := cell.Deployment.Service
	healthURL := inventory.CellHealthURL(cell.Deployment, cell.Project)
	verCmd := cell.Project.Probe.VersionCmd

	if cell.Server.OS == "windows" {
		var b strings.Builder
		fmt.Fprintf(&b, "$dir = '%s'\n", strings.ReplaceAll(dir, "'", "''"))
		b.WriteString("Write-Output '---VERSION---'\n")
		if verCmd != "" {
			fmt.Fprintf(&b, "try { (%s) | Out-String } catch { 'unknown' }\n", verCmd)
		} else {
			b.WriteString("$cur = Join-Path $dir 'current'; if (Test-Path $cur) { Split-Path -Leaf (Get-Item $cur).Target } else { 'unknown' }\n")
		}
		b.WriteString("Write-Output '---DISK---'\n")
		b.WriteString("try { $d = (Get-Item $dir).PSDrive; [int](100 * $d.Used / ($d.Free + $d.Used)) } catch { '0' }\n")
		b.WriteString("Write-Output '---SERVICE---'\n")
		if svc != "" {
			fmt.Fprintf(&b, "try { (Get-Service -Name '%s').Status } catch { 'unknown' }\n", strings.ReplaceAll(svc, "'", "''"))
		} else {
			b.WriteString("'unknown'\n")
		}
		b.WriteString("Write-Output '---HEALTH---'\n")
		if healthURL != "" {
			fmt.Fprintf(&b, "try { (Invoke-WebRequest -UseBasicParsing -Uri '%s' -TimeoutSec 10).StatusCode } catch { '0' }\n", strings.ReplaceAll(healthURL, "'", "''"))
		} else if port > 0 {
			fmt.Fprintf(&b, "if (Get-NetTCPConnection -LocalPort %d -State Listen -ErrorAction SilentlyContinue) { 'PORT_UP' } else { 'PORT_DOWN' }\n", port)
		} else {
			b.WriteString("'NO_HEALTH'\n")
		}
		b.WriteString("Write-Output '---RELEASES---'\n")
		b.WriteString("$rel = Join-Path $dir 'releases'; if (Test-Path $rel) { Get-ChildItem -Directory $rel | Select-Object -ExpandProperty Name }\n")
		return b.String()
	}

	var b strings.Builder
	qDir := "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
	b.WriteString("echo '---VERSION---'\n")
	if verCmd != "" {
		fmt.Fprintf(&b, "(cd %s 2>/dev/null && %s) 2>/dev/null || echo unknown\n", qDir, verCmd)
	} else {
		fmt.Fprintf(&b, "if [ -L %s/current ]; then basename \"$(readlink %s/current)\"; elif [ -d %s/.git ]; then git -C %s describe --tags --always 2>/dev/null || git -C %s rev-parse --short HEAD 2>/dev/null || echo unknown; else echo unknown; fi\n", qDir, qDir, qDir, qDir, qDir)
	}
	b.WriteString("echo '---DISK---'\n")
	fmt.Fprintf(&b, "df -P %s 2>/dev/null | awk 'NR==2 {gsub(/%%/,\"\",$5); print $5}' || echo 0\n", qDir)
	b.WriteString("echo '---SERVICE---'\n")
	if svc != "" {
		qSvc := "'" + strings.ReplaceAll(svc, "'", `'\''`) + "'"
		fmt.Fprintf(&b, "if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then systemctl is-active %s 2>/dev/null || echo unknown; else echo unknown; fi\n", qSvc)
	} else {
		b.WriteString("echo unknown\n")
	}
	b.WriteString("echo '---HEALTH---'\n")
	if healthURL != "" {
		qURL := "'" + strings.ReplaceAll(healthURL, "'", `'\''`) + "'"
		fmt.Fprintf(&b, "curl -fsS -o /dev/null -w '%%{http_code}\\n' --max-time 10 %s 2>/dev/null || echo 0\n", qURL)
	} else if port > 0 {
		fmt.Fprintf(&b, "(ss -tln 2>/dev/null || netstat -tln 2>/dev/null) | grep -q ':%d ' && echo PORT_UP || echo PORT_DOWN\n", port)
	} else {
		b.WriteString("echo NO_HEALTH\n")
	}
	b.WriteString("echo '---RELEASES---'\n")
	fmt.Fprintf(&b, "if [ -d %s/releases ]; then find %s/releases -mindepth 1 -maxdepth 1 -type d -exec basename {} \\; ; fi\n", qDir, qDir)
	return b.String()
}

var reDigits = regexp.MustCompile(`\d+`)

func parseProbeOutput(r *CellReport, raw string, cell inventory.CellView) {
	sections := splitSections(raw)

	if v := firstNonEmptyLine(sections["VERSION"]); v != "" {
		r.Version = v
	}
	if d := reDigits.FindString(sections["DISK"]); d != "" {
		if n, err := strconv.Atoi(d); err == nil && n >= 0 && n <= 100 {
			r.DiskUsedPct = n
		}
	}
	if svc := firstNonEmptyLine(sections["SERVICE"]); svc != "" {
		r.ServiceStatus = strings.ToLower(svc)
	}
	for _, line := range strings.Split(sections["RELEASES"], "\n") {
		line = strings.TrimSpace(line)
		if line != "" && isReleaseDirName(line) {
			r.Releases = append(r.Releases, line)
		}
	}

	health := firstNonEmptyLine(sections["HEALTH"])
	if inventory.CellHealthURL(cell.Deployment, cell.Project) != "" {
		r.WeakVerify = false
		code, err := strconv.Atoi(health)
		if err == nil && code >= 200 && code < 400 {
			r.Status = StatusHealthy
		} else {
			r.Status = StatusUnhealthy
		}
		return
	}

	// 无 healthUrl：回退端口/进程检查并标记弱验证。
	r.WeakVerify = true
	switch health {
	case "PORT_UP":
		if r.ServiceStatus == "failed" || r.ServiceStatus == "inactive" || r.ServiceStatus == "stopped" {
			r.Status = StatusUnhealthy
		} else {
			r.Status = StatusHealthy
		}
	case "PORT_DOWN":
		r.Status = StatusUnhealthy
	default:
		if r.ServiceStatus == "active" || r.ServiceStatus == "running" {
			r.Status = StatusHealthy
		} else if r.ServiceStatus == "failed" || r.ServiceStatus == "inactive" || r.ServiceStatus == "stopped" {
			r.Status = StatusUnhealthy
		} else {
			r.Status = StatusUnknown
		}
	}
}

func splitSections(raw string) map[string]string {
	out := make(map[string]string)
	cur := ""
	var buf strings.Builder
	flush := func() {
		if cur != "" {
			out[cur] = strings.TrimSpace(buf.String())
		}
		buf.Reset()
	}
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if name, rest, ok := splitSectionMarker(trimmed); ok {
			if rest != "" && cur != "" {
				buf.WriteString(rest)
				buf.WriteByte('\n')
			}
			flush()
			cur = name
			continue
		}
		if cur != "" {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()
	return out
}

// splitSectionMarker 识别探测分段标记。兼容 curl -w 无尾换行时把状态码粘在下一段标记前的情况，
// 例如 "200---RELEASES---"：前缀写入当前段，标记本身开启新段。
func splitSectionMarker(trimmed string) (name, rest string, ok bool) {
	if strings.HasPrefix(trimmed, "---") && strings.HasSuffix(trimmed, "---") && len(trimmed) > 6 {
		return strings.TrimSuffix(strings.TrimPrefix(trimmed, "---"), "---"), "", true
	}
	idx := strings.Index(trimmed, "---")
	if idx <= 0 {
		return "", "", false
	}
	marker := trimmed[idx:]
	if strings.HasPrefix(marker, "---") && strings.HasSuffix(marker, "---") && len(marker) > 6 && !strings.Contains(marker[3:len(marker)-3], "-") {
		return strings.TrimSuffix(strings.TrimPrefix(marker, "---"), "---"), strings.TrimSpace(trimmed[:idx]), true
	}
	return "", "", false
}

func isReleaseDirName(name string) bool {
	lower := strings.ToLower(name)
	for _, suf := range []string{".part", ".tmp", ".tar.gz", ".tgz", ".zip", ".tar", ".gz"} {
		if strings.HasSuffix(lower, suf) {
			return false
		}
	}
	return true
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t != "" {
			return t
		}
	}
	return ""
}
