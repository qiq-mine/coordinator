package executor

import (
	"context"
	"time"

	"github.com/qiq-mine/coordinator/internal/plan"
)

// RecoverOnStartup 在协调端重启时，将所有遗留的 running 计划事务性置为 halted(process_restarted)，绝不自动续跑。
func (e *Engine) RecoverOnStartup(ctx context.Context) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT id FROM plans WHERE status = ?`, string(plan.StatusRunning))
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
	_ = rows.Close()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, id := range ids {
		tx, err := e.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
			string(plan.StatusHalted), now, id, string(plan.StatusRunning),
		); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ? WHERE plan_id = ? AND status = ?`,
			string(plan.StatusHalted), "process_restarted", "协调端进程重启，未自动续跑", now, id, string(plan.StatusRunning),
		); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}

		e.events.Publish(Event{
			Type:    "plan_halted",
			PlanID:  id,
			Phase:   "process_restarted",
			Status:  string(plan.StatusHalted),
			Message: "协调端进程重启，计划已置为 halted，请人工排查或重新出计划",
		})
		if e.hooks.OnHalted != nil {
			if p, err := e.plans.Get(ctx, id); err == nil {
				e.hooks.OnHalted(ctx, p, "process_restarted", "协调端进程重启，未自动续跑")
			}
		}
	}
	return ids, nil
}
