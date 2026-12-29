package web

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/agents"
	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/patrol"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/suggest"
)

// Server 提供 coordinator HTTP API、SSE 与静态前端托管。
type Server struct {
	guard       *TokenGuard
	scrubber    *redact.Scrubber
	inv         *inventory.Manager
	obs         *observe.Store
	kh          *channel.KnownHostsStore
	plans       *plan.Store
	exec        *executor.Engine
	agents      *agents.Runtime
	suggest     *suggest.Store
	patrol      *patrol.Patrol
	staticFS    fs.FS
	mux         *http.ServeMux
	shutdownCtx context.Context
}

// Config 汇总 Web Server 依赖。
type Config struct {
	OperatorToken string
	Scrubber      *redact.Scrubber
	Inventory     *inventory.Manager
	Observe       *observe.Store
	KnownHosts    *channel.KnownHostsStore
	Plans         *plan.Store
	Executor      *executor.Engine
	Agents        *agents.Runtime
	Suggestions   *suggest.Store
	Patrol        *patrol.Patrol
	StaticFS      fs.FS
	ShutdownCtx   context.Context
}

// NewServer 创建 HTTP 服务并注册全部路由。
func NewServer(cfg Config) *Server {
	scrubber := cfg.Scrubber
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	shutdownCtx := cfg.ShutdownCtx
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}
	s := &Server{
		guard:       NewTokenGuard(cfg.OperatorToken),
		scrubber:    scrubber,
		inv:         cfg.Inventory,
		obs:         cfg.Observe,
		kh:          cfg.KnownHosts,
		plans:       cfg.Plans,
		exec:        cfg.Executor,
		agents:      cfg.Agents,
		suggest:     cfg.Suggestions,
		patrol:      cfg.Patrol,
		staticFS:    cfg.StaticFS,
		mux:         http.NewServeMux(),
		shutdownCtx: shutdownCtx,
	}
	if s.agents != nil {
		// 即使未配置执行器也接线：批准回调会释放占位并显式失败，不能留下永久 busy 的 approved 锁。
		s.agents.SetOnPlanApproved(s.startApprovedPlan)
	}
	s.routes()
	return s
}

// startApprovedPlan 是看板批准、对话批准与人工「启动已批准计划」入口共用的
// 「批准 → 异步启动纯 Go 执行器」路径；无执行器时释放占位并失败化。
func (s *Server) startApprovedPlan(planID string) {
	if s.exec == nil {
		// 无执行器时不能静默返回让 approved 占位锁永久阻塞项目：释放占位并落为 failed。
		if s.plans != nil {
			if err := s.plans.FailApprovedStartup(context.Background(), planID, "executor not configured"); err != nil {
				log.Printf("plan %s approved but executor is not configured; failed to release reservation: %v", planID, err)
			}
		}
		log.Printf("plan %s approved but executor is not configured; released approval reservation", planID)
		return
	}
	s.exec.LaunchApprovedPlan(planID)
}

