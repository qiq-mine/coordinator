package executor

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

// ChannelProvider 兼容 channel.Registry 的最小接口。
type ChannelProvider interface {
	ForServer(srv inventory.Server) (channel.Channel, error)
}

// Config 控制执行器超时与看门狗阈值。
type Config struct {
	StepDefaultTimeout   time.Duration
	MinWatchdogThreshold time.Duration
	RollbackTimeout      time.Duration
}

// Engine 是纯 Go 确定性执行器状态机。
// 它只执行 Plan.Hash 锁定的快照命令，绝不重新读取部署手册或清单里的 dir 等可变字段。
type Engine struct {
	db       *sql.DB
	plans    *plan.Store
	inv      *inventory.Manager
	channels ChannelProvider
	prober   *probe.Prober
	obs      *observe.Store
	verifier Verifier
	scrubber *redact.Scrubber
	events   *EventBus
	cfg      Config

	mu             sync.Mutex
	activeProjects map[string]bool
	runningCancels map[string]context.CancelFunc
	shuttingDown   bool
	wg             sync.WaitGroup
	hooks          Hooks
}

// NewEngine 创建执行器引擎。
func NewEngine(
	db *sql.DB,
	plans *plan.Store,
	inv *inventory.Manager,
	channels ChannelProvider,
	prober *probe.Prober,
	obs *observe.Store,
	verifier Verifier,
	scrubber *redact.Scrubber,
	events *EventBus,
	cfg Config,
) *Engine {
	if cfg.StepDefaultTimeout <= 0 {
		cfg.StepDefaultTimeout = 5 * time.Minute
	}
	if cfg.MinWatchdogThreshold <= 0 {
		cfg.MinWatchdogThreshold = 5 * time.Minute
	}
	if cfg.RollbackTimeout <= 0 {
		cfg.RollbackTimeout = 5 * time.Minute
	}
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if events == nil {
		events = NewEventBus()
	}
	if verifier == nil {
		verifier = DoubtVerifier{}
	}
	return &Engine{
		db:             db,
		plans:          plans,
		inv:            inv,
		channels:       channels,
		prober:         prober,
		obs:            obs,
		verifier:       verifier,
		scrubber:       scrubber,
		events:         events,
		cfg:            cfg,
		activeProjects: make(map[string]bool),
		runningCancels: make(map[string]context.CancelFunc),
	}
}

// IsShuttingDown 返回协调端是否已进入优雅停机状态。
func (e *Engine) IsShuttingDown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shuttingDown
}

// Shutdown 触发优雅停机：停止接收新执行，取消所有运行中执行器，并等待落库为 halted。
// 若等待超时，则兜底将仍处于 running 的计划直接置为 halted(shutdown)。
func (e *Engine) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	e.shuttingDown = true
	cancels := make([]context.CancelFunc, 0, len(e.runningCancels))
	for _, cancel := range e.runningCancels {
		cancels = append(cancels, cancel)
	}
	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		now := time.Now().UTC().Format(time.RFC3339Nano)
		// 强制停机时事务性清理运行状态与全部项目锁，避免遗留孤儿锁导致项目永久无法再发布。
		tx, err := e.db.BeginTx(context.Background(), nil)
		if err == nil {
			_, _ = tx.ExecContext(context.Background(),
				`UPDATE plans SET status = ?, updated_at = ? WHERE status = ?`,
				string(plan.StatusHalted), now, string(plan.StatusRunning),
			)
			_, _ = tx.ExecContext(context.Background(),
				`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ? WHERE status = ?`,
				string(plan.StatusHalted), "shutdown", "协调端优雅停机超时，强制置为 halted", now, string(plan.StatusRunning),
			)
			_, _ = tx.ExecContext(context.Background(), `DELETE FROM project_locks`)
			_ = tx.Commit()
		} else {
			_, _ = e.db.ExecContext(context.Background(),
				`UPDATE plans SET status = ?, updated_at = ? WHERE status = ?`,
				string(plan.StatusHalted), now, string(plan.StatusRunning),
			)
			_, _ = e.db.ExecContext(context.Background(),
				`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ? WHERE status = ?`,
				string(plan.StatusHalted), "shutdown", "协调端优雅停机超时，强制置为 halted", now, string(plan.StatusRunning),
			)
			_, _ = e.db.ExecContext(context.Background(), `DELETE FROM project_locks`)
		}
		return ctx.Err()
	}
}

