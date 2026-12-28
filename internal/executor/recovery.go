package executor

import (
	"context"
	"time"

	"github.com/qiq-mine/coordinator/internal/plan"
)

// RecoverOnStartup 在协调端重启时区分「批准占位」与「执行孤儿」：
//   - running 计划：执行中断，置 halted(process_restarted) 并清理锁与 running run；
//   - approved 且仍有 running run（旧版 preflight 崩溃遗留）：视为执行孤儿并 halted；
//   - approved 但缺少 project_locks（强停删光锁/旧版本遗留）：halted(process_restarted)；
//   - 空闲 approved 且持有自己批准占位锁：保留 approved 与锁，绝不误杀。
//
// 其余不属于存活 approved 的遗留锁一并清理，避免项目永久 busy。
func (e *Engine) RecoverOnStartup(ctx context.Context) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, `
SELECT p.id FROM plans p
WHERE p.status = ?
   OR (p.status = ? AND (
       NOT EXISTS (SELECT 1 FROM project_locks l WHERE l.plan_id = p.id)
       OR EXISTS (SELECT 1 FROM plan_runs r WHERE r.plan_id = p.id AND r.status = ?)
   ))
ORDER BY p.id`, string(plan.StatusRunning), string(plan.StatusApproved), string(plan.StatusRunning))
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status IN (?, ?)`,
			string(plan.StatusHalted), now, id, string(plan.StatusRunning), string(plan.StatusApproved),
		); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ? WHERE status = ?`,
		string(plan.StatusHalted), "process_restarted", "协调端进程重启，未自动续跑", now, string(plan.StatusRunning),
	); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	// 只清理不再属于存活 approved 计划的锁；空闲 approved 的批准占位锁必须保留。
	if _, err := tx.ExecContext(ctx, `
DELETE FROM project_locks
WHERE NOT EXISTS (
    SELECT 1 FROM plans p WHERE p.id = project_locks.plan_id AND p.status = ?
)`, string(plan.StatusApproved)); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	var recoveredPlans []*plan.Plan
	for _, id := range ids {
		// 重启恢复后执行只读探测并落库，确保现场状态可见；不自动续跑。
		if p, getErr := e.plans.Get(ctx, id); getErr == nil {
			if e.prober != nil && e.inv != nil {
				cells := e.inv.CellsForProject(p.Project)
				if len(cells) > 0 {
					reps := e.prober.ProbeCells(ctx, cells)
					if e.obs != nil {
						_ = e.obs.Upsert(ctx, reps)
					}
					e.events.Publish(Event{
						Type:    "recovery_probed",
						PlanID:  id,
						Project: p.Project,
						Phase:   "process_restarted",
						Status:  string(plan.StatusHalted),
						Message: "重启恢复已完成只读探测",
					})
				}
			}
			e.publishReconcile(p, "process_restarted", e.ReconcileVersions(ctx, p))
			e.events.Publish(Event{
				Type:    "plan_halted",
				PlanID:  id,
				Project: p.Project,
				Phase:   "process_restarted",
				Status:  string(plan.StatusHalted),
				Message: "协调端进程重启，计划已置为 halted，请人工排查或重新出计划",
			})
			recoveredPlans = append(recoveredPlans, p)
			if e.hooks.OnRestartRecovered == nil && e.hooks.OnHalted != nil {
				e.hooks.OnHalted(ctx, p, "process_restarted", "协调端进程重启，未自动续跑")
			}
		} else {
			e.events.Publish(Event{
				Type:    "plan_halted",
				PlanID:  id,
				Phase:   "process_restarted",
				Status:  string(plan.StatusHalted),
				Message: "协调端进程重启，计划已置为 halted，请人工排查或重新出计划",
			})
		}
	}
	if len(recoveredPlans) > 0 && e.hooks.OnRestartRecovered != nil {
		e.hooks.OnRestartRecovered(ctx, recoveredPlans)
	}
	return ids, nil
}
