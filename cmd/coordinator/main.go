package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/config"
	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/knowledge"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/patrol"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
	"github.com/qiq-mine/coordinator/internal/store"
	"github.com/qiq-mine/coordinator/internal/suggest"
	"github.com/qiq-mine/coordinator/internal/tools"
	"github.com/qiq-mine/coordinator/internal/web"
	webassets "github.com/qiq-mine/coordinator/web"
)

func main() {
	cfg, err := config.LoadFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	scrubber := redact.NewScrubber()
	for _, secret := range cfg.Secrets() {
		scrubber.Register(secret)
	}

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		log.Fatalf("mkdir data dir: %v", err)
	}

	// 打开双 SQLite：coordinator.db（业务数据）与 adk_sessions.db（智能体会话）
	mainDB, err := store.Open(filepath.Join(cfg.DataDir, "coordinator.db"))
	if err != nil {
		log.Fatalf("open coordinator.db: %v", err)
	}
	defer mainDB.Close()
	if err := store.Migrate(context.Background(), mainDB); err != nil {
		log.Fatalf("migrate coordinator.db: %v", err)
	}

	sessionDB, err := store.Open(filepath.Join(cfg.DataDir, "adk_sessions.db"))
	if err != nil {
		log.Fatalf("open adk_sessions.db: %v", err)
	}
	defer sessionDB.Close()
	if err := store.MigrateSessions(context.Background(), sessionDB); err != nil {
		log.Fatalf("migrate adk_sessions.db: %v", err)
	}

	// 清单仓库
	repoDir := filepath.Join(cfg.DataDir, "inventory")
	gitRepo := inventory.NewGitRepo(repoDir, cfg.InventoryRepoURL, "main", cfg.GitLabToken, scrubber)
	invMgr := inventory.NewManager(gitRepo)
	if err := gitRepo.EnsureCloned(context.Background()); err != nil {
		log.Printf("warning: inventory clone/pull skipped or failed: %s", scrubber.Scrub(err.Error()))
	} else if _, err := invMgr.Load(context.Background()); err != nil {
		log.Printf("warning: inventory load failed: %s", scrubber.Scrub(err.Error()))
	}

	// 通道、探测、观测、部署手册、计划
	creds := channel.NewCredentialResolverWithRoot(scrubber, cfg.SecretRoot)
	kh := channel.NewKnownHostsStore(mainDB)
	chReg := channel.NewRegistry(creds, kh, scrubber, cfg.InvestigateMode)
	prober := probe.NewProber(chReg, 30*time.Second)
	obsStore := observe.NewStore(mainDB)
	suggestStore := suggest.NewStore(mainDB)
	knowStore := knowledge.NewStore(gitRepo, scrubber)
	rbStore := runbook.NewStore(gitRepo)
	planStore := plan.NewStore(mainDB)

	// 模型适配（未配置时自动降级为只读安全模式）
	var chatModel agents.ChatModel
	if cfg.ModelBaseURL != "" && cfg.ModelName != "" {
		chatModel = &agents.OpenAICompatModel{
			BaseURL:  cfg.ModelBaseURL,
			APIKey:   cfg.ModelAPIKey,
			Model:    cfg.ModelName,
			Thinking: cfg.ModelThinking,
			Timeout:  cfg.ModelTimeout,
			Scrubber: scrubber,
		}
	}

	readOnly := tools.NewReadOnlyToolset(invMgr, rbStore, prober, obsStore, chReg, planStore, nil, scrubber)
	readOnly.SetKnowledge(knowStore)
	readOnly.SetArtifactStore(cfg.ArtifactStoreURL, cfg.ArtifactStoreSecret)
	actions := tools.NewActionToolset(planStore)
	actions.SetKnowledge(knowStore)
	sessions := agents.NewSessionStore(sessionDB)
	agentRT := agents.NewRuntime(chatModel, readOnly, actions, invMgr, rbStore, planStore, scrubber)
	agentRT.SetKnowledge(knowStore)
	agentRT.SetSessions(sessions)

	// 执行器：始终使用带围栏的 Verifier；未配置模型或调用异常时一律兜底为 doubt 并停下回滚
	verifier := agentRT.Verifier()
	execEngine := executor.NewEngine(
		mainDB, planStore, invMgr, chReg, prober, obsStore, verifier, scrubber, executor.NewEventBus(),
		executor.Config{
			StepDefaultTimeout:   cfg.StepDefaultTimeout,
			MinWatchdogThreshold: cfg.MinWatchdogThreshold,
			RollbackTimeout:      cfg.RollbackTimeout,
		},
	)
	// 回填 executor 引用给只读工具集 read_run_log 与项目互斥检查
	readOnly = tools.NewReadOnlyToolset(invMgr, rbStore, prober, obsStore, chReg, planStore, execEngine, scrubber)
	readOnly.SetKnowledge(knowStore)
	readOnly.SetArtifactStore(cfg.ArtifactStoreURL, cfg.ArtifactStoreSecret)
	actions.SetProjectBusyChecker(execEngine.IsProjectBusy)
	agentRT = agents.NewRuntime(chatModel, readOnly, actions, invMgr, rbStore, planStore, scrubber)
	agentRT.SetKnowledge(knowStore)
	agentRT.SetSessions(sessions)

	// 串联经验沉淀钩子与停下/失败后自动诊断闭环
	knowHooks := knowStore.ExecutorHooks()
	runDiagnosis := func(ctx context.Context, p *plan.Plan, phase, reason string) {
		diag, err := agentRT.Diagnose(ctx, p.ID)
		if err != nil {
			log.Printf("diagnosis failed for plan %s (%s): %s", p.ID, phase, scrubber.Scrub(err.Error()))
			return
		}
		log.Printf("diagnosis for plan %s (%s): %s", p.ID, phase, diag.Summary)
		execEngine.Events().Publish(executor.Event{
			Type:    "diagnosis",
			PlanID:  p.ID,
			Project: p.Project,
			Phase:   phase,
			Status:  string(p.Status),
			Message: diag.Summary,
		})
	}
	execEngine.SetHooks(executor.Hooks{
		OnSucceeded: knowHooks.OnSucceeded,
		OnHalted: func(ctx context.Context, p *plan.Plan, phase, reason string) {
			if knowHooks.OnHalted != nil {
				knowHooks.OnHalted(ctx, p, phase, reason)
			}
			runDiagnosis(ctx, p, phase, reason)
		},
		OnFailed: func(ctx context.Context, p *plan.Plan, phase, reason string) {
			if knowHooks.OnFailed != nil {
				knowHooks.OnFailed(ctx, p, phase, reason)
			}
			runDiagnosis(ctx, p, phase, reason)
		},
		OnRestartRecovered: func(ctx context.Context, plans []*plan.Plan) {
			if knowHooks.OnRestartRecovered != nil {
				knowHooks.OnRestartRecovered(ctx, plans)
			}
			for _, p := range plans {
				if p == nil {
					continue
				}
				runDiagnosis(ctx, p, "process_restarted", "协调端进程重启，未自动续跑")
			}
		},
	})

	// 启动恢复：遗留 running 计划一律置 halted(process_restarted)，绝不自动续跑；
	// 保留的空闲 approved 计划在恢复完成后补启动，避免批准占位永久占锁。
	if recovered, err := execEngine.RecoverOnStartup(context.Background()); err != nil {
		log.Fatalf("recover on startup: %v", err)
	} else if len(recovered) > 0 {
		log.Printf("recovered %d interrupted plans to halted(process_restarted): %v", len(recovered), recovered)
	}
	if relaunched, err := execEngine.LaunchRetainedApprovedPlans(context.Background()); err != nil {
		log.Printf("relaunch retained approved plans skipped: %v", err)
	} else if len(relaunched) > 0 {
		log.Printf("relaunching %d retained approved plans: %v", len(relaunched), relaunched)
	}

	patrolScheduler := patrol.New(patrol.Config{
		Interval:       cfg.PatrolInterval,
		Inventory:      invMgr,
		Prober:         prober,
		Observe:        obsStore,
		Suggest:        suggestStore,
		ActiveProjects: execEngine.ActiveProjects,
		Scrubber:       scrubber,
		OnUpdated: func(sum patrol.Summary) {
			execEngine.Events().Publish(executor.Event{
				Type:    "patrol_updated",
				Message: "巡检已完成并更新维护建议",
			})
		},
		Enrich: func(ctx context.Context, cell inventory.CellView, rep probe.CellReport) []string {
			inv, err := chReg.InvestigatorForServer(cell.Server)
			if err != nil {
				return nil
			}
			report, err := inv.Investigate(ctx, "巡检发现不健康："+rep.ServiceStatus)
			if err != nil {
				return nil
			}
			return report.Evidence
		},
	})

	// 内嵌前端静态资源
	staticFS, err := webassets.DistFS()
	if err != nil {
		log.Fatalf("load embedded web dist: %v", err)
	}

	// 优雅停机信号上下文：同时注入 SSE，使停机时优先关闭 /api/events 长连接。
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	webSrv := web.NewServer(web.Config{
		OperatorToken: cfg.OperatorToken,
		Scrubber:      scrubber,
		Inventory:     invMgr,
		Observe:       obsStore,
		KnownHosts:    kh,
		Plans:         planStore,
		Executor:      execEngine,
		Agents:        agentRT,
		Suggestions:   suggestStore,
		Patrol:        patrolScheduler,
		StaticFS:      staticFS,
		ShutdownCtx:   sigCtx,
	})

	httpSrv := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: webSrv.Handler(),
	}

	// 优雅停机
	go patrolScheduler.Start(sigCtx)

	go func() {
		log.Printf("coordinator listening on http://%s (investigate=%s)", cfg.ListenAddr, cfg.InvestigateMode)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-sigCtx.Done()
	log.Println("shutting down coordinator...")
	// HTTP 停机与执行器停机并发启动：不能等 HTTP Shutdown 返回后才取消执行器，
	// 否则长连接/慢请求会挤占执行器回滚预算。两者各自使用独立超时。
	httpShutdownCtx, cancelHTTP := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelHTTP()
	execShutdownCtx, cancelExec := context.WithTimeout(context.Background(), cfg.RollbackTimeout+30*time.Second)
	defer cancelExec()

	execDone := make(chan error, 1)
	go func() {
		execDone <- execEngine.Shutdown(execShutdownCtx)
	}()

	if err := httpSrv.Shutdown(httpShutdownCtx); err != nil {
		log.Printf("http shutdown error: %v", err)
	}
	if err := <-execDone; err != nil {
		log.Printf("executor shutdown error: %v", err)
	}
}