// Events 返回执行器事件总线。
func (e *Engine) Events() *EventBus {
	return e.events
}

// SetHooks 注册执行生命周期回调。
func (e *Engine) SetHooks(h Hooks) {
	e.mu.Lock()
	e.hooks = h
	e.mu.Unlock()
}

// ActiveProjects 返回当前正在执行计划的项目集合（供巡检避让）。
func (e *Engine) ActiveProjects() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]bool, len(e.activeProjects))
	for k, v := range e.activeProjects {
		if v {
			out[k] = true
		}
	}
	return out
}

// IsProjectBusy 检查项目是否正被执行器占用（同时检查本进程内存与数据库 project_locks 表）。
func (e *Engine) IsProjectBusy(ctx context.Context, project string) (bool, error) {
	e.mu.Lock()
	if e.activeProjects[project] {
		e.mu.Unlock()
		return true, nil
	}
	e.mu.Unlock()

	var count int
	err := e.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM project_locks WHERE project = ?`, project).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (e *Engine) acquireProjectLockDB(ctx context.Context, project, planID string) bool {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := e.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO project_locks(project, plan_id, acquired_at) VALUES(?, ?, ?)`,
		project, planID, now,
	)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// ensureProjectLockDB 允许执行器沿用批准阶段已为本计划占用的 project_locks，
// 但仍拒绝任何由其它计划持有的项目锁。
func (e *Engine) ensureProjectLockDB(ctx context.Context, project, planID string) bool {
	if e.acquireProjectLockDB(ctx, project, planID) {
		return true
	}
	var owner string
	if err := e.db.QueryRowContext(ctx,
		`SELECT plan_id FROM project_locks WHERE project = ?`, project,
	).Scan(&owner); err != nil {
		return false
	}
	return owner == planID
}

func (e *Engine) releaseProjectLockDB(project, planID string) {
	_, _ = e.db.ExecContext(context.Background(),
		`DELETE FROM project_locks WHERE project = ? AND plan_id = ?`,
		project, planID,
	)
}

func (e *Engine) acquireProject(project string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.activeProjects[project] {
		return false
	}
	e.activeProjects[project] = true
	return true
}

func (e *Engine) releaseProject(project string) {
	e.mu.Lock()
	delete(e.activeProjects, project)
	e.mu.Unlock()
}

func (e *Engine) watchdogDuration(p *plan.Plan) time.Duration {
	d := 2 * p.Impact.EstimatedDuration
	if d < e.cfg.MinWatchdogThreshold {
		d = e.cfg.MinWatchdogThreshold
	}
	return d
}

