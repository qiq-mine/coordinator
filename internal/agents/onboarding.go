package agents

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

func (r *Runtime) missingRunbookOS(project string) []string {
	if r.inv == nil {
		return nil
	}
	seen := map[string]bool{}
	var missing []string
	for _, cell := range r.inv.CellsForProject(project) {
		osName := cell.Server.OS
		if osName == "" || seen[osName] {
			continue
		}
		seen[osName] = true
		if r.rb == nil {
			missing = append(missing, osName)
			continue
		}
		if _, err := r.rb.Load(project, osName); err != nil {
			missing = append(missing, osName)
		}
	}
	return missing
}

func (r *Runtime) similarRunbooks(project string) string {
	if r.inv == nil || r.inv.Current() == nil || r.readOnly == nil {
		return ""
	}
	var projType string
	for _, p := range r.inv.Current().Projects {
		if p.Name == project {
			projType = p.Type
			break
		}
	}
	if projType == "" {
		return ""
	}
	var parts []string
	for _, other := range r.readOnly.ListSimilarProjects(projType) {
		if other.Name == project {
			continue
		}
		for _, cell := range r.inv.CellsForProject(other.Name) {
			raw, err := r.readOnly.ReadRunbook(other.Name, cell.Server.OS)
			if err != nil || strings.TrimSpace(raw) == "" {
				continue
			}
			parts = append(parts, "同类项目 "+other.Name+"：\n"+clipPrompt(raw, maxPromptRunbookBytes))
			break
		}
	}
	return clipPrompt(strings.Join(parts, "\n\n"), maxPromptRunbookTotalBytes)
}

// EnsureOnboardingDraft 在项目缺少任一目标 OS 手册时：参考已有探测和同类手册、起草并通过 Parse/LintSafety。
func (r *Runtime) EnsureOnboardingDraft(ctx context.Context, intent plan.Intent, probeText string) (plan.Intent, error) {
	if intent.Project == "" || len(r.missingRunbookOS(intent.Project)) == 0 {
		// 已有手册时，模型常会顺手塞一份无法解析的草稿；丢掉它，继续复用仓库里的手册。
		if strings.TrimSpace(intent.RunbookDraft) != "" {
			if err := validateOnboardingDraft(intent.RunbookDraft, r.osNamesForProject(intent.Project)); err != nil {
				intent.RunbookDraft = ""
			}
		}
		return intent, nil
	}
	if strings.TrimSpace(intent.RunbookDraft) != "" {
		if err := validateOnboardingDraft(intent.RunbookDraft, r.osNamesForProject(intent.Project)); err == nil {
			intent = r.annotateWeakVerify(intent)
			return intent, nil
		}
	}
	if r.model == nil {
		return intent, fmt.Errorf("首次接入需要模型起草部署手册")
	}

	if strings.TrimSpace(probeText) == "" && r.readOnly != nil {
		if reps, err := r.readOnly.ProbeCells(ctx, intent.Project, nil); err == nil {
			probeText = formatProbeReports(intent.Project, reps)
		}
	}
	similar := r.similarRunbooks(intent.Project)
	sys := "你是首次接入助手。根据只读探测和同类项目手册起草部署手册 Markdown。" +
		"必须包含唯一代码块，开头必须是 ```yaml coordinator-runbook 。" +
		"代码块内 os 必须是映射，例如 os.linux.deploy/verify/rollback，不能写成 os: linux。" +
		"使用 {{dir}}/releases/<version>/ 与 {{dir}}/current。部署第一步记录 previous.{{planID}}。下载必须校验 sha256。回滚只切回 previous。"
	user := "项目：" + intent.Project + "\n版本：" + intent.Version + "\n\n只读探测结果：\n" + probeText
	if similar != "" {
		user += "\n\n同类项目手册：\n" + similar
	} else {
		user += "\n\n同类项目手册：无"
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		reply, err := r.model.Complete(ctx, sys, user)
		if err != nil {
			return intent, err
		}
		draft := strings.TrimSpace(reply)
		if err := validateOnboardingDraft(draft, r.osNamesForProject(intent.Project)); err != nil {
			lastErr = err
			user += "\n\n上一稿无法通过解析或安全检查：" + err.Error() + "\n请重新起草。"
			continue
		}
		intent.RunbookDraft = draft
		return r.annotateWeakVerify(intent), nil
	}
	return intent, fmt.Errorf("首次接入起草手册失败: %v", lastErr)
}

func (r *Runtime) osNamesForProject(project string) []string {
	seen := map[string]bool{}
	var out []string
	if r.inv == nil {
		return []string{"linux"}
	}
	for _, cell := range r.inv.CellsForProject(project) {
		if cell.Server.OS != "" && !seen[cell.Server.OS] {
			seen[cell.Server.OS] = true
			out = append(out, cell.Server.OS)
		}
	}
	if len(out) == 0 {
		return []string{"linux"}
	}
	return out
}

func validateOnboardingDraft(markdown string, osNames []string) error {
	for _, osName := range osNames {
		doc, err := runbook.Parse(markdown, osName)
		if err != nil {
			return err
		}
		if runbook.HasErrors(runbook.LintSafety(doc.Spec, osName)) {
			return fmt.Errorf("runbook.LintSafety blocked draft for %s", osName)
		}
	}
	return nil
}

func (r *Runtime) annotateWeakVerify(intent plan.Intent) plan.Intent {
	if r.inv == nil || r.inv.Current() == nil {
		return intent
	}
	for _, p := range r.inv.Current().Projects {
		if p.Name != intent.Project {
			continue
		}
		weak := strings.TrimSpace(p.HealthURL) == ""
		if inv := r.inv.Current(); inv != nil {
			for _, d := range inv.Deployments {
				if d.Project != p.Name {
					continue
				}
				if inventory.CellHealthURL(d, p) == "" {
					weak = true
					break
				}
				weak = false
			}
		}
		if weak {
			found := false
			for _, u := range intent.Uncertainties {
				if strings.Contains(u, "验证依据较弱") {
					found = true
					break
				}
			}
			if !found {
				intent.Uncertainties = append(intent.Uncertainties, "验证依据较弱")
			}
		}
		break
	}
	return intent
}
