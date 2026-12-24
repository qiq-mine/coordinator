package knowledge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/redact"
)

const (
	ScopeProjects = "projects"
	ScopeServers  = "servers"

	MaxProjectEntries = 15
	MaxServerEntries  = 10
)

// Entry 描述一条已沉淀的项目或机器经验。
type Entry struct {
	Date   string `json:"date"`
	Source string `json:"source"`
	Text   string `json:"text"`
	Raw    string `json:"raw"`
}

// Store 读写清单仓库 knowledge/projects/<name>.md 与 knowledge/servers/<name>.md。
type Store struct {
	repo     *inventory.GitRepo
	scrubber *redact.Scrubber
	now      func() time.Time
}

// NewStore 创建经验沉淀 Store。
func NewStore(repo *inventory.GitRepo, scrubber *redact.Scrubber) *Store {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	return &Store{
		repo:     repo,
		scrubber: scrubber,
		now:      time.Now,
	}
}

func validateTarget(scope, name string) (string, error) {
	switch scope {
	case ScopeProjects, ScopeServers:
	default:
		return "", fmt.Errorf("invalid knowledge scope %q (want projects|servers)", scope)
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid knowledge name %q", name)
	}
	return filepath.ToSlash(filepath.Join("knowledge", scope, name+".md")), nil
}

// Append 将一条脱敏后的经验以 "YYYY-MM-DD [source] 内容" 格式追加并提交推送到清单仓库。
func (s *Store) Append(ctx context.Context, scope, name, text, source string) error {
	if s.repo == nil {
		return fmt.Errorf("inventory git repo not configured")
	}
	rel, err := validateTarget(scope, name)
	if err != nil {
		return err
	}
	cleanText := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", " "), "\n", " "))
	cleanText = s.scrubber.Scrub(cleanText)
	if cleanText == "" {
		return fmt.Errorf("knowledge entry text is empty")
	}
	source = strings.TrimSpace(source)
	if source == "" {
		source = "manual"
	}
	source = strings.ReplaceAll(strings.ReplaceAll(source, "[", ""), "]", "")

	line := fmt.Sprintf("%s [%s] %s\n", s.now().UTC().Format("2006-01-02"), source, cleanText)

	existing, err := s.repo.ReadFile(rel)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read knowledge file: %w", err)
	}
	var updated strings.Builder
	updated.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		updated.WriteByte('\n')
	}
	updated.WriteString(line)

	msg := fmt.Sprintf("chore(knowledge): append %s/%s (%s)", scope, name, source)
	return s.repo.CommitAndPush(ctx, map[string][]byte{rel: []byte(updated.String())}, msg)
}

var reEntry = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\s+\[([^\]]+)\]\s+(.*)$`)

// ReadRecent 返回指定项目或机器最近 limit 条经验（文件不存在时返回空切片）。
func (s *Store) ReadRecent(scope, name string, limit int) ([]Entry, error) {
	if s.repo == nil {
		return []Entry{}, nil
	}
	rel, err := validateTarget(scope, name)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		if scope == ScopeProjects {
			limit = MaxProjectEntries
		} else {
			limit = MaxServerEntries
		}
	}
	data, err := s.repo.ReadFile(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return []Entry{}, nil
		}
		return nil, err
	}
	var entries []Entry
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		e := Entry{Raw: line, Text: line}
		if m := reEntry.FindStringSubmatch(line); len(m) == 4 {
			e.Date = m[1]
			e.Source = m[2]
			e.Text = m[3]
		}
		entries = append(entries, e)
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, nil
}

// FormatContext 组装供规划、诊断与验证判定智能体注入的经验上下文（项目最近 15 条，每台机器最近 10 条）。
func (s *Store) FormatContext(project string, servers []string) string {
	if s == nil {
		return ""
	}
	var sb strings.Builder
	if project != "" {
		if entries, err := s.ReadRecent(ScopeProjects, project, MaxProjectEntries); err == nil && len(entries) > 0 {
			fmt.Fprintf(&sb, "项目 %s 最近经验（最多 %d 条）：\n", project, MaxProjectEntries)
			for _, e := range entries {
				sb.WriteString("- " + e.Raw + "\n")
			}
		}
	}
	seen := map[string]bool{}
	for _, srv := range servers {
		if srv == "" || seen[srv] {
			continue
		}
		seen[srv] = true
		if entries, err := s.ReadRecent(ScopeServers, srv, MaxServerEntries); err == nil && len(entries) > 0 {
			fmt.Fprintf(&sb, "机器 %s 最近经验（最多 %d 条）：\n", srv, MaxServerEntries)
			for _, e := range entries {
				sb.WriteString("- " + e.Raw + "\n")
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// ShouldRecordDurationAnomaly 判断执行成功时的耗时偏差是否显著（偏差 > 30% 且 > 60 秒）。
func ShouldRecordDurationAnomaly(actual, estimated time.Duration) bool {
	if estimated <= 0 {
		return false
	}
	diff := actual - estimated
	if diff < 0 {
		diff = -diff
	}
	return diff > 60*time.Second && float64(diff)/float64(estimated) > 0.30
}

// ExecutorHooks 返回接入 executor.Engine.SetHooks 的经验自动沉淀钩子：
// - 常规无异常成功绝不产生 Git 提交；
// - 成功但耗时偏差 > 30% 且 > 60 秒时记录一条；
// - 停下 / 回滚 / 失败时记录原因与阶段。
func (s *Store) ExecutorHooks() executor.Hooks {
	return executor.Hooks{
		OnSucceeded: func(ctx context.Context, p *plan.Plan, duration time.Duration) {
			if p == nil || !ShouldRecordDurationAnomaly(duration, p.Impact.EstimatedDuration) {
				return
			}
			note := fmt.Sprintf("执行成功但耗时偏差显著：预估 %s，实际 %s",
				p.Impact.EstimatedDuration.Round(time.Second), duration.Round(time.Second))
			_ = s.Append(ctx, ScopeProjects, p.Project, note, p.ID)
		},
		OnHalted: func(ctx context.Context, p *plan.Plan, phase, reason string) {
			if p == nil {
				return
			}
			note := fmt.Sprintf("执行停下（阶段 %s）：%s", phase, reason)
			_ = s.Append(ctx, ScopeProjects, p.Project, note, p.ID)
		},
		OnFailed: func(ctx context.Context, p *plan.Plan, phase, reason string) {
			if p == nil {
				return
			}
			note := fmt.Sprintf("执行失败/回滚失败（阶段 %s）：%s", phase, reason)
			_ = s.Append(ctx, ScopeProjects, p.Project, note, p.ID)
		},
	}
}