// Execute 运行一份已批准的计划。
func (e *Engine) Execute(parentCtx context.Context, planID string) error {
	start := time.Now()
	if e.IsShuttingDown() {
		return ErrShuttingDown
	}
	p, err := e.plans.Get(parentCtx, planID)
	if err != nil {
		return err
	}
	if p.Status != plan.StatusApproved {
		return fmt.Errorf("%w: plan %s status is %s (want approved)", plan.ErrInvalidState, planID, p.Status)
	}

	// 二次校验锁定哈希
	computed, err := plan.ComputeHash(p)
	if err != nil {
		return err
	}
	if computed != p.Hash {
		return fmt.Errorf("%w: plan %s hash mismatch", plan.ErrHashMismatch, planID)
	}

	e.mu.Lock()
	if e.shuttingDown {
		e.mu.Unlock()
		return ErrShuttingDown
	}
	if e.activeProjects[p.Project] {
		e.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrProjectBusy, p.Project)
	}
	if !e.ensureProjectLockDB(parentCtx, p.Project, p.ID) {
		e.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrProjectBusy, p.Project)
	}
	execCtx, execCancel := context.WithCancel(parentCtx)
	e.activeProjects[p.Project] = true
	e.runningCancels[p.ID] = execCancel
	e.wg.Add(1)
	e.mu.Unlock()

	defer func() {
		execCancel()
		e.releaseProjectLockDB(p.Project, p.ID)
		e.mu.Lock()
		delete(e.runningCancels, p.ID)
		delete(e.activeProjects, p.Project)
		e.mu.Unlock()
		e.wg.Done()
	}()

	runID := "run-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	nowStr := start.UTC().Format(time.RFC3339Nano)
	if _, err := e.db.ExecContext(execCtx, `
INSERT INTO plan_runs(id, plan_id, project, status, phase, started_at)
VALUES(?, ?, ?, ?, ?, ?)`,
		runID, p.ID, p.Project, string(plan.StatusRunning), "preflight", nowStr,
	); err != nil {
		return err
	}

	// 1. 执行前复核现状（若与 Basis 不一致，直接 halted phase=preflight，不回滚，但仍触发经验沉淀与诊断钩子）
	if e.prober != nil {
		if mismatch := e.preflightCheck(execCtx, p); mismatch != "" {
			e.finishRun(context.Background(), runID, p, plan.StatusHalted, "preflight", mismatch, start)
			if e.hooks.OnHalted != nil {
				e.hooks.OnHalted(context.Background(), p, "preflight", mismatch)
			}
			return fmt.Errorf("preflight mismatch: %s", mismatch)
		}
	}

	// 2. 原子置为 running
	if err := e.plans.SetStatus(execCtx, p.ID, []plan.PlanStatus{plan.StatusApproved}, plan.StatusRunning); err != nil {
		e.finishRun(context.Background(), runID, p, plan.StatusHalted, "preflight", err.Error(), start)
		if e.hooks.OnHalted != nil {
			e.hooks.OnHalted(context.Background(), p, "preflight", err.Error())
		}
		return err
	}
	e.events.Publish(Event{
		Type:    "run_started",
		PlanID:  p.ID,
		RunID:   runID,
		Project: p.Project,
		Status:  string(plan.StatusRunning),
		Message: "开始执行已批准计划",
	})

	// 3. 启动整体看门狗 ctx（回滚绝不复用此 ctx）
	watchCtx, watchCancel := context.WithTimeout(execCtx, e.watchdogDuration(p))
	defer watchCancel()

	// 4. 逐波次、波次内逐台执行
	for _, wave := range p.Waves {
		var deployStartedTargets []plan.TargetSnapshot
		executedIrreversible := make(map[string]bool)

		for _, target := range wave.Targets {
			srv, ok := e.lookupServer(target.Server)
			if !ok {
				reason := fmt.Sprintf("服务器 %s 不在当前清单中", target.Server)
				e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "connect", reason, start)
				return fmt.Errorf("%s", reason)
			}
			if mismatch := checkTargetConnectionSnapshot(target, srv); mismatch != "" {
				reason := fmt.Sprintf("服务器 %s 连接信息与批准快照不一致，已中止且未开始 deploy: %s", target.Server, mismatch)
				e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "connect", reason, start)
				return fmt.Errorf("%s", reason)
			}
			ch, err := e.channels.ForServer(srv)
			if err != nil {
				reason := fmt.Sprintf("连接 %s 失败: %s", target.Server, e.scrubber.Scrub(err.Error()))
				e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "connect", reason, start)
				return fmt.Errorf("%s", reason)
			}

			// Precheck
			for _, st := range target.Precheck {
				if err := e.runStep(watchCtx, ch, runID, p, wave.Index, target.Server, "precheck", st, false); err != nil {
					e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "precheck", err.Error(), start)
					return err
				}
			}

			// 落库 deploy_started=true 标记，确保 deploy 中途断连/超时仍触发幂等回滚
			deployStartedTargets = append(deployStartedTargets, target)
			e.recordStep(context.Background(), StepRecord{
				RunID:         runID,
				PlanID:        p.ID,
				WaveIndex:     wave.Index,
				Server:        target.Server,
				Phase:         "deploy",
				StepName:      "__deploy_started__",
				Command:       "",
				DeployStarted: true,
				Status:        "started",
			})

			// Deploy
			for _, st := range target.Deploy {
				if err := e.runStep(watchCtx, ch, runID, p, wave.Index, target.Server, "deploy", st, true); err != nil {
					e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "deploy", err.Error(), start)
					return err
				}
				if st.Irreversible {
					executedIrreversible[st.Name] = true
				}
			}

			// Verify（硬门控 + 判定智能体）
			for _, st := range target.Verify {
				e.recordStep(context.Background(), StepRecord{
					RunID: runID, PlanID: p.ID, WaveIndex: wave.Index, Server: target.Server,
					Phase: "verify", StepName: st.Name, Command: st.Run, Status: "started",
				})
				e.publishStep(p, runID, wave.Index, target.Server, "verify", st.Name, "started", 0, "", "")
				res, err := e.execStepRaw(watchCtx, ch, st)
				scrubOut := e.scrubber.Scrub(res.Output)
				status := "succeeded"
				verdict := VerdictPass
				verdictReason := ""

				if err != nil || res.TimedOut || res.ExitCode != 0 {
					status = "failed"
					verdict = VerdictFail
					if err != nil {
						verdictReason = e.scrubber.Scrub(err.Error())
					} else {
						verdictReason = fmt.Sprintf("硬门控失败：退出码 %d", res.ExitCode)
					}
					e.recordStep(context.Background(), StepRecord{
						RunID: runID, PlanID: p.ID, WaveIndex: wave.Index, Server: target.Server,
						Phase: "verify", StepName: st.Name, Command: st.Run,
						Status: status, ExitCode: res.ExitCode, TimedOut: res.TimedOut,
						Output: scrubOut, Verdict: verdict, VerdictReason: verdictReason,
						DurationMs: res.Duration.Milliseconds(),
					})
					e.publishStep(p, runID, wave.Index, target.Server, "verify", st.Name, status, res.ExitCode, scrubOut, verdictReason)
					e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "verify", verdictReason, start)
					return fmt.Errorf("verify failed on %s: %s", target.Server, verdictReason)
				}

				// 硬门控通过后交给判定智能体（任何报错/超时/非法结果一律兜底 doubt）
				v, vErr := e.verifier.Judge(watchCtx, VerifyRequest{
					PlanID:   p.ID,
					Project:  p.Project,
					WaveName: wave.Name,
					Server:   target.Server,
					Criteria: wave.Criteria,
					Output:   redact.TailLines(scrubOut, 60, 4096),
					ExitCode: res.ExitCode,
				})
				if vErr != nil || (v.Status != VerdictPass && v.Status != VerdictFail && v.Status != VerdictDoubt) {
					verdict = VerdictDoubt
					if vErr != nil {
						verdictReason = "判定智能体故障，兜底为 doubt: " + e.scrubber.Scrub(vErr.Error())
					} else {
						verdictReason = fmt.Sprintf("判定智能体返回非法状态 %q，兜底为 doubt", v.Status)
					}
				} else {
					verdict = v.Status
					verdictReason = e.scrubber.Scrub(v.Reason)
				}

				if verdict != VerdictPass {
					status = "failed"
				}
				e.recordStep(context.Background(), StepRecord{
					RunID: runID, PlanID: p.ID, WaveIndex: wave.Index, Server: target.Server,
					Phase: "verify", StepName: st.Name, Command: st.Run,
					Status: status, ExitCode: res.ExitCode, TimedOut: res.TimedOut,
					Output: scrubOut, Verdict: verdict, VerdictReason: verdictReason,
					DurationMs: res.Duration.Milliseconds(),
				})
				e.publishStep(p, runID, wave.Index, target.Server, "verify", st.Name, status, res.ExitCode, scrubOut, verdictReason)

				if verdict != VerdictPass {
					e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "verify", verdictReason, start)
					return fmt.Errorf("verify verdict %s on %s: %s", verdict, target.Server, verdictReason)
				}
			}
		}
	}

	// 5. 全部波次成功：探测写库 + 提交手册草稿 + 置 succeeded
	if e.prober != nil && e.obs != nil && e.inv != nil {
		cells := e.inv.CellsForProject(p.Project)
		if len(cells) > 0 {
			reps := e.prober.ProbeCells(context.Background(), cells)
			_ = e.obs.Upsert(context.Background(), reps)
		}
	}
	if strings.TrimSpace(p.RunbookDraft) != "" && e.inv != nil {
		_ = e.inv.CommitRunbook(context.Background(), p.Project, []byte(p.RunbookDraft), p.ID)
	}

	e.finishRun(context.Background(), runID, p, plan.StatusSucceeded, "done", "", start)
	if e.hooks.OnSucceeded != nil {
		e.hooks.OnSucceeded(context.Background(), p, time.Since(start))
	}
	return nil
}

