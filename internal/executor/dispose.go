package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/plan"
)

// projectLease 表示 Dispose 对项目互斥锁与内存活跃项目表的临时占用。
type projectLease struct {
	engine       *Engine
	project      string
	planID       string
	lockHeld     bool
	activeMarked bool
}

// acquireDisposeLease 同时登记 activeProjects 并原子占用数据库 project_locks；
// 任一失败都精确释放已取得的部分，避免并发 Dispose/批准/执行互踩或遗留半占用。
func (e *Engine) acquireDisposeLease(ctx context.Context, project, planID string) (*projectLease, error) {
	e.mu.Lock()
	if e.shuttingDown {
		e.mu.Unlock()
		return nil, ErrShuttingDown
	}
	if e.activeProjects[project] {
		e.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrProjectBusy, project)
	}
	e.activeProjects[project] = true
	e.mu.Unlock()

	lease := &projectLease{engine: e, project: project, planID: planID, activeMarked: true}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := e.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO project_locks(project, plan_id, acquired_at) VALUES(?, ?, ?)`,
		project, planID, now,
	)
	if err != nil {
		lease.release()
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 1 {
		lease.lockHeld = true
		return lease, nil
	}
	var owner string
	if err := e.db.QueryRowContext(ctx,
		`SELECT plan_id FROM project_locks WHERE project = ?`, project,
	).Scan(&owner); err != nil {
		lease.release()
		return nil, err
	}
	if owner != planID {
		lease.release()
		return nil, fmt.Errorf("%w: %s", ErrProjectBusy, project)
	}
	lease.lockHeld = true
	return lease, nil
}

func (l *projectLease) release() {
	if l == nil {
		return
	}
	if l.lockHeld {
		l.engine.releaseProjectLockDB(l.project, l.planID)
		l.lockHeld = false
	}
	if l.activeMarked {
		l.engine.mu.Lock()
		delete(l.engine.activeProjects, l.project)
		l.engine.mu.Unlock()
		l.activeMarked = false
	}
}

func (l *projectLease) releaseActive() {
	if l == nil || !l.activeMarked {
		return
	}
	l.engine.mu.Lock()
	delete(l.engine.activeProjects, l.project)
	l.engine.mu.Unlock()
	l.activeMarked = false
}

// Dispose 是失败或重启停下后的人工处置入口。不会在重启时自动调用。
func (e *Engine) Dispose(ctx context.Context, planID, action string) error {
	p, err := e.plans.Get(ctx, planID)
	if err != nil {
		return err
	}
	if p.Status != plan.StatusHalted && p.Status != plan.StatusFailed {
		return fmt.Errorf("%w: dispose requires halted or failed plan", plan.ErrInvalidState)
	}
	switch action {
	case "rollback":
	case "continue":
		if p.Status != plan.StatusHalted {
			return fmt.Errorf("%w: continue is only allowed for halted plans", plan.ErrInvalidState)
		}
	default:
		return fmt.Errorf("unknown dispose action %q", action)
	}

	lease, err := e.acquireDisposeLease(ctx, p.Project, p.ID)
	if err != nil {
		return err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			lease.release()
		}
	}()

	rec := e.ReconcileVersions(ctx, p)
	e.publishReconcile(p, "dispose", rec)

	switch action {
	case "rollback":
		return e.disposeRollback(ctx, p)
	case "continue":
		if len(rec.Mismatches) > 0 {
			return fmt.Errorf("版本已变化，禁止继续，请回滚或人工闭环: %s", rec.Mismatches[0])
		}
		// halted -> approved 与批准路径一致：在同一事务内确认/占位项目锁。
		if err := e.plans.ResumeHalted(ctx, p.ID); err != nil {
			return err
		}
		// 锁保留给随后 Execute 认领，避免出现无锁 approved 孤儿；仅交接内存活跃标记。
		lease.releaseActive()
		handedOff = true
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
