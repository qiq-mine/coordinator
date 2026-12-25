package agents

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/tools"
)

const (
	maxPromptProjects            = 40
	maxPromptServers             = 40
	maxPromptCells               = 80
	maxPromptRunbookBytes        = 4096
	maxPromptRunbookTotalBytes   = 12288
	maxPromptSessionMessageBytes = 800
	maxPromptSessionTotalBytes   = 8192
	maxPromptProbeBytes          = 4096
)

func clipPrompt(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + "\n…(已截断)"
}

// inventorySummaryForPrompt 返回给规划模型看的清单摘要（项目、机器、格子），不含凭据引用。
func (r *Runtime) inventorySummaryForPrompt() string {
	if r.inv == nil || r.inv.Current() == nil {
		return ""
	}
	inv := r.inv.Current()
	var b strings.Builder
	b.WriteString("项目：\n")
	for i, p := range inv.Projects {
		if i >= maxPromptProjects {
			fmt.Fprintf(&b, "- …其余 %d 个项目已省略\n", len(inv.Projects)-maxPromptProjects)
			break
		}
		b.WriteString("- ")
		b.WriteString(p.Name)
		b.WriteString(" type=")
		b.WriteString(p.Type)
		b.WriteString(" verify=")
		b.WriteString(p.Verify)
		if p.HealthURL != "" {
			b.WriteString(" healthUrl=")
			b.WriteString(p.HealthURL)
		} else {
			b.WriteString(" healthUrl=(无，验证依据较弱)")
		}
		if len(p.DependsOn) > 0 {
			b.WriteString(" dependsOn=")
			b.WriteString(strings.Join(p.DependsOn, ","))
		}
		b.WriteByte('\n')
	}
	b.WriteString("服务器：\n")
	for i, s := range inv.Servers {
		if i >= maxPromptServers {
			fmt.Fprintf(&b, "- …其余 %d 台机器已省略\n", len(inv.Servers)-maxPromptServers)
			break
		}
		b.WriteString("- ")
		b.WriteString(s.Name)
		b.WriteString(" os=")
		b.WriteString(s.OS)
		b.WriteString(" access=")
		b.WriteString(s.Access.Type)
		if len(s.Tags) > 0 {
			b.WriteString(" tags=")
			b.WriteString(strings.Join(s.Tags, ","))
		}
		b.WriteByte('\n')
	}
	b.WriteString("部署格子：\n")
	for i, d := range inv.Deployments {
		if i >= maxPromptCells {
			fmt.Fprintf(&b, "- …其余 %d 个格子已省略\n", len(inv.Deployments)-maxPromptCells)
			break
		}
		b.WriteString("- ")
		b.WriteString(d.Project)
		b.WriteByte('@')
		b.WriteString(d.Server)
		b.WriteString(" dir=")
		b.WriteString(d.Dir)
		if d.Service != "" {
			b.WriteString(" service=")
			b.WriteString(d.Service)
		}
		b.WriteByte('\n')
	}
	if r.scrubber != nil {
		return r.scrubber.Scrub(b.String())
	}
	return b.String()
}

func (r *Runtime) appendInventoryContext(prompt string) string {
	sum := r.inventorySummaryForPrompt()
	if sum == "" {
		return prompt
	}
	return prompt + "\n\n当前清单摘要：\n" + sum
}

func (r *Runtime) projectsMentioned(message string) []string {
	if r.inv == nil || r.inv.Current() == nil {
		return nil
	}
	inv := r.inv.Current()
	var names []string
	seen := map[string]bool{}
	for _, proj := range inv.Projects {
		if proj.Name != "" && strings.Contains(message, proj.Name) && !seen[proj.Name] {
			seen[proj.Name] = true
			names = append(names, proj.Name)
		}
	}
	if len(names) == 0 && len(inv.Projects) == 1 {
		names = append(names, inv.Projects[0].Name)
	}
	return names
}

func reportsForProject(probes map[inventory.CellKey]probe.CellReport, project string) []probe.CellReport {
	var reps []probe.CellReport
	for _, rep := range probes {
		if rep.Cell.Project == project {
			reps = append(reps, rep)
		}
	}
	return reps
}

