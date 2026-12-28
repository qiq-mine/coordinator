package executor

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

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
	// 与执行释放一致：先清内存 active 标记，再删 DB 占位锁，避免新计划批准成功
	// 却在本进程仍看到 active 时撞 ErrProjectBusy。
	if l.activeMarked {
		l.engine.mu.Lock()
		delete(l.engine.activeProjects, l.project)
		l.engine.mu.Unlock()
		l.activeMarked = false
	}
	if l.lockHeld {
		l.engine.releaseProjectLockDB(l.project, l.planID)
		l.lockHeld = false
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
	start := time.Now()
	// 只统计真正部署阶段的 deploy_started（排除 rollback 阶段，尤其是上一次 Dispose 回滚自身
	// 记录的 deploy_started=true，不能把它误当作可回滚目标）；无任何部署记录（如 preflight
	// halted）时不回滚任何目标，而不是退化为“回滚全部目标”。
	started := map[string]bool{}
	startedRows, err := e.db.QueryContext(ctx, `
SELECT DISTINCT server FROM run_steps
WHERE plan_id = ? AND deploy_started = 1 AND phase <> 'rollback'`, p.ID)
	if err != nil {
		return err
	}
	for startedRows.Next() {
		var server string
		if err := startedRows.Scan(&server); err != nil {
			_ = startedRows.Close()
			return err
		}
		started[server] = true
	}
	if err := startedRows.Err(); err != nil {
		_ = startedRows.Close()
		return err
	}
	_ = startedRows.Close()

	// 不可逆步骤检查跨越该计划的全部历史 run/run_step：即使最近一次运行未触达某台机器，
	// 只要历史 run 中该机器进入过不可逆步骤，就必须保留人工处置提示，绝不静默 resolved。
	irreversibleByServer := map[string]map[string]bool{}
	irrRows, err := e.db.QueryContext(ctx,
		`SELECT DISTINCT server, step_name FROM run_steps WHERE plan_id = ? AND irreversible = 1`, p.ID)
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

	runID := "dispose-" + uuid.NewString()
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := e.db.ExecContext(ctx, `
INSERT INTO plan_runs(id, plan_id, project, status, phase, started_at)
VALUES(?, ?, ?, ?, ?, ?)`,
		runID, p.ID, p.Project, string(plan.StatusRunning), "dispose_rollback", nowStr,
	); err != nil {
		return fmt.Errorf("create dispose rollback run: %w", err)
	}
	finishDisposeRun := func(status plan.PlanStatus, msg string) error {
		finishCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		finished := time.Now().UTC()
		_, err := e.db.ExecContext(finishCtx,
			`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ?, duration_ms = ? WHERE id = ?`,
			string(status), "dispose_rollback", e.scrubber.Scrub(msg),
			finished.Format(time.RFC3339Nano), finished.Sub(start).Milliseconds(), runID,
		)
		if err != nil {
			log.Printf("finalize dispose rollback run %s failed: %v", runID, err)
		}
		return err
	}

	rbCtx, cancel := context.WithTimeout(ctx, e.cfg.RollbackTimeout)
	defer cancel()
	var errs []string
	irrServers := make([]string, 0, len(irreversibleByServer))
	for server := range irreversibleByServer {
		irrServers = append(irrServers, server)
	}
	sort.Strings(irrServers)
	for _, server := range irrServers {
		notes := manualHandlingNotes(p, server, irreversibleByServer[server])
		errs = append(errs, fmt.Sprintf("%s: 已进入不可逆步骤，禁止自动回滚，请人工处置: %s", server, strings.Join(notes, "; ")))
	}
	for _, wave := range p.Waves {
		for i := len(wave.Targets) - 1; i >= 0; i-- {
			target := wave.Targets[i]
			if !started[target.Server] {
				continue
			}
			if irreversibleByServer[target.Server] != nil {
				// 已在上面加入全历史人工处置提示，禁止自动回滚该机器。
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

	finalStatus := plan.StatusResolved
	if len(errs) > 0 {
		finalStatus = plan.StatusFailed
	}
	if err := e.plans.SetStatus(ctx, p.ID, []plan.PlanStatus{plan.StatusHalted, plan.StatusFailed}, finalStatus); err != nil {
		_ = finishDisposeRun(plan.StatusFailed, "update plan status: "+err.Error())
		return err
	}
	finishErr := finishDisposeRun(finalStatus, strings.Join(errs, "; "))
	if len(errs) > 0 {
		rollbackErr := fmt.Errorf("dispose rollback failed: %v", errs)
		if finishErr != nil {
			return fmt.Errorf("%w (finalize dispose run: %v)", rollbackErr, finishErr)
		}
		return rollbackErr
	}
	if finishErr != nil {
		return fmt.Errorf("dispose rollback completed but finalize run failed: %w", finishErr)
	}
	return nil
}