// RecordStartupFailure 在异步启动执行器失败（计划仍为 approved）时显式落库并推送 SSE 告警，
// 同时释放批准占位的项目锁，避免留下永久阻塞同项目后续发布的孤儿占位。
func (e *Engine) RecordStartupFailure(ctx context.Context, planID string, cause error) error {
	p, err := e.plans.Get(ctx, planID)
	if err != nil {
		return err
	}
	if p.Status != plan.StatusApproved {
		return nil
	}
	msg := e.scrubber.Scrub(cause.Error())
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	runID := "run-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx,
		`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(plan.StatusFailed), nowStr, planID, string(plan.StatusApproved),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM project_locks WHERE project = ? AND plan_id = ?`,
		p.Project, planID,
	); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO plan_runs(id, plan_id, project, status, phase, error, started_at, finished_at, duration_ms)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		runID, planID, p.Project, string(plan.StatusFailed), "execute_start", msg, nowStr, nowStr, 0,
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	e.events.Publish(Event{
		Type:    "plan_failed",
		PlanID:  planID,
		RunID:   runID,
		Project: p.Project,
		Phase:   "execute_start",
		Status:  string(plan.StatusFailed),
		Message: "执行启动失败: " + msg,
	})
	if latest, getErr := e.plans.Get(context.Background(), planID); getErr == nil && e.hooks.OnFailed != nil {
		e.hooks.OnFailed(context.Background(), latest, "execute_start", msg)
	}
	return nil
}