// Handler 返回实现 http.Handler 的路由入口。
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) routes() {
	// 只读接口（免口令，输出脱敏）
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /api/matrix", s.handleMatrix)
	s.mux.HandleFunc("GET /api/plans", s.handleListPlans)
	s.mux.HandleFunc("GET /api/plans/{id}", s.handleGetPlan)
	s.mux.HandleFunc("GET /api/plans/{id}/runs", s.handlePlanRuns)
	s.mux.HandleFunc("GET /api/runs/{runID}/steps", s.handleRunSteps)
	s.mux.HandleFunc("GET /api/known-hosts", s.handleListKnownHosts)
	s.mux.HandleFunc("GET /api/suggestions", s.handleListSuggestions)
	s.mux.HandleFunc("GET /api/events", s.handleEventsSSE)

	// 写接口（统一 RequireToken 中间件）
	s.mux.HandleFunc("POST /api/chat", s.guard.RequireToken(s.handleChatSSE))
	s.mux.HandleFunc("POST /api/plans/{id}/approve", s.guard.RequireToken(s.handleApprovePlan))
	s.mux.HandleFunc("POST /api/plans/{id}/start", s.guard.RequireToken(s.handleStartApprovedPlan))
	s.mux.HandleFunc("POST /api/plans/{id}/reject", s.guard.RequireToken(s.handleRejectPlan))
	s.mux.HandleFunc("POST /api/plans/{id}/cancel", s.guard.RequireToken(s.handleCancelPlan))
	s.mux.HandleFunc("POST /api/plans/{id}/resolve", s.guard.RequireToken(s.handleResolvePlan))
	s.mux.HandleFunc("POST /api/plans/{id}/dispose", s.guard.RequireToken(s.handleDisposePlan))
	s.mux.HandleFunc("POST /api/suggestions/{id}/dismiss", s.guard.RequireToken(s.handleDismissSuggestion))
	s.mux.HandleFunc("POST /api/suggestions/{id}/plan", s.guard.RequireToken(s.handlePlanSuggestion))
	s.mux.HandleFunc("DELETE /api/known-hosts/{host}", s.guard.RequireToken(s.handleResetKnownHost))
	s.mux.HandleFunc("POST /api/inventory/reload", s.guard.RequireToken(s.handleReloadInventory))

	// 静态前端托管（SPA 回退到 index.html）
	if s.staticFS != nil {
		fileServer := http.FileServer(http.FS(s.staticFS))
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				http.NotFound(w, r)
				return
			}
			cleanPath := strings.TrimPrefix(r.URL.Path, "/")
			if cleanPath != "" {
				if f, err := s.staticFS.Open(cleanPath); err == nil {
					_ = f.Close()
					fileServer.ServeHTTP(w, r)
					return
				}
			}
			r2 := r.Clone(r.Context())
			r2.URL.Path = "/"
			fileServer.ServeHTTP(w, r2)
		})
	}
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	raw, _ := json.Marshal(v)
	_, _ = w.Write([]byte(s.scrubber.Scrub(string(raw))))
}

func (s *Server) handleReloadInventory(w http.ResponseWriter, r *http.Request) {
	if s.inv == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "inventory manager not configured"})
		return
	}
	inv, err := s.inv.Reload(r.Context())
	if err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"status":      "reloaded",
		"servers":     len(inv.Servers),
		"projects":    len(inv.Projects),
		"deployments": len(inv.Deployments),
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	invLoaded := s.inv != nil && s.inv.Current() != nil
	active := map[string]bool{}
	if s.exec != nil {
		active = s.exec.ActiveProjects()
	}
	payload := map[string]any{
		"status":          "ok",
		"inventoryLoaded": invLoaded,
		"activeProjects":  active,
		"timestamp":       time.Now().UTC(),
	}
	if s.patrol != nil {
		if lr := s.patrol.LastRun(); !lr.IsZero() {
			payload["lastPatrolAt"] = lr.Format(time.RFC3339)
		}
	}
	s.writeJSON(w, http.StatusOK, payload)
}

type matrixCellDTO struct {
	Project       string   `json:"project"`
	Server        string   `json:"server"`
	OS            string   `json:"os"`
	AccessType    string   `json:"accessType"`
	Dir           string   `json:"dir"`
	Port          int      `json:"port,omitempty"`
	Service       string   `json:"service,omitempty"`
	Tags          []string `json:"tags"`
	KeepReleases  int      `json:"keepReleases"`
	Version       string   `json:"version"`
	Status        string   `json:"status"`
	WeakVerify    bool     `json:"weakVerify"`
	DiskUsedPct   int      `json:"diskUsedPct"`
	ServiceStatus string   `json:"serviceStatus"`
	CheckedAt     string   `json:"checkedAt,omitempty"`
	Error         string   `json:"error,omitempty"`
}

