package executor

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"sort"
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
	disposeCancels map[string]context.CancelFunc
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
		disposeCancels: make(map[string]context.CancelFunc),
	}
}

// IsShuttingDown 返回协调端是否已进入优雅停机状态。
func (e *Engine) IsShuttingDown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shuttingDown
}

// Shutdown 触发优雅停机：停止接收新执行，取消所有运行中执行器，等待执行与 Dispose
// 回滚收尾；若等待超时，则取消仍在进行的 Dispose 回滚并兜底清理运行状态/项目锁。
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
		// Dispose 回滚正常应完成后再退出；只有停机等待超时才取消已开始的处置回滚。
		e.mu.Lock()
		disposeCancels := make([]context.CancelFunc, 0, len(e.disposeCancels))
		for _, cancel := range e.disposeCancels {
			disposeCancels = append(disposeCancels, cancel)
		}
		e.mu.Unlock()
		for _, cancel := range disposeCancels {
			cancel()
		}
		if err := e.shutdownFallback(); err != nil {
			log.Printf("executor forced shutdown fallback failed: %v", err)
		}
		return ctx.Err()
	}
}

// shutdownFallback 在优雅停机超时后，用独立的短超时事务清理运行状态与全部项目锁，
// 避免无超时等待被单条 DB 连接卡死；任何失败都记录日志，不再静默吞掉。
func (e *Engine) shutdownFallback() error {
	fallbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := e.db.BeginTx(fallbackCtx, nil)
	if err != nil {
		return fmt.Errorf("begin fallback tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(fallbackCtx,
		`UPDATE plans SET status = ?, updated_at = ? WHERE status = ?`,
		string(plan.StatusHalted), now, string(plan.StatusRunning),
	); err != nil {
		return fmt.Errorf("halt running plans: %w", err)
	}
	if _, err := tx.ExecContext(fallbackCtx,
		`UPDATE plan_runs SET status = ?, phase = ?, error = ?, finished_at = ? WHERE status = ?`,
		string(plan.StatusHalted), "shutdown", "协调端优雅停机超时，强制置为 halted", now, string(plan.StatusRunning),
	); err != nil {
		return fmt.Errorf("halt running plan_runs: %w", err)
	}
	if _, err := tx.ExecContext(fallbackCtx, `DELETE FROM project_locks`); err != nil {
		return fmt.Errorf("delete project_locks: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit fallback tx: %w", err)
	}
	return nil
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
	execCtx, execCancel := context.WithCancel(parentCtx)
	e.activeProjects[p.Project] = true
	e.runningCancels[p.ID] = execCancel
	e.wg.Add(1)
	e.mu.Unlock()

	defer func() {
		execCancel()
		// 先移除内存 active 标记，再删除 DB 占位锁：若顺序相反，新计划会在锁已释放、
		// active 尚未清理的窗口内批准成功，随后启动却撞 ErrProjectBusy 而被保留占位。
		e.mu.Lock()
		delete(e.runningCancels, p.ID)
		delete(e.activeProjects, p.Project)
		e.mu.Unlock()
		e.releaseProjectLockDB(p.Project, p.ID)
		e.wg.Done()
	}()

	runID := "run-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	// 1. 原子认领计划并创建 run：approved -> running 与 plan_runs 插入在同一事务完成。
	// 若期间计划已被 CancelApproved 撤回，认领失败且不产生任何 run，避免 cancelled/halted 分裂。
	if err := e.claimApprovedForExecution(execCtx, p, runID, start); err != nil {
		return err
	}
	p.Status = plan.StatusRunning
	e.events.Publish(Event{
		Type:    "run_started",
		PlanID:  p.ID,
		RunID:   runID,
		Project: p.Project,
		Status:  string(plan.StatusRunning),
		Message: "开始执行已批准计划",
	})

	// 2. 执行前复核现状（若与 Basis 不一致，直接 halted phase=preflight，不回滚，但仍触发经验沉淀与诊断钩子）
	if e.prober != nil {
		if mismatch := e.preflightCheck(execCtx, p); mismatch != "" {
			e.finishRun(context.Background(), runID, p, plan.StatusHalted, "preflight", mismatch, start)
			if e.hooks.OnHalted != nil {
				e.hooks.OnHalted(context.Background(), p, "preflight", mismatch)
			}
			return fmt.Errorf("preflight mismatch: %s", mismatch)
		}
	}

	// 3. 启动整体看门狗 ctx（回滚绝不复用此 ctx）
	watchCtx, watchCancel := context.WithTimeout(execCtx, e.watchdogDuration(p))
	defer watchCancel()

	// 4. 逐波次、波次内逐台执行
	// executedIrreversible 必须覆盖整个 Execute 生命周期：同一服务器跨波次再次出现、
	// 或前一灰度波次已进入不可逆步骤后后续波次失败，都不能再被自动回滚。
	executedIrreversible := make(map[string]map[string]bool)
	for _, wave := range p.Waves {
		var deployStartedTargets []plan.TargetSnapshot

		for _, target := range wave.Targets {
			// 严格使用批准时锁定的目标快照构造通道，不再查询可能已变化的实时清单。
			srv := serverFromSnapshot(target)
			ch, err := e.channels.ForServer(srv)
			if err != nil {
				reason := fmt.Sprintf("连接 %s 失败: %s", target.Server, e.scrubber.Scrub(err.Error()))
				e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "connect", reason, start)
				return fmt.Errorf("%s", reason)
			}

			// Precheck
			for _, st := range target.Precheck {
				if err := e.runStep(watchCtx, ch, runID, p, wave.Index, target.Server, "precheck", st, false, nil); err != nil {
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
				if err := e.runStep(watchCtx, ch, runID, p, wave.Index, target.Server, "deploy", st, true, executedIrreversible); err != nil {
					e.haltAndRollback(runID, p, wave.Index, deployStartedTargets, executedIrreversible, "deploy", err.Error(), start)
					return err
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

// isRetryableStartupFailure 区分可重试/可恢复保留 approved 占位的启动错误：
// 仅已知哨兵/错误类型（停机、项目忙、context 取消/超时、数据库连接错误及 SQLite
// BUSY/LOCKED/IOERR/PROTOCOL 错误码）视为瞬时；不再用 timeout/temporary/unavailable
// 等宽泛子串匹配，避免确定性错误被误保留占位。
type sqliteErrorCoder interface {
	Code() int
}

func isRetryableStartupFailure(cause error) bool {
	if cause == nil {
		return false
	}
	if errors.Is(cause, ErrShuttingDown) ||
		errors.Is(cause, ErrProjectBusy) ||
		errors.Is(cause, plan.ErrProjectBusy) ||
		errors.Is(cause, context.Canceled) ||
		errors.Is(cause, context.DeadlineExceeded) ||
		errors.Is(cause, sql.ErrConnDone) ||
		errors.Is(cause, driver.ErrBadConn) {
		return true
	}
	var coded sqliteErrorCoder
	if errors.As(cause, &coded) {
		switch coded.Code() & 0xff {
		case 5, 6, 10, 15: // SQLITE_BUSY, SQLITE_LOCKED, SQLITE_IOERR, SQLITE_PROTOCOL
			return true
		}
	}
	return false
}

// RecordStartupFailure 在异步启动执行器失败（计划仍为 approved）时分类处理：
//   - ErrShuttingDown / ErrProjectBusy / 瞬时 DB 错误：保留 approved 与批准占位锁，
//     供停机恢复或后续重试，绝不误标 failed 或删除合法占位；
//   - 确定性启动失败（如哈希不匹配）：原子置 failed、释放占位锁并记录 execute_start run 与 SSE 告警。
func (e *Engine) RecordStartupFailure(ctx context.Context, planID string, cause error) error {
	p, err := e.plans.Get(ctx, planID)
	if err != nil {
		return err
	}
	if p.Status != plan.StatusApproved {
		return nil
	}
	msg := e.scrubber.Scrub(cause.Error())
	if isRetryableStartupFailure(cause) {
		log.Printf("plan %s startup failure is retryable (%s); keeping approved reservation for recovery/retry", planID, msg)
		return nil
	}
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

// LaunchApprovedPlan 异步启动一份 approved 计划；启动失败按 R11 分类处理。
// 看板批准、对话批准、人工「启动已批准计划」入口与启动恢复补启动共用该路径。
func (e *Engine) LaunchApprovedPlan(planID string) {
	go func(id string) {
		if err := e.Execute(context.Background(), id); err != nil {
			if failErr := e.RecordStartupFailure(context.Background(), id, err); failErr != nil {
				msg := e.scrubber.Scrub(err.Error())
				log.Printf("plan %s execution start failed: %s (record failure: %s)", id, msg, e.scrubber.Scrub(failErr.Error()))
				e.events.Publish(Event{
					Type:    "plan_failed",
					PlanID:  id,
					Phase:   "execute_start",
					Status:  string(plan.StatusFailed),
					Message: "执行启动失败: " + msg,
				})
			}
		}
	}(planID)
}

// LaunchRetainedApprovedPlans 在启动恢复完成后，为保留的空闲 approved 计划补启动。
// 只选择仍持有自身批准占位锁且没有 running run 的 approved 计划；认领失败仍走
// Execute/RecordStartupFailure 的 R11 分类，不会绕开哈希与锁校验。
func (e *Engine) LaunchRetainedApprovedPlans(ctx context.Context) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, `
SELECT p.id FROM plans p
JOIN project_locks l ON l.project = p.project AND l.plan_id = p.id
WHERE p.status = ?
  AND NOT EXISTS (SELECT 1 FROM plan_runs r WHERE r.plan_id = p.id AND r.status = ?)
ORDER BY p.id`, string(plan.StatusApproved), string(plan.StatusRunning))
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
	for _, id := range ids {
		e.LaunchApprovedPlan(id)
	}
	return ids, nil
}

// claimApprovedForExecution 在单个 SQLite 事务内完成项目锁校验/占位、
// approved -> running 状态认领与 plan_runs 插入，彻底关闭“复核期间仍为 approved
// 而被 CancelApproved 并发撤回”导致 plans=cancelled 与 plan_runs=halted 分裂的窗口。
func (e *Engine) claimApprovedForExecution(ctx context.Context, p *plan.Plan, runID string, start time.Time) error {
	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx,
		`UPDATE plans SET status = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(plan.StatusRunning), nowStr, p.ID, string(plan.StatusApproved),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM plans WHERE id = ?`, p.ID).Scan(&status)
		if err == sql.ErrNoRows {
			return plan.ErrNotFound
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("%w: plan %s status is %s (want approved)", plan.ErrInvalidState, p.ID, status)
	}

	var project string
	if err := tx.QueryRowContext(ctx, `SELECT project FROM plans WHERE id = ?`, p.ID).Scan(&project); err != nil {
		return err
	}

	// 沿用批准阶段的占位锁；也兼容历史 approved 计划或 Dispose 继续执行时无锁的情况。
	res, err = tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO project_locks(project, plan_id, acquired_at) VALUES(?, ?, ?)`,
		project, p.ID, nowStr,
	)
	if err != nil {
		return err
	}
	n, _ = res.RowsAffected()
	if n != 1 {
		var owner string
		if err := tx.QueryRowContext(ctx,
			`SELECT plan_id FROM project_locks WHERE project = ?`, project,
		).Scan(&owner); err != nil {
			return err
		}
		if owner != p.ID {
			return fmt.Errorf("%w: %s", ErrProjectBusy, project)
		}
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO plan_runs(id, plan_id, project, status, phase, started_at)
VALUES(?, ?, ?, ?, ?, ?)`,
		runID, p.ID, project, string(plan.StatusRunning), "preflight", start.UTC().Format(time.RFC3339Nano),
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	p.Project = project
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
	executedIrreversible map[string]map[string]bool,
) error {
	isIrr := phase == "deploy" && st.Irreversible
	startRec := StepRecord{
		RunID:         runID,
		PlanID:        p.ID,
		WaveIndex:     waveIdx,
		Server:        server,
		Phase:         phase,
		StepName:      st.Name,
		Command:       st.Run,
		DeployStarted: deployStarted,
		Irreversible:  isIrr,
		Status:        "started",
	}
	if err := e.recordStep(context.Background(), startRec); err != nil && isIrr {
		return fmt.Errorf("不可逆步骤 %q 标记落库失败，拒绝执行: %w", st.Name, err)
	}
	// 进入不可逆步骤之前先落库并在内存登记，步骤失败/超时/进程中断都视为已不可自动回滚。
	if isIrr && executedIrreversible != nil {
		if executedIrreversible[server] == nil {
			executedIrreversible[server] = make(map[string]bool)
		}
		executedIrreversible[server][st.Name] = true
	}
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
		Irreversible:  isIrr,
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
	executedIrreversible map[string]map[string]bool,
	phase, reason string,
	start time.Time,
) {
	if e.IsShuttingDown() {
		phase = "shutdown"
		reason = "协调端优雅停机，已中止执行: " + reason
	}

	rbCtx, rbCancel := context.WithTimeout(context.Background(), e.cfg.RollbackTimeout)
	defer rbCancel()

	rollbackFailed := false
	var rbErrors []string
	var manualNotes []string
	manualNoted := make(map[string]bool)

	// 逆序回滚当前波次中 deploy_started=true 的机器；同样只使用锁定快照连接，不受实时清单变化影响。
	// 已进入声明不可逆步骤的目标严格排除在自动回滚之外，只给出计划写明的人工处置指引。
	for i := len(deployStartedTargets) - 1; i >= 0; i-- {
		target := deployStartedTargets[i]
		if steps := executedIrreversible[target.Server]; len(steps) > 0 {
			if !manualNoted[target.Server] {
				notes := manualHandlingNotes(p, target.Server, steps)
				manualNotes = append(manualNotes, fmt.Sprintf("%s: %s", target.Server, strings.Join(notes, "; ")))
				manualNoted[target.Server] = true
			}
			continue
		}
		srv := serverFromSnapshot(target)
		ch, err := e.channels.ForServer(srv)
		if err != nil {
			rollbackFailed = true
			rbErrors = append(rbErrors, target.Server+": "+e.scrubber.Scrub(err.Error()))
			continue
		}
		for _, st := range target.Rollback {
			if err := e.runStep(rbCtx, ch, runID, p, waveIdx, target.Server, "rollback", st, true, nil); err != nil {
				rollbackFailed = true
				rbErrors = append(rbErrors, target.Server+": "+err.Error())
				break
			}
		}
	}
	// 不可逆步骤可能发生在更早的成功波次（例如灰度已成功、正式波失败），
	// 即使该服务器不在当前失败波次中，也必须在 halt 结论里保留人工处置指引。
	var irrServers []string
	for server := range executedIrreversible {
		if !manualNoted[server] {
			irrServers = append(irrServers, server)
		}
	}
	sort.Strings(irrServers)
	for _, server := range irrServers {
		manualNotes = append(manualNotes, fmt.Sprintf("%s: %s", server,
			strings.Join(manualHandlingNotes(p, server, executedIrreversible[server]), "; ")))
	}
	if len(manualNotes) > 0 {
		reason = reason + " | 已进入不可逆步骤，跳过自动回滚并需人工处置: " + strings.Join(manualNotes, " | ")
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

func manualHandlingNotes(p *plan.Plan, server string, steps map[string]bool) []string {
	var notes []string
	covered := make(map[string]bool)
	for _, ir := range p.Irreversible {
		if !steps[ir.Step] {
			continue
		}
		if ir.Server != "" && ir.Server != server {
			continue
		}
		covered[ir.Step] = true
		handling := strings.TrimSpace(ir.FailureHandling)
		if handling == "" {
			handling = "未写明失败处理方式，请立即人工处置"
		}
		notes = append(notes, fmt.Sprintf("%s: %s", ir.Step, handling))
	}
	var missing []string
	for step := range steps {
		if !covered[step] {
			missing = append(missing, step)
		}
	}
	sort.Strings(missing)
	for _, step := range missing {
		notes = append(notes, fmt.Sprintf("%s: 不可逆步骤无自动回滚，请人工处置", step))
	}
	return notes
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

func (e *Engine) recordStep(ctx context.Context, r StepRecord) error {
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
	irr := 0
	if r.Irreversible {
		irr = 1
	}
	_, err := e.db.ExecContext(ctx, `
INSERT INTO run_steps(run_id, plan_id, wave_index, server, phase, step_name, command, deploy_started, irreversible, status, exit_code, timed_out, output, verdict, verdict_reason, duration_ms, created_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.RunID, r.PlanID, r.WaveIndex, r.Server, r.Phase, r.StepName, r.Command,
		ds, irr, r.Status, r.ExitCode, to, r.Output, r.Verdict, r.VerdictReason, r.DurationMs,
		r.CreatedAt.Format(time.RFC3339Nano),
	)
	return err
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

// serverFromSnapshot 从锁定目标快照构造通道所需的 inventory.Server，
// 确保批准后修改或删除实时清单不会改变执行/回滚目标或阻断回滚。
func serverFromSnapshot(target plan.TargetSnapshot) inventory.Server {
	return inventory.Server{
		Name:    target.Server,
		Address: target.Address,
		OS:      target.OS,
		Access: inventory.AccessSpec{
			Type:       target.AccessType,
			URL:        target.AccessURL,
			User:       target.AccessUser,
			Port:       target.AccessPort,
			Credential: target.Credential,
		},
		Tags: append([]string(nil), target.Tags...),
	}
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
SELECT id, run_id, plan_id, wave_index, server, phase, step_name, command, deploy_started, irreversible, status, exit_code, timed_out, output, verdict, verdict_reason, duration_ms, created_at
FROM run_steps WHERE run_id = ? ORDER BY id ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StepRecord
	for rows.Next() {
		var r StepRecord
		var ds, irr, to int
		var created string
		if err := rows.Scan(&r.ID, &r.RunID, &r.PlanID, &r.WaveIndex, &r.Server, &r.Phase, &r.StepName, &r.Command, &ds, &irr, &r.Status, &r.ExitCode, &to, &r.Output, &r.Verdict, &r.VerdictReason, &r.DurationMs, &created); err != nil {
			return nil, err
		}
		r.DeployStarted = ds != 0
		r.Irreversible = irr != 0
		r.TimedOut = to != 0
		r.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, r)
	}
	return out, rows.Err()
}
