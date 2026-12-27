package executor

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
)

// ReconcileReport 记录失败或重启后目标机实际版本与计划依据的对账结果。
type ReconcileReport struct {
	Mismatches []string
	Versions   map[string]string
}

// ReconcileVersions 只读复核项目格子的实际版本，发现与 Basis 或目标版本不一致时返回告警，不自动续跑。
func (e *Engine) ReconcileVersions(ctx context.Context, p *plan.Plan) ReconcileReport {
	rep := ReconcileReport{Versions: map[string]string{}}
	if e.prober == nil || e.inv == nil || p == nil {
		return rep
	}
	cells := e.inv.CellsForProject(p.Project)
	if len(cells) == 0 {
		return rep
	}
	basis := map[string]plan.BasisItem{}
	for _, b := range p.Basis {
		basis[b.Cell.Server] = b
	}
	seen := map[string]bool{}
	for _, cell := range cells {
		got := e.prober.ProbeCell(ctx, cell)
		if e.obs != nil {
			_ = e.obs.Upsert(ctx, []probe.CellReport{got})
		}
		rep.Versions[cell.Server.Name] = got.Version
		seen[got.Version] = true
		if b, ok := basis[cell.Server.Name]; ok && b.Version != "" && got.Version != b.Version {
			rep.Mismatches = append(rep.Mismatches, fmt.Sprintf("%s 实际版本 %s，计划依据 %s", cell.Server.Name, got.Version, b.Version))
		}
		if p.Version != "" && got.Version == p.Version {
			rep.Mismatches = append(rep.Mismatches, fmt.Sprintf("%s 已是目标版本 %s，请人工确认是否回滚或继续", cell.Server.Name, p.Version))
		}
	}
	if len(seen) > 1 {
		rep.Mismatches = append(rep.Mismatches, "目标机版本不一致，存在版本分裂")
	}
	return rep
}

func (e *Engine) publishReconcile(p *plan.Plan, phase string, rep ReconcileReport) {
	if p == nil || len(rep.Mismatches) == 0 {
		return
	}
	e.events.Publish(Event{
		Type:    "reconcile_alert",
		PlanID:  p.ID,
		Project: p.Project,
		Phase:   phase,
		Status:  string(p.Status),
		Message: "对账告警: " + strings.Join(rep.Mismatches, "; "),
	})
}