func (e *Engine) preflightCheck(ctx context.Context, p *plan.Plan) string {
	for _, bi := range p.Basis {
		cell, ok := e.inv.CellByKey(bi.Cell)
		if !ok {
			return fmt.Sprintf("格子 %s 已从清单移除", bi.Cell)
		}
		rep := e.prober.ProbeCell(ctx, cell)
		if rep.Status != bi.Status {
			return fmt.Sprintf("格子 %s 健康状态变更：%s -> %s", bi.Cell, bi.Status, rep.Status)
		}
		if rep.Version != bi.Version {
			return fmt.Sprintf("格子 %s 版本变更：%s -> %s", bi.Cell, bi.Version, rep.Version)
		}
	}
	return ""
}

func (e *Engine) runStep(
	ctx context.Context,
	ch channel.Channel,
	runID string,
	p *plan.Plan,
	waveIdx int,
	server, phase string,
	st runbook.Step,
	deployStarted bool,
) error {
	e.recordStep(context.Background(), StepRecord{
		RunID:         runID,
		PlanID:        p.ID,
		WaveIndex:     waveIdx,
		Server:        server,
		Phase:         phase,
		StepName:      st.Name,
		Command:       st.Run,
		DeployStarted: deployStarted,
		Status:        "started",
	})
	e.publishStep(p, runID, waveIdx, server, phase, st.Name, "started", 0, "", "")

	res, err := e.execStepRaw(ctx, ch, st)
	scrubOut := e.scrubber.Scrub(res.Output)
	status := "succeeded"
	msg := ""
	var retErr error

	if err != nil {
		status = "failed"
		msg = e.scrubber.Scrub(err.Error())
		retErr = fmt.Errorf("step %q failed on %s: %s", st.Name, server, msg)
	} else if res.TimedOut {
		status = "failed"
		msg = fmt.Sprintf("step %q timed out", st.Name)
		retErr = fmt.Errorf("%s on %s", msg, server)
	} else if res.ExitCode != 0 {
		status = "failed"
		msg = fmt.Sprintf("exit code %d", res.ExitCode)
		retErr = fmt.Errorf("step %q exited %d on %s", st.Name, res.ExitCode, server)
	}

	e.recordStep(context.Background(), StepRecord{
		RunID:         runID,
		PlanID:        p.ID,
		WaveIndex:     waveIdx,
		Server:        server,
		Phase:         phase,
		StepName:      st.Name,
		Command:       st.Run,
		DeployStarted: deployStarted,
		Status:        status,
		ExitCode:      res.ExitCode,
		TimedOut:      res.TimedOut,
		Output:        scrubOut,
		DurationMs:    res.Duration.Milliseconds(),
	})
	e.publishStep(p, runID, waveIdx, server, phase, st.Name, status, res.ExitCode, scrubOut, msg)
	return retErr
}

func (e *Engine) execStepRaw(ctx context.Context, ch channel.Channel, st runbook.Step) (channel.ExecResult, error) {
	timeout := st.Timeout
	if timeout <= 0 {
		timeout = e.cfg.StepDefaultTimeout
	}
	return ch.Exec(ctx, st.Run, timeout)
}

