package plan

import (
	"slices"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

const MaxBasisAge = 10 * time.Minute

// Validate 执行 design §6.3 全部校验规则。返回值非空时计划不得进入 pending_approval。
func Validate(p *Plan, inv *inventory.Inventory, depReports map[string][]probe.CellReport, now time.Time) []ValidationError {
	var errs []ValidationError
	add := func(field, msg string) {
		errs = append(errs, ValidationError{Field: field, Message: msg})
	}
	if p == nil || inv == nil {
		add("plan", "plan or inventory is nil")
		return errs
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var proj inventory.Project
	foundProj := false
	for _, item := range inv.Projects {
		if item.Name == p.Project {
			proj = item
			foundProj = true
			break
		}
	}
	if !foundProj {
		add("project", "project not found in inventory")
		return errs
	}

	if len(p.Waves) == 0 {
		add("waves", "at least one wave is required")
	}

	// 1. 产物与现场构建约束
	if proj.Build.Where == "target" {
		if !containsAny(p.Risks, "正式机", "现场构建", "target") {
			add("risks", "build.where=target 必须在 Risks 中写明在正式机现场构建的风险")
		}
	} else {
		if p.Artifact == nil {
			add("artifact", "需要分发产物的计划必须包含 Artifact（url、sha256、size）")
		} else if err := artifact.ValidateMeta(*p.Artifact); err != nil {
			add("artifact", err.Error())
		}
	}

	// 2. 无 healthUrl 必须说明弱验证（项目级可被 deployment.healthUrl 覆盖）
	if planHasWeakHealth(p, inv, proj) {
		if !containsAny(p.Uncertainties, "验证依据较弱") {
			add("uncertainties", "未配置 healthUrl 的项目必须在 Uncertainties 中包含「验证依据较弱」说明")
		}
	}

	// 3. 影响预估、风险、不确定
	if p.Impact.EstimatedDuration <= 0 {
		add("impact.estimatedDuration", "预估时长必须大于 0")
	}
	if len(p.Risks) == 0 {
		add("risks", "必须填写 Risks（无异常时可显式写「无」）")
	}
	if len(p.Uncertainties) == 0 {
		add("uncertainties", "必须填写 Uncertainties（无异常时可显式写「无」）")
	}

	// 4. 统计波次、格子、正式机分波与灰度优先、不可逆步骤与安全 lint
	prodCount := 0
	hasCanary := false
	firstWaveHasCanary := false
	irreversibleSteps := make(map[string]bool)
	basisByCell := make(map[inventory.CellKey]BasisItem, len(p.Basis))
	for _, b := range p.Basis {
		basisByCell[b.Cell] = b
	}

	for wi, w := range p.Waves {
		for _, t := range w.Targets {
			key := inventory.CellKey{Project: p.Project, Server: t.Server}
			cell, ok := lookupCell(inv, key)
			if !ok {
				add("waves", "target cell "+key.String()+" not in inventory")
				continue
			}
			if len(t.Verify) == 0 {
				add("waves.verify", "格子 "+key.String()+" 缺少 verify 步骤")
			}
			if len(t.Rollback) == 0 {
				add("waves.rollback", "格子 "+key.String()+" 缺少 rollback 步骤")
			}

			// 安全 lint（阻断严重问题）
			spec := runbook.Spec{
				Precheck: t.Precheck,
				Deploy:   t.Deploy,
				Verify:   t.Verify,
				Rollback: t.Rollback,
			}
			if issues := runbook.LintSafetyWithDir(spec, t.OS, t.Dir); runbook.HasErrors(issues) {
				for _, is := range issues {
					if is.Severity == runbook.SeverityError {
						add("waves.rollback", key.String()+": "+is.Message)
					}
				}
			}

			// 检查不可逆步骤
			for _, st := range t.Deploy {
				if st.Irreversible {
					irreversibleSteps[st.Name] = true
				}
			}

			// 检查标签
			if slices.Contains(cell.EffectiveTags, "正式") {
				prodCount++
			}
			if slices.Contains(cell.EffectiveTags, "灰度") {
				hasCanary = true
				if wi == 0 {
					firstWaveHasCanary = true
				}
			}

			// 检查 Basis 是否存在且新鲜
			b, hasBasis := basisByCell[key]
			if !hasBasis {
				add("basis", "格子 "+key.String()+" 缺少本次规划的实时探测 Basis")
			} else if b.CheckedAt.IsZero() || now.Sub(b.CheckedAt) > MaxBasisAge {
				add("basis", "格子 "+key.String()+" 的探测 Basis 已过期（>10 分钟）")
			} else if b.Status == probe.StatusUnreachable || strings.EqualFold(strings.TrimSpace(b.Version), probe.StatusUnknown) || strings.TrimSpace(b.Version) == "" {
				add("basis", "格子 "+key.String()+" 现状不可达或版本未知，禁止进入待批准")
			}
		}
	}

	untouched := make(map[inventory.CellKey]string, len(p.Untouched))
	for _, u := range p.Untouched {
		untouched[u.Cell] = u.Reason
	}
	for _, w := range p.Waves {
		for _, t := range w.Targets {
			key := inventory.CellKey{Project: p.Project, Server: t.Server}
			if _, hit := untouched[key]; hit {
				add("untouched", "格子 "+key.String()+" 同时出现在 waves 与 untouched，禁止改动被要求不动的机器")
			}
		}
	}

	if prodCount > 1 && len(p.Waves) < 2 {
		add("waves", "带「正式」标签的格子超过 1 个时必须分波次")
	}
	if hasCanary && !firstWaveHasCanary {
		add("waves", "带「灰度」标签的格子必须排在第一波")
	}

	// 5. 不可逆步骤必须在 Irreversible 中写明失败处理，FailurePlan 不能只写自动回滚
	if len(irreversibleSteps) > 0 {
		covered := make(map[string]string)
		for _, ir := range p.Irreversible {
			if strings.TrimSpace(ir.FailureHandling) != "" {
				covered[ir.Step] = ir.FailureHandling
			}
		}
		for stepName := range irreversibleSteps {
			if covered[stepName] == "" {
				add("irreversible", "不可逆步骤「"+stepName+"」必须在 Irreversible 中写明失败处理方式")
			}
		}
		fpText := strings.TrimSpace(p.FailurePlan.StopAt + p.FailurePlan.RollbackTo + p.FailurePlan.Notes)
		if fpText == "" || fpText == "自动回滚" {
			add("failurePlan", "含不可逆步骤的计划，失败预案不能只写「自动回滚」")
		}
	}

	// 6. 偏离手册项必须写明理由
	for _, dev := range p.Deviations {
		if strings.TrimSpace(dev.Reason) == "" {
			add("deviations", "偏离项「"+dev.Step+"」必须写明理由")
		}
	}

	// 7. 依赖项目不健康时必须在 Risks 明示
	for _, depName := range proj.DependsOn {
		reps, ok := depReports[depName]
		if !ok || len(reps) == 0 {
			add("dependsOn", "依赖项目「"+depName+"」尚未探测")
			continue
		}
		for _, r := range reps {
			if r.Status != probe.StatusHealthy {
				if !containsAny(p.Risks, depName) {
					add("risks", "依赖项目「"+depName+"」存在不健康节点，必须在 Risks 中明示")
				}
				break
			}
		}
	}

	return errs
}

func planHasWeakHealth(p *Plan, inv *inventory.Inventory, proj inventory.Project) bool {
	for _, w := range p.Waves {
		for _, t := range w.Targets {
			cell, ok := lookupCell(inv, inventory.CellKey{Project: p.Project, Server: t.Server})
			if !ok {
				continue
			}
			if inventory.CellHealthURL(cell.Deployment, proj) == "" {
				return true
			}
		}
	}
	return inventory.CellHealthURL(inventory.Deployment{}, proj) == "" && len(p.Waves) == 0
}

func containsAny(items []string, keywords ...string) bool {
	for _, item := range items {
		for _, kw := range keywords {
			if strings.Contains(item, kw) {
				return true
			}
		}
	}
	return false
}