func (s *Server) handleMatrix(w http.ResponseWriter, r *http.Request) {
	var inv *inventory.Inventory
	if s.inv != nil {
		inv = s.inv.Current()
	}
	latest := map[inventory.CellKey]probe.CellReport{}
	if s.obs != nil {
		if m, err := s.obs.Latest(r.Context()); err == nil {
			latest = m
		}
	}
	cells := make([]matrixCellDTO, 0)
	if inv != nil {
		for _, d := range inv.Deployments {
			key := inventory.CellKey{Project: d.Project, Server: d.Server}
			cv, ok := s.inv.CellByKey(key)
			if !ok {
				continue
			}
			item := matrixCellDTO{
				Project:      d.Project,
				Server:       d.Server,
				OS:           cv.Server.OS,
				AccessType:   cv.Server.Access.Type,
				Dir:          d.Dir,
				Port:         d.Port,
				Service:      d.Service,
				Tags:         cv.EffectiveTags,
				KeepReleases: d.KeepReleases,
				Version:      probe.StatusUnknown,
				Status:       probe.StatusUnknown,
			}
			if obs, has := latest[key]; has {
				item.Version = obs.Version
				item.Status = obs.Status
				item.WeakVerify = obs.WeakVerify
				item.DiskUsedPct = obs.DiskUsedPct
				item.ServiceStatus = obs.ServiceStatus
				item.Error = s.scrubber.Scrub(obs.Error)
				if !obs.CheckedAt.IsZero() {
					item.CheckedAt = obs.CheckedAt.Format(time.RFC3339)
				}
			}
			cells = append(cells, item)
		}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"cells": cells})
}

func (s *Server) handleListPlans(w http.ResponseWriter, r *http.Request) {
	if s.plans == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"plans": []PlanCardView{}})
		return
	}
	list, err := s.plans.List(r.Context(), 50)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	byID := make(map[string]*plan.Plan, len(list))
	for _, p := range list {
		byID[p.ID] = p
	}
	views := make([]PlanCardView, 0, len(list))
	for _, p := range list {
		views = append(views, BuildPlanCardView(p, byID[p.ParentID], s.scrubber))
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"plans": views})
}

func (s *Server) handleGetPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p, err := s.plans.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	var prev *plan.Plan
	if p.ParentID != "" {
		prev, _ = s.plans.Get(r.Context(), p.ParentID)
	}
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, prev, s.scrubber))
}

func (s *Server) handlePlanRuns(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.exec == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"runs": []executor.RunRecord{}})
		return
	}
	runs, err := s.exec.ListRuns(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if runs == nil {
		runs = []executor.RunRecord{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleRunSteps(w http.ResponseWriter, r *http.Request) {
	runID := r.PathValue("runID")
	if s.exec == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"steps": []executor.StepRecord{}})
		return
	}
	steps, err := s.exec.ListSteps(r.Context(), runID)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if steps == nil {
		steps = []executor.StepRecord{}
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
}

func (s *Server) handleListKnownHosts(w http.ResponseWriter, r *http.Request) {
	if s.kh == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"hosts": []channel.KnownHostRecord{}})
		return
	}
	list, err := s.kh.List(r.Context())
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"hosts": list})
}

func (s *Server) handleResetKnownHost(w http.ResponseWriter, r *http.Request) {
	host := r.PathValue("host")
	if s.kh == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "known_hosts store not configured"})
		return
	}
	if err := s.kh.Reset(r.Context(), host); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "reset", "host": host})
}