// haltAndRollback 使用独立的新 context.Background() 回滚当前波次内所有 deploy_started=true 的机器。
func (e *Engine) haltAndRollback(
	runID string,
	p *plan.Plan,
	waveIdx int,
	deployStartedTargets []plan.TargetSnapshot,
	executedIrreversible map[string]bool,
	phase, reason string,
	start time.Time,
) {
	if e.IsShuttingDown() {
		phase = "shutdown"
		reason = "协调端优雅停机，已中止执行: " + reason
	}

	rbCtx, rbCancel := context.WithTimeout(context.Background(), e.cfg.RollbackTimeout)
	defer rbCancel()

	// 若已执行过不可逆步骤，在原因与事件中明确携带计划写明的失败处理方式。
	if len(executedIrreversible) > 0 {
		var notes []string
		for _, ir := range p.Irreversible {
			if executedIrreversible[ir.Step] {
				notes = append(notes, fmt.Sprintf("%s: %s", ir.Step, ir.FailureHandling))
			}
		}
		if len(notes) > 0 {
			reason = reason + " | 已执行不可逆步骤，请按失败处理人工处置: " + strings.Join(notes, "; ")
		}
	}

	rollbackFailed := false
	var rbErrors []string

	// 逆序回滚当前波次中 deploy_started=true 的机器
	for i := len(deployStartedTargets) - 1; i >= 0; i-- {
		target := deployStartedTargets[i]
		srv, ok := e.lookupServer(target.Server)
		if !ok {
			rollbackFailed = true
			rbErrors = append(rbErrors, target.Server+": server missing")
			continue
		}
		if mismatch := checkTargetConnectionSnapshot(target, srv); mismatch != "" {
			rollbackFailed = true
			rbErrors = append(rbErrors, target.Server+": connection snapshot mismatch: "+mismatch)
			continue
		}
		ch, err := e.channels.ForServer(srv)
		if err != nil {
			rollbackFailed = true
			rbErrors = append(rbErrors, target.Server+": "+e.scrubber.Scrub(err.Error()))
			continue
		}
		for _, st := range target.Rollback {
			if err := e.runStep(rbCtx, ch, runID, p, waveIdx, target.Server, "rollback", st, true); err != nil {
				rollbackFailed = true
				rbErrors = append(rbErrors, target.Server+": "+err.Error())
				break
			}
		}
	}

	if rollbackFailed {
		fullReason := reason + " | 回滚失败: " + strings.Join(rbErrors, "; ")
		e.finishRun(context.Background(), runID, p, plan.StatusFailed, phase, fullReason, start)
		if e.hooks.OnFailed != nil {
			e.hooks.OnFailed(context.Background(), p, phase, fullReason)
		}
		return
	}
	e.finishRun(context.Background(), runID, p, plan.StatusHalted, phase, reason, start)
	if e.hooks.OnHalted != nil {
		e.hooks.OnHalted(context.Background(), p, phase, reason)
	}
}

func (e *Engine) finishRun(ctx context.Context, runID string, p *plan.Plan, status plan.PlanStatus, phase, errMsg string, start time.Time) {
	errMsg = e.scrubber.Scrub(errMsg)
	now := time.Now().UTC()
	dur := now.Sub(start).Milliseconds()

	_, _ = e.db.ExecContext(ctx,
		`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ?, duration_ms = ? WHERE id = ?`,
		string(status), phase, errMsg, now.Format(time.RFC3339Nano), dur, runID,
	)
	_ = e.plans.SetStatus(ctx, p.ID, []plan.PlanStatus{plan.StatusApproved, plan.StatusRunning}, status)

	e.events.Publish(Event{
		Type:    "plan_" + string(status),
		PlanID:  p.ID,
		RunID:   runID,
		Project: p.Project,
		Phase:   phase,
		Status:  string(status),
		Message: errMsg,
	})
	if status == plan.StatusHalted || status == plan.StatusFailed {
		if latest, err := e.plans.Get(ctx, p.ID); err == nil {
			e.publishReconcile(latest, phase, e.ReconcileVersions(ctx, latest))
		}
	}
}

