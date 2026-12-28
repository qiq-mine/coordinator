package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/plan"
)

// Dispose 是失败或重启停下后的人工处置入口。不会在重启时自动调用。
func (e *Engine) Dispose(ctx context.Context, planID, action string) error {
	p, err := e.plans.Get(ctx, planID)
	if err != nil {
		return err
	}
	if p.Status != plan.StatusHalted && p.Status != plan.StatusFailed {
		return fmt.Errorf("%w: dispose requires halted or failed plan", plan.ErrInvalidState)
	}
	rec := e.ReconcileVersions(ctx, p)
	e.publishReconcile(p, "dispose", rec)

	switch action {
	case "rollback":
		return e.disposeRollback(ctx, p)
	case "continue":
		if p.Status != plan.StatusHalted {
			return fmt.Errorf("%w: continue is only allowed for halted plans", plan.ErrInvalidState)
		}
		if len(rec.Mismatches) > 0 {
			return fmt.Errorf("版本已变化，禁止继续，请回滚或人工闭环: %s", rec.Mismatches[0])
		}
		if err := e.plans.SetStatus(ctx, p.ID, []plan.PlanStatus{plan.StatusHalted}, plan.StatusApproved); err != nil {
			return err
		}
		return e.Execute(ctx, p.ID)
	default:
		return fmt.Errorf("unknown dispose action %q", action)
	}
}

func (e *Engine) disposeRollback(ctx context.Context, p *plan.Plan) error {
	runs, err := e.ListRuns(ctx, p.ID)
	if err != nil {
		return err
	}
	started := map[string]bool{}
	if len(runs) > 0 {
		steps, err := e.ListSteps(ctx, runs[0].ID)
		if err != nil {
			return err
		}
		for _, st := range steps {
			if st.DeployStarted {
				started[st.Server] = true
			}
		}
	}
	irreversibleByServer := map[string]map[string]bool{}
	irrRows, err := e.db.QueryContext(ctx,
		`SELECT server, step_name FROM run_steps WHERE plan_id = ? AND irreversible = 1`, p.ID)
	if err != nil {
		return err
	}
	for irrRows.Next() {
		var server, stepName string
		if err := irrRows.Scan(&server, &stepName); err != nil {
			_ = irrRows.Close()
			return err
		}
		if irreversibleByServer[server] == nil {
			irreversibleByServer[server] = make(map[string]bool)
		}
		irreversibleByServer[server][stepName] = true
	}
	if err := irrRows.Err(); err != nil {
		_ = irrRows.Close()
		return err
	}
	_ = irrRows.Close()
	runID := "dispose-" + p.ID
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	_, _ = e.db.ExecContext(ctx, `
INSERT INTO plan_runs(id, plan_id, project, status, phase, started_at)
VALUES(?, ?, ?, ?, ?, ?)`,
		runID, p.ID, p.Project, string(plan.StatusRunning), "dispose_rollback", nowStr,
	)
	rbCtx, cancel := context.WithTimeout(ctx, e.cfg.RollbackTimeout)
	defer cancel()
	var errs []string
	for _, wave := range p.Waves {
		for i := len(wave.Targets) - 1; i >= 0; i-- {
			target := wave.Targets[i]
			if len(started) > 0 && !started[target.Server] {
				continue
			}
			if steps := irreversibleByServer[target.Server]; len(steps) > 0 {
				notes := manualHandlingNotes(p, target.Server, steps)
				errs = append(errs, fmt.Sprintf("%s: 已进入不可逆步骤，禁止自动回滚，请人工处置: %s", target.Server, strings.Join(notes, "; ")))
				continue
			}
			srv := serverFromSnapshot(target)
			ch, err := e.channels.ForServer(srv)
			if err != nil {
				errs = append(errs, target.Server+": "+err.Error())
				continue
			}
			for _, st := range target.Rollback {
				if err := e.runStep(rbCtx, ch, runID, p, wave.Index, target.Server, "rollback", st, true, nil); err != nil {
					errs = append(errs, target.Server+": "+err.Error())
					break
				}
			}
		}
	}
	if len(errs) > 0 {
		_ = e.plans.SetStatus(ctx, p.ID, []plan.PlanStatus{plan.StatusHalted, plan.StatusFailed}, plan.StatusFailed)
		return fmt.Errorf("dispose rollback failed: %v", errs)
	}
	return e.plans.SetStatus(ctx, p.ID, []plan.PlanStatus{plan.StatusHalted, plan.StatusFailed}, plan.StatusResolved)
}