func formatProbeReports(project string, reps []probe.CellReport) string {
	if len(reps) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "项目 %s：\n", project)
	for _, rep := range reps {
		fmt.Fprintf(&b, "- %s version=%s status=%s disk=%d%% service=%s weakVerify=%v",
			rep.Cell, rep.Version, rep.Status, rep.DiskUsedPct, rep.ServiceStatus, rep.WeakVerify)
		if len(rep.Releases) > 0 {
			fmt.Fprintf(&b, " releases=%s", strings.Join(rep.Releases, ","))
		}
		if rep.Error != "" {
			fmt.Fprintf(&b, " error=%s", rep.Error)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// cachedProbeSummaryForPrompt 用最近一次观测快照，不发起真实探测。
func (r *Runtime) cachedProbeSummaryForPrompt(ctx context.Context, message string) string {
	if r.readOnly == nil {
		return ""
	}
	latest, err := r.readOnly.QueryObservations(ctx)
	if err != nil || len(latest) == 0 {
		return ""
	}
	var parts []string
	for _, project := range r.projectsMentioned(message) {
		var reps []probe.CellReport
		for _, rep := range latest {
			if rep.Cell.Project == project {
				reps = append(reps, rep)
			}
		}
		if text := formatProbeReports(project, reps); text != "" {
			parts = append(parts, text)
		}
	}
	out := clipPrompt(strings.Join(parts, "\n"), maxPromptProbeBytes)
	if r.scrubber != nil {
		return r.scrubber.Scrub(out)
	}
	return out
}

// liveProbeSummaryForPrompt 对消息相关项目做真实只读探测。
func (r *Runtime) liveProbeSummaryForPrompt(ctx context.Context, message string, cache *tools.ProbeCache) string {
	if r.readOnly == nil {
		return ""
	}
	var parts []string
	for _, project := range r.projectsMentioned(message) {
		reps, err := r.readOnly.ProbeCells(ctx, project, cache)
		if err != nil || len(reps) == 0 {
			continue
		}
		if text := formatProbeReports(project, reps); text != "" {
			parts = append(parts, text)
		}
	}
	out := clipPrompt(strings.Join(parts, "\n"), maxPromptProbeBytes)
	if r.scrubber != nil {
		return r.scrubber.Scrub(out)
	}
	return out
}

func (r *Runtime) appendLiveProbeContext(ctx context.Context, prompt, message string, cache *tools.ProbeCache) string {
	sum := r.liveProbeSummaryForPrompt(ctx, message, cache)
	if strings.TrimSpace(sum) == "" {
		return prompt
	}
	return prompt + "\n\n只读探测结果：\n" + sum
}

func (r *Runtime) runbookSummaryForPrompt(message string) string {
	if r.readOnly == nil || r.inv == nil || r.inv.Current() == nil {
		return ""
	}
	var parts []string
	for _, project := range r.projectsMentioned(message) {
		seenOS := map[string]bool{}
		for _, cell := range r.inv.CellsForProject(project) {
			osName := cell.Server.OS
			if osName == "" || seenOS[osName] {
				continue
			}
			seenOS[osName] = true
			raw, err := r.readOnly.ReadRunbook(project, osName)
			if err != nil || strings.TrimSpace(raw) == "" {
				continue
			}
			parts = append(parts, "项目 "+project+" / "+osName+"：\n"+clipPrompt(raw, maxPromptRunbookBytes))
		}
	}
	out := clipPrompt(strings.Join(parts, "\n\n"), maxPromptRunbookTotalBytes)
	if r.scrubber != nil {
		return r.scrubber.Scrub(out)
	}
	return out
}

func (r *Runtime) appendRunbookContext(prompt, message string) string {
	sum := r.runbookSummaryForPrompt(message)
	if strings.TrimSpace(sum) == "" {
		return prompt
	}
	return prompt + "\n\n已有部署手册：\n" + sum
}

// completeChatReply 优先走流式接口。普通文本按增量 emit text；疑似规划 JSON 先缓冲，避免把 JSON 刷到对话流。
func (r *Runtime) completeChatReply(ctx context.Context, sysPrompt, userPrompt string, emit func(StreamEvent)) (string, bool, error) {
	sm, ok := r.model.(StreamingChatModel)
	if !ok {
		reply, err := r.model.Complete(ctx, sysPrompt, userPrompt)
		return reply, false, err
	}
	var buf strings.Builder
	decided := false
	maybePlan := false
	emitted := false
	full, err := sm.Stream(ctx, sysPrompt, userPrompt, func(delta string) error {
		buf.WriteString(delta)
		if !decided {
			trim := strings.TrimSpace(buf.String())
			if trim == "" {
				return nil
			}
			decided = true
			maybePlan = strings.HasPrefix(trim, "{") || strings.HasPrefix(trim, "```")
			if maybePlan {
				return nil
			}
			emit(StreamEvent{Type: "text", Text: r.scrubber.Scrub(buf.String())})
			emitted = true
			return nil
		}
		if maybePlan {
			return nil
		}
		emit(StreamEvent{Type: "text", Text: r.scrubber.Scrub(delta)})
		emitted = true
		return nil
	})
	if err != nil {
		return full, emitted, err
	}
	if maybePlan {
		return full, false, nil
	}
	return full, emitted, nil
}

func (r *Runtime) sessionHistoryPrompt(ctx context.Context, sessionID string) string {
	if r.sessions == nil {
		return ""
	}
	msgs, err := r.sessions.Recent(ctx, sessionID, maxSessionMessages)
	if err != nil || len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("会话历史：\n")
	for _, m := range msgs {
		b.WriteString(m.Role)
		b.WriteString(": ")
		b.WriteString(clipPrompt(m.Content, maxPromptSessionMessageBytes))
		b.WriteByte('\n')
	}
	out := clipPrompt(b.String(), maxPromptSessionTotalBytes)
	if r.scrubber != nil {
		return r.scrubber.Scrub(out)
	}
	return out
}