func (e *Engine) recordStep(ctx context.Context, r StepRecord) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	ds := 0
	if r.DeployStarted {
		ds = 1
	}
	to := 0
	if r.TimedOut {
		to = 1
	}
	_, _ = e.db.ExecContext(ctx, `
INSERT INTO run_steps(run_id, plan_id, wave_index, server, phase, step_name, command, deploy_started, status, exit_code, timed_out, output, verdict, verdict_reason, duration_ms, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.RunID, r.PlanID, r.WaveIndex, r.Server, r.Phase, r.StepName, r.Command,
		ds, r.Status, r.ExitCode, to, r.Output, r.Verdict, r.VerdictReason, r.DurationMs,
		r.CreatedAt.Format(time.RFC3339Nano),
	)
}

func (e *Engine) publishStep(p *plan.Plan, runID string, waveIdx int, server, phase, stepName, status string, exitCode int, output, msg string) {
	e.events.Publish(Event{
		Type:      "step",
		PlanID:    p.ID,
		RunID:     runID,
		Project:   p.Project,
		WaveIndex: waveIdx,
		Server:    server,
		Phase:     phase,
		StepName:  stepName,
		Status:    status,
		ExitCode:  exitCode,
		Output:    redact.TailLines(output, 40, 4096),
		Message:   msg,
	})
}

func checkTargetConnectionSnapshot(target plan.TargetSnapshot, srv inventory.Server) string {
	var diffs []string
	if target.Address != "" && target.Address != srv.Address {
		diffs = append(diffs, fmt.Sprintf("address %q -> %q", target.Address, srv.Address))
	}
	if target.OS != "" && target.OS != srv.OS {
		diffs = append(diffs, fmt.Sprintf("os %q -> %q", target.OS, srv.OS))
	}
	if target.AccessType != "" && target.AccessType != srv.Access.Type {
		diffs = append(diffs, fmt.Sprintf("access.type %q -> %q", target.AccessType, srv.Access.Type))
	}
	if target.AccessURL != "" && target.AccessURL != srv.Access.URL {
		diffs = append(diffs, fmt.Sprintf("access.url %q -> %q", target.AccessURL, srv.Access.URL))
	}
	if target.AccessUser != "" && target.AccessUser != srv.Access.User {
		diffs = append(diffs, fmt.Sprintf("access.user %q -> %q", target.AccessUser, srv.Access.User))
	}
	if target.AccessPort != 0 && target.AccessPort != srv.Access.Port {
		diffs = append(diffs, fmt.Sprintf("access.port %d -> %d", target.AccessPort, srv.Access.Port))
	}
	if target.Credential != "" && target.Credential != srv.Access.Credential {
		diffs = append(diffs, fmt.Sprintf("access.credential %q -> %q", target.Credential, srv.Access.Credential))
	}
	return strings.Join(diffs, ", ")
}

func (e *Engine) lookupServer(name string) (inventory.Server, bool) {
	if e.inv == nil {
		return inventory.Server{}, false
	}
	inv := e.inv.Current()
	if inv == nil {
		return inventory.Server{}, false
	}
	for _, s := range inv.Servers {
		if s.Name == name {
			return s, true
		}
	}
	return inventory.Server{}, false
}

// ListRuns 查询某计划的执行记录。
func (e *Engine) ListRuns(ctx context.Context, planID string) ([]RunRecord, error) {
	rows, err := e.db.QueryContext(ctx, `
SELECT id, plan_id, project, status, phase, error, started_at, finished_at, duration_ms
FROM plan_runs WHERE plan_id = ? ORDER BY started_at DESC`, planID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunRecord
	for rows.Next() {
		var r RunRecord
		var started, finished string
		if err := rows.Scan(&r.ID, &r.PlanID, &r.Project, &r.Status, &r.Phase, &r.Error, &started, &finished, &r.DurationMs); err != nil {
			return nil, err
		}
		r.StartedAt, _ = time.Parse(time.RFC3339Nano, started)
		if finished != "" {
			r.FinishedAt, _ = time.Parse(time.RFC3339Nano, finished)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListSteps 查询某次执行的全部步骤日志。
func (e *Engine) ListSteps(ctx context.Context, runID string) ([]StepRecord, error) {
	rows, err := e.db.QueryContext(ctx, `
SELECT id, run_id, plan_id, wave_index, server, phase, step_name, command, deploy_started, status, exit_code, timed_out, output, verdict, verdict_reason, duration_ms, created_at
FROM run_steps WHERE run_id = ? ORDER BY id ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StepRecord
	for rows.Next() {
		var r StepRecord
		var ds, to int
		var created string
		if err := rows.Scan(&r.ID, &r.RunID, &r.PlanID, &r.WaveIndex, &r.Server, &r.Phase, &r.StepName, &r.Command, &ds, &r.Status, &r.ExitCode, &to, &r.Output, &r.Verdict, &r.VerdictReason, &r.DurationMs, &created); err != nil {
			return nil, err
		}
		r.DeployStarted = ds != 0
		r.TimedOut = to != 0
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, r)
	}
	return out, rows.Err()
}