func (s *Server) handleApprovePlan(w http.ResponseWriter, r *http.Request) {
	if s.exec == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "executor not configured"})
		return
	}
	if s.exec.IsShuttingDown() {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "coordinator is shutting down; new approvals are rejected"})
		return
	}
	id := r.PathValue("id")
	var body struct {
		Hash string `json:"hash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	existing, err := s.plans.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if s.exec != nil {
		if busy, err := s.exec.IsProjectBusy(r.Context(), existing.Project); err == nil && busy {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "项目正忙，已有计划正在执行，请等待当前执行完成"})
			return
		}
	}
	if err := s.plans.ApprovePlan(r.Context(), id, body.Hash); err != nil {
		status := http.StatusConflict
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		msg := err.Error()
		if errors.Is(err, plan.ErrProjectBusy) {
			msg = "项目正忙，已有计划正在执行，请等待当前执行完成"
		}
		s.writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	p, err := s.plans.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// 异步触发纯 Go 执行器（与对话批准共用同一条启动路径）
	s.startApprovedPlan(id)
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleStartApprovedPlan(w http.ResponseWriter, r *http.Request) {
	if s.exec == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "executor not configured"})
		return
	}
	if s.exec.IsShuttingDown() {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "coordinator is shutting down; cannot start approved plans"})
		return
	}
	id := r.PathValue("id")
	p, err := s.plans.Get(r.Context(), id)
	if err != nil {
		status := http.StatusNotFound
		if !errors.Is(err, plan.ErrNotFound) {
			status = http.StatusInternalServerError
		}
		s.writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	if p.Status != plan.StatusApproved {
		status := http.StatusConflict
		s.writeJSON(w, status, map[string]string{"error": "only approved plans can be started; current status is " + string(p.Status)})
		return
	}
	s.startApprovedPlan(id)
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleRejectPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.plans.RejectPlan(r.Context(), id, body.Reason); err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	p, _ := s.plans.Get(r.Context(), id)
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleCancelPlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.plans.CancelApproved(r.Context(), id); err != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	p, _ := s.plans.Get(r.Context(), id)
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleDisposePlan(w http.ResponseWriter, r *http.Request) {
	if s.exec == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "executor not configured"})
		return
	}
	id := r.PathValue("id")
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	// 客户端断开不应取消已经开始的人工回滚；停机取消由执行器租约 context 负责。
	if err := s.exec.Dispose(context.WithoutCancel(r.Context()), id, body.Action); err != nil {
		status := http.StatusInternalServerError
		switch {
		case errors.Is(err, executor.ErrProjectBusy), errors.Is(err, plan.ErrProjectBusy), errors.Is(err, plan.ErrInvalidState):
			status = http.StatusConflict
		case errors.Is(err, plan.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, executor.ErrShuttingDown):
			status = http.StatusServiceUnavailable
		}
		s.writeJSON(w, status, map[string]string{"error": s.scrubber.Scrub(err.Error())})
		return
	}
	p, err := s.plans.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleResolvePlan(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.plans.ResolveFailed(r.Context(), id, body.Note); err != nil {
		msg := err.Error()
		if errors.Is(err, plan.ErrProjectBusy) {
			msg = "项目正忙（Dispose 回滚进行中），请等待回滚结束后再人工闭环"
		}
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": s.scrubber.Scrub(msg)})
		return
	}
	p, _ := s.plans.Get(r.Context(), id)
	s.writeJSON(w, http.StatusOK, BuildPlanCardView(p, nil, s.scrubber))
}

func (s *Server) handleListSuggestions(w http.ResponseWriter, r *http.Request) {
	if s.suggest == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"suggestions": []suggest.Suggestion{}})
		return
	}
	status := suggest.Status(strings.TrimSpace(r.URL.Query().Get("status")))
	list, err := s.suggest.List(r.Context(), status, 100)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"suggestions": list})
}

func (s *Server) handleDismissSuggestion(w http.ResponseWriter, r *http.Request) {
	if s.suggest == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "suggestions store not configured"})
		return
	}
	id := r.PathValue("id")
	if err := s.suggest.Transition(r.Context(), id, suggest.StatusDismissed, ""); err != nil {
		status := http.StatusInternalServerError
		if err == suggest.ErrNotFound {
			status = http.StatusNotFound
		}
		s.writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	item, err := s.suggest.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, item)
}

func (s *Server) handlePlanSuggestion(w http.ResponseWriter, r *http.Request) {
	if s.suggest == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "suggestions store not configured"})
		return
	}
	id := r.PathValue("id")
	item, err := s.suggest.Get(r.Context(), id)
	if err != nil {
		status := http.StatusInternalServerError
		if err == suggest.ErrNotFound {
			status = http.StatusNotFound
		}
		s.writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}

	var body struct {
		PlanID string `json:"planId"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	prompt := "请根据维护建议出计划：" + item.Title
	if item.Detail != "" {
		prompt += "（" + item.Detail + "）"
	}

	// 若调用方显式指定了已存在的 planId，先校验计划存在后再标记建议为 planned。
	if strings.TrimSpace(body.PlanID) != "" {
		planID := strings.TrimSpace(body.PlanID)
		if s.plans != nil {
			if _, err := s.plans.Get(r.Context(), planID); err != nil {
				s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "referenced plan not found: " + err.Error()})
				return
			}
		}
		if err := s.suggest.Transition(r.Context(), id, suggest.StatusPlanned, planID); err != nil {
			s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		updated, err := s.suggest.Get(r.Context(), id)
		if err != nil {
			s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		s.writeJSON(w, http.StatusOK, map[string]any{
			"suggestion": updated,
			"prompt":     prompt,
		})
		return
	}

	// 默认路径：先真正走规划入口生成待批准计划，成功后再把建议标成 planned 并写入 planId。
	if s.agents == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "planning runtime not configured; suggestion kept open"})
		return
	}
	p, valErrs, err := s.agents.PlanFromPrompt(r.Context(), item.Project, prompt)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": s.scrubber.Scrub(err.Error())})
		return
	}
	if p == nil || p.Status != plan.StatusPendingApproval {
		var msgs []string
		for _, ve := range valErrs {
			msgs = append(msgs, ve.Error())
		}
		msg := "计划校验未通过，建议保持 open"
		if len(msgs) > 0 {
			msg += "：" + strings.Join(msgs, "；")
		}
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": s.scrubber.Scrub(msg)})
		return
	}

	if err := s.suggest.Transition(r.Context(), id, suggest.StatusPlanned, p.ID); err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	updated, err := s.suggest.Get(r.Context(), id)
	if err != nil {
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{
		"suggestion": updated,
		"plan":       BuildPlanCardView(p, nil, s.scrubber),
		"prompt":     prompt,
	})
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := prepareSSE(w)
	if !ok {
		return
	}
	if s.exec == nil {
		writeSSE(w, flusher, s.scrubber, "ping", map[string]string{"status": "ok"})
		select {
		case <-r.Context().Done():
		case <-s.shutdownCtx.Done():
		}
		return
	}
	ch, cancel := s.exec.Events().Subscribe()
	defer cancel()

	writeSSE(w, flusher, s.scrubber, "connected", map[string]string{"status": "ok"})
	for {
		if s.shutdownCtx.Err() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.shutdownCtx.Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			writeSSE(w, flusher, s.scrubber, ev.Type, ev)
		}
	}
}

func (s *Server) handleChatSSE(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Message   string `json:"message"`
		SessionID string `json:"sessionId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json body"})
		return
	}
	flusher, ok := prepareSSE(w)
	if !ok {
		return
	}
	if s.agents == nil {
		writeSSE(w, flusher, s.scrubber, "text", map[string]string{"text": "智能体运行时未配置"})
		writeSSE(w, flusher, s.scrubber, "done", map[string]string{})
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if s.shutdownCtx != nil {
		stopShutdown := context.AfterFunc(s.shutdownCtx, cancel)
		defer stopShutdown()
	}
	_ = s.agents.ChatStreamSession(ctx, body.SessionID, body.Message, func(ev agents.StreamEvent) {
		switch ev.Type {
		case "plan_card":
			if p, ok := ev.PlanCard.(*plan.Plan); ok {
				writeSSE(w, flusher, s.scrubber, "plan_card", BuildPlanCardView(p, nil, s.scrubber))
				return
			}
			writeSSE(w, flusher, s.scrubber, "plan_card", ev.PlanCard)
		default:
			writeSSE(w, flusher, s.scrubber, ev.Type, ev)
		}
	})
}
