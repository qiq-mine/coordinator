package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/knowledge"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
	"github.com/qiq-mine/coordinator/internal/tools"
)

// ToolTraceEvent 描述对话流中展示的单条只读工具调用轨迹（对应 Claude Code 风格可折叠终端块）。
type ToolTraceEvent struct {
	ToolName   string `json:"toolName"`
	Summary    string `json:"summary"`
	Output     string `json:"output"`
	DurationMs int64  `json:"durationMs"`
}

// StreamEvent 描述对话 SSE 流上的事件。
type StreamEvent struct {
	Type     string          `json:"type"` // tool_trace | text | plan_card | error | done
	Text     string          `json:"text,omitempty"`
	Trace    *ToolTraceEvent `json:"trace,omitempty"`
	PlanCard any             `json:"planCard,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// DiagnosisReport 描述执行停下后的诊断结论。
type DiagnosisReport struct {
	PlanID   string   `json:"planId"`
	Summary  string   `json:"summary"`
	Evidence []string `json:"evidence"`
	Options  []string `json:"options"`
}

// Runtime 汇总总管、规划、验证判定与诊断智能体运行时。
type Runtime struct {
	model          ChatModel
	readOnly       *tools.ReadOnlyToolset
	actions        *tools.ActionToolset
	inv            *inventory.Manager
	rb             *runbook.Store
	plans          *plan.Store
	know           *knowledge.Store
	scrubber       *redact.Scrubber
	sessions       *SessionStore
	onPlanApproved func(planID string)
}

// SetOnPlanApproved 注册对话批准计划后的执行启动回调，使对话批准与看板批准共用同一条执行路径。
func (r *Runtime) SetOnPlanApproved(fn func(planID string)) {
	r.onPlanApproved = fn
}

// SetKnowledge 注入经验沉淀 Store（用于规划、诊断与验证判定注入最近经验及沉淀诊断结论）。
func (r *Runtime) SetKnowledge(k *knowledge.Store) {
	r.know = k
}

// SetSessions 注入对话会话存储。未注入时对话仍可工作，只是没有跨请求记忆。
func (r *Runtime) SetSessions(s *SessionStore) {
	r.sessions = s
}

// KnowledgeContext 返回指定项目与相关机器的受限经验上下文（项目最近 15 条，机器各最近 10 条）。
func (r *Runtime) KnowledgeContext(project string, servers []string) string {
	if r.know == nil {
		return ""
	}
	return r.know.FormatContext(project, servers)
}

// KnowledgeContextForProject 从当前清单收集该项目部署的全部机器，返回受限经验上下文（项目 15 条，每台机器 10 条）。
func (r *Runtime) KnowledgeContextForProject(project string) string {
	if r.know == nil || project == "" {
		return ""
	}
	var servers []string
	if r.inv != nil {
		if inv := r.inv.Current(); inv != nil {
			for _, d := range inv.Deployments {
				if d.Project == project {
					servers = append(servers, d.Server)
				}
			}
		}
	}
	return r.KnowledgeContext(project, servers)
}

func (r *Runtime) knowledgeContextForMessage(message string) string {
	if r.know == nil || r.inv == nil || r.inv.Current() == nil {
		return ""
	}
	inv := r.inv.Current()
	var parts []string
	seen := map[string]bool{}
	for _, proj := range inv.Projects {
		if proj.Name != "" && strings.Contains(message, proj.Name) && !seen[proj.Name] {
			seen[proj.Name] = true
			if kctx := r.KnowledgeContextForProject(proj.Name); kctx != "" {
				parts = append(parts, kctx)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// NewRuntime 创建智能体运行时。
func NewRuntime(
	model ChatModel,
	readOnly *tools.ReadOnlyToolset,
	actions *tools.ActionToolset,
	inv *inventory.Manager,
	rb *runbook.Store,
	plans *plan.Store,
	scrubber *redact.Scrubber,
) *Runtime {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	return &Runtime{
		model:    model,
		readOnly: readOnly,
		actions:  actions,
		inv:      inv,
		rb:       rb,
		plans:    plans,
		scrubber: scrubber,
	}
}

// Verifier 返回接入了防注入围栏与兜底逻辑的判定智能体。
func (r *Runtime) Verifier() *ModelVerifier {
	v := NewModelVerifier(r.model, r.scrubber)
	v.SetKnowledge(r.know)
	return v
}

// PlanWithRetry 根据规划意图构建并校验计划；若校验失败，携带错误信息最多重试 2 次，仍不通过则置为 blocked。
func (r *Runtime) PlanWithRetry(
	ctx context.Context,
	project string,
	version string,
	parentID string,
	artifactMeta *artifact.Meta,
	intentFn func(ctx context.Context, attempt int, prevErrs []plan.ValidationError) (plan.Intent, error),
) (*plan.Plan, []plan.ValidationError, error) {
	return r.planWithCachedProbes(ctx, project, version, parentID, artifactMeta, nil, intentFn)
}

func (r *Runtime) planWithCachedProbes(
	ctx context.Context,
	project string,
	version string,
	parentID string,
	artifactMeta *artifact.Meta,
	cache *tools.ProbeCache,
	intentFn func(ctx context.Context, attempt int, prevErrs []plan.ValidationError) (plan.Intent, error),
) (*plan.Plan, []plan.ValidationError, error) {
	if r.inv == nil || r.inv.Current() == nil {
		return nil, nil, fmt.Errorf("inventory not loaded")
	}
	inv := r.inv.Current()

	// 规划会话只做一次真实只读探测；调用方已探测时复用缓存。
	if cache == nil {
		cache = tools.NewProbeCache()
	}
	if len(cache.Snapshot()) == 0 && r.readOnly != nil {
		_, _ = r.readOnly.ProbeCells(ctx, project, cache)
	}
	probes := cache.Snapshot()
	probeText := formatProbeReports(project, reportsForProject(probes, project))

	// 探测 dependsOn 依赖项目，避免校验阶段因 depReports == nil 一律失败
	depReports := make(map[string][]probe.CellReport)
	if r.readOnly != nil {
		for _, proj := range inv.Projects {
			if proj.Name != project {
				continue
			}
			for _, depName := range proj.DependsOn {
				if reps, err := r.readOnly.ProbeCells(ctx, depName, nil); err == nil && len(reps) > 0 {
					depReports[depName] = reps
				}
			}
			break
		}
	}

	rev := 1
	if parentID != "" && r.plans != nil {
		if prev, err := r.plans.Get(ctx, parentID); err == nil {
			rev = prev.Revision + 1
		}
	}

	// 若未显式传入产物元数据且项目使用构建产物（build.where != "target"），自动解析产物元数据（url/sha256/size）
	if artifactMeta == nil && r.readOnly != nil && version != "" {
		for _, proj := range inv.Projects {
			if proj.Name != project {
				continue
			}
			if proj.Build.Where != "" && proj.Build.Where != "target" {
				meta, err := r.readOnly.ResolveArtifact(ctx, project, version)
				if err != nil {
					return nil, []plan.ValidationError{{Field: "artifact", Message: "解析产物元数据失败: " + r.scrubber.Scrub(err.Error())}}, err
				}
				artifactMeta = &meta
			}
			break
		}
	}

	var lastErrs []plan.ValidationError
	var keptDraft string
	onboarded := false
	for attempt := 0; attempt < 3; attempt++ {
		intent, err := intentFn(ctx, attempt, lastErrs)
		if err != nil {
			return nil, lastErrs, err
		}
		if strings.TrimSpace(intent.Project) == "" {
			intent.Project = project
		}
		if !onboarded {
			intent, err = r.EnsureOnboardingDraft(ctx, intent, probeText)
			if err != nil {
				return nil, lastErrs, err
			}
			keptDraft = intent.RunbookDraft
			onboarded = true
		} else if strings.TrimSpace(intent.RunbookDraft) == "" {
			intent.RunbookDraft = keptDraft
		}
		intent.Project = project
		if version != "" {
			intent.Version = version
			if intent.Ref == "" || strings.HasPrefix(intent.Ref, "plan-") {
				intent.Ref = version
			}
		}

		p, err := plan.BuildFromIntent(intent, inv, probes, r.rb, artifactMeta, parentID, rev)
		if err != nil {
			lastErrs = []plan.ValidationError{{Field: "build", Message: err.Error()}}
			if attempt == 2 {
				blocked := blockedPlanFromIntent(intent, project, version, parentID, rev)
				if r.plans != nil {
					_ = r.plans.CreateDraft(ctx, blocked)
					_ = r.plans.MarkBlocked(ctx, blocked.ID)
					blocked.Status = plan.StatusBlocked
				}
				return blocked, lastErrs, nil
			}
			continue
		}

		errs := plan.Validate(p, inv, depReports, time.Now().UTC())
		if len(errs) == 0 {
			if r.plans != nil {
				if err := r.plans.CreateDraft(ctx, p); err != nil {
					return nil, nil, err
				}
				if err := r.plans.MarkPendingApproval(ctx, p.ID); err != nil {
					return nil, nil, err
				}
				p.Status = plan.StatusPendingApproval
				if parentID != "" {
					_ = r.plans.Supersede(ctx, parentID)
				}
			}
			return p, nil, nil
		}
		lastErrs = errs

		// 最后一次仍失败则落库 blocked，并把具体校验错误返回给调用方
		if attempt == 2 {
			if r.plans != nil {
				_ = r.plans.CreateDraft(ctx, p)
				_ = r.plans.MarkBlocked(ctx, p.ID)
			}
			p.Status = plan.StatusBlocked
			return p, lastErrs, nil
		}
	}

	return nil, lastErrs, fmt.Errorf("plan validation failed after retries: %s", formatValidationErrors(lastErrs))
}

func formatValidationErrors(errs []plan.ValidationError) string {
	if len(errs) == 0 {
		return "unknown validation error"
	}
	parts := make([]string, 0, len(errs))
	for _, e := range errs {
		parts = append(parts, e.Error())
	}
	return strings.Join(parts, "；")
}

func blockedPlanFromIntent(intent plan.Intent, project, version, parentID string, rev int) *plan.Plan {
	now := time.Now().UTC()
	p := &plan.Plan{
		ID:            "plan-blocked-" + strings.ReplaceAll(now.Format("150405.000"), ".", ""),
		Title:         intent.Title,
		Request:       intent.Request,
		Revision:      rev,
		ParentID:      parentID,
		Project:       project,
		Ref:           intent.Ref,
		Version:       version,
		Untouched:     intent.Untouched,
		FailurePlan:   intent.FailurePlan,
		Risks:         intent.Risks,
		Uncertainties: intent.Uncertainties,
		Impact:        intent.Impact,
		Status:        plan.StatusBlocked,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if p.Title == "" {
		p.Title = "规划失败 " + project
	}
	if p.Version == "" {
		p.Version = intent.Version
	}
	return p
}

// Diagnose 收集停下计划的现场只读证据并生成诊断报告。
func (r *Runtime) Diagnose(ctx context.Context, planID string) (DiagnosisReport, error) {
	p, err := r.plans.Get(ctx, planID)
	if err != nil {
		return DiagnosisReport{}, err
	}
	rep := DiagnosisReport{
		PlanID:  planID,
		Summary: fmt.Sprintf("计划 %s (%s) 已停下，当前状态：%s", p.ID, p.Project, p.Status),
		Options: []string{
			"检查目标机日志与健康端点后重新出计划",
			"若为首次部署无上一版，人工确认目录状态后关闭",
		},
	}
	if r.readOnly != nil {
		if obs, err := r.readOnly.ProbeCells(ctx, p.Project, nil); err == nil {
			var servers []string
			for _, o := range obs {
				servers = append(servers, o.Cell.Server)
				rep.Evidence = append(rep.Evidence, fmt.Sprintf("%s: version=%s status=%s disk=%d%% %s",
					o.Cell, o.Version, o.Status, o.DiskUsedPct, r.scrubber.Scrub(o.Error)))
			}
			// 若配置了模型，结合历史经验给出诊断新结论并沉淀
			if r.model != nil {
				sysPrompt := "你是发布诊断智能体。基于现场只读证据和历史经验，用一两句话给出原因和建议。"
				userPrompt := fmt.Sprintf("计划：%s（项目 %s）\n现场证据：\n%s", p.ID, p.Project, strings.Join(rep.Evidence, "\n"))
				if kctx := r.KnowledgeContext(p.Project, servers); kctx != "" {
					userPrompt += "\n\n历史经验：\n" + kctx
				}
				if conclusion, err := r.model.Complete(ctx, sysPrompt, userPrompt); err == nil && strings.TrimSpace(conclusion) != "" {
					rep.Summary = r.scrubber.Scrub(strings.TrimSpace(conclusion))
					if r.know != nil {
						entryText := "诊断结论：" + rep.Summary
						if err := r.know.Append(ctx, knowledge.ScopeProjects, p.Project, entryText, p.ID); err != nil {
							rep.Evidence = append(rep.Evidence, "knowledge project write failed: "+r.scrubber.Scrub(err.Error()))
						}
						seenServers := map[string]bool{}
						for _, srv := range servers {
							if srv == "" || seenServers[srv] {
								continue
							}
							seenServers[srv] = true
							if err := r.know.Append(ctx, knowledge.ScopeServers, srv, entryText, p.ID); err != nil {
								rep.Evidence = append(rep.Evidence, "knowledge server write failed: "+r.scrubber.Scrub(err.Error()))
							}
						}
					}
				}
			}
		}
	}
	return rep, nil
}

const chatPlanSysPrompt = `你是 coordinator 总管智能体。你只能调用只读工具查看清单、探测、日志；改动机器只能由人批准锁定计划后由纯 Go 执行器完成。
若用户在请求出发布计划、修改已有计划（例如"别动某台机器"）或首次接入起草部署手册，请仅输出 JSON：
{"action":"plan","project":"项目名","version":"版本","parentId":"可选，修改旧计划时填写","intent":{"title":"...","request":"...","project":"...","ref":"...","version":"...","waves":[{"name":"...","servers":["..."],"criteria":"..."}],"untouched":[{"cell":{"project":"...","server":"..."},"reason":"..."}],"failurePlan":{"stopAt":"...","rollbackTo":"..."},"risks":["..."],"uncertainties":["..."],"impact":{"estimatedDuration":60000000000,"downtime":false,"downtimeNote":"无"},"runbookDraft":"可选"}}
project、waves.servers、untouched.cell.server 必须逐字使用清单摘要里的真实名称，禁止编造 portal-01 这类不存在的机器名。灰度机器放第一波，正式机器放后续波次。
若提示词里已经给出该项目的部署手册，不要填写 runbookDraft；只有首次接入缺少手册时才起草。
若是普通问答，请直接用简洁中文回复。`

// PlanFromPrompt 根据自然语言提示（如维护建议「据此出计划」）直接调用规划模型并运行 PlanWithRetry，
// 仅在校验通过并落库为 pending_approval 时返回该计划。
func (r *Runtime) PlanFromPrompt(ctx context.Context, project, prompt string) (*plan.Plan, []plan.ValidationError, error) {
	if r.model == nil {
		return nil, nil, ErrModelNotConfigured
	}
	userPrompt := "用户消息：" + r.scrubber.Scrub(prompt)
	userPrompt = r.appendInventoryContext(userPrompt)
	cache := tools.NewProbeCache()
	userPrompt = r.appendLiveProbeContext(ctx, userPrompt, project+" "+prompt, cache)
	userPrompt = r.appendRunbookContext(userPrompt, project+" "+prompt)
	if kctx := r.KnowledgeContextForProject(project); kctx != "" {
		userPrompt += "\n\n历史经验：\n" + kctx
	}
	reply, err := r.model.Complete(ctx, chatPlanSysPrompt, userPrompt)
	if err != nil {
		return nil, nil, err
	}
	action, ok := parseChatPlanAction(reply)
	if !ok {
		return nil, nil, fmt.Errorf("model did not return a valid plan intent")
	}
	targetProject := action.Project
	if targetProject == "" {
		targetProject = project
	}
	p, valErrs, planErr := r.planWithCachedProbes(ctx, targetProject, action.Version, action.ParentID, nil, cache,
		func(ctx context.Context, attempt int, prevErrs []plan.ValidationError) (plan.Intent, error) {
			if attempt == 0 {
				return action.Intent, nil
			}
			errRaw, _ := json.Marshal(prevErrs)
			retryPrompt := r.planRetryPrompt(targetProject, string(errRaw))
			retryReply, err := r.model.Complete(ctx, chatPlanSysPrompt, retryPrompt)
			if err != nil {
				return plan.Intent{}, err
			}
			if next, ok := parseChatPlanAction(retryReply); ok {
				return next.Intent, nil
			}
			return action.Intent, fmt.Errorf("model did not return valid plan intent on retry")
		},
	)
	if planErr != nil {
		return p, valErrs, planErr
	}
	return p, valErrs, nil
}

// ChatStream 处理总管对话请求，流式输出只读工具调用轨迹、文字回复与确定性计划卡片。
// 未传 sessionID 时使用 default，保持旧客户端只发 message 的兼容行为。
func (r *Runtime) ChatStream(ctx context.Context, message string, onEvent func(StreamEvent)) error {
	return r.ChatStreamSession(ctx, "", message, onEvent)
}

// ChatStreamSession 在指定会话中处理对话，并把历史注入后续请求。
func (r *Runtime) ChatStreamSession(ctx context.Context, sessionID, message string, onEvent func(StreamEvent)) error {
	sessionID = normalizeSessionID(sessionID)
	var assistantBuf []string
	emit := func(ev StreamEvent) {
		if ev.Type == "text" && strings.TrimSpace(ev.Text) != "" {
			assistantBuf = append(assistantBuf, ev.Text)
		}
		if onEvent != nil {
			onEvent(ev)
		}
	}
	defer func() {
		if r.sessions == nil {
			return
		}
		persistCtx := context.Background()
		_ = r.sessions.Append(persistCtx, sessionID, "user", r.scrubber.Scrub(message))
		if reply := strings.TrimSpace(strings.Join(assistantBuf, "\n")); reply != "" {
			_ = r.sessions.Append(persistCtx, sessionID, "assistant", r.scrubber.Scrub(reply))
		}
	}()

	// 1. 输出只读清单查询轨迹
	t0 := time.Now()
	invSummary := "{}"
	if r.readOnly != nil {
		invSummary = r.readOnly.ReadInventory()
	}
	emit(StreamEvent{
		Type: "tool_trace",
		Trace: &ToolTraceEvent{
			ToolName:   "read_inventory",
			Summary:    "读取当前部署清单快照（只读）",
			Output:     redact.TailLines(invSummary, 25, 1024),
			DurationMs: time.Since(t0).Milliseconds(),
		},
	})

	// 2. 若指令意图是「批准」，走受鉴权 ActionToolset（从 ctx 校验 Principal）
	trimmed := strings.TrimSpace(message)
	if trimmed == "批准" || strings.HasPrefix(trimmed, "批准 ") {
		planID := strings.TrimSpace(strings.TrimPrefix(trimmed, "批准"))
		p, err := r.actions.ApprovePlan(ctx, planID)
		if err != nil {
			emit(StreamEvent{Type: "error", Error: r.scrubber.Scrub(err.Error())})
			return err
		}
		if r.onPlanApproved != nil {
			r.onPlanApproved(p.ID)
		}
		emit(StreamEvent{Type: "plan_card", PlanCard: p})
		emit(StreamEvent{Type: "text", Text: fmt.Sprintf("计划 %s 已通过锁定快照校验并批准（操作者：%s），正在启动执行器。", p.ID, p.ApprovedBy)})
		emit(StreamEvent{Type: "done"})
		return nil
	}

	// 2b. 若指令意图是「记一下」，走受鉴权 ActionToolset.Note（从 ctx 校验 Principal）
	if strings.HasPrefix(trimmed, "记一下") {
		if _, err := auth.RequireAuthenticated(ctx); err != nil {
			emit(StreamEvent{Type: "error", Error: r.scrubber.Scrub(err.Error())})
			return err
		}
		var inv *inventory.Inventory
		if r.inv != nil {
			inv = r.inv.Current()
		}
		scope, name, text, err := parseNoteCommand(trimmed, inv)
		if err != nil {
			emit(StreamEvent{Type: "error", Error: r.scrubber.Scrub(err.Error())})
			return err
		}
		if err := r.actions.Note(ctx, scope, name, text); err != nil {
			emit(StreamEvent{Type: "error", Error: r.scrubber.Scrub(err.Error())})
			return err
		}
		emit(StreamEvent{Type: "text", Text: fmt.Sprintf("已记录到 knowledge/%s/%s.md：%s", scope, name, r.scrubber.Scrub(text))})
		emit(StreamEvent{Type: "done"})
		return nil
	}

	// 3. 若配置了真实模型，调用模型生成回复或结构化规划意图；否则输出清晰的离线降级说明
	if r.model != nil {
		sysPrompt := chatPlanSysPrompt

		var promptBuf strings.Builder
		if hist := r.sessionHistoryPrompt(ctx, sessionID); hist != "" {
			promptBuf.WriteString(hist)
			promptBuf.WriteString("\n\n")
		}
		promptBuf.WriteString("用户消息：")
		promptBuf.WriteString(r.scrubber.Scrub(message))
		if r.plans != nil {
			if list, err := r.plans.List(ctx, 10); err == nil && len(list) > 0 {
				promptBuf.WriteString("\n\n最近计划（供修改计划时引用 parentId）：\n")
				for _, p := range list {
					if p.Status == plan.StatusPendingApproval || p.Status == plan.StatusBlocked {
						fmt.Fprintf(&promptBuf, "- id=%s rev=%d project=%s version=%s status=%s\n",
							p.ID, p.Revision, p.Project, p.Version, p.Status)
					}
				}
			}
		}
		if sum := r.inventorySummaryForPrompt(); sum != "" {
			promptBuf.WriteString("\n\n当前清单摘要：\n")
			promptBuf.WriteString(sum)
		}
		if psum := r.cachedProbeSummaryForPrompt(ctx, message); strings.TrimSpace(psum) != "" {
			promptBuf.WriteString("\n\n最近观测：\n")
			promptBuf.WriteString(psum)
		}
		if rb := r.runbookSummaryForPrompt(message); strings.TrimSpace(rb) != "" {
			promptBuf.WriteString("\n\n已有部署手册：\n")
			promptBuf.WriteString(rb)
		}
		if kctx := r.knowledgeContextForMessage(message); kctx != "" {
			promptBuf.WriteString("\n\n历史经验：\n")
			promptBuf.WriteString(kctx)
		}

		reply, streamedText, err := r.completeChatReply(ctx, sysPrompt, promptBuf.String(), emit)
		if err != nil {
			emit(StreamEvent{Type: "text", Text: "模型调用不可用，已切换为只读降级模式：" + r.scrubber.Scrub(err.Error())})
			emit(StreamEvent{Type: "done"})
			return nil
		}

		if action, ok := parseChatPlanAction(reply); ok {
			tPlan := time.Now()
			p, valErrs, planErr := r.PlanWithRetry(ctx, action.Project, action.Version, action.ParentID, nil,
				func(ctx context.Context, attempt int, prevErrs []plan.ValidationError) (plan.Intent, error) {
					if attempt == 0 {
						return action.Intent, nil
					}
					errRaw, _ := json.Marshal(prevErrs)
					retryPrompt := r.planRetryPrompt(action.Project, string(errRaw))
					retryReply, err := r.model.Complete(ctx, sysPrompt, retryPrompt)
					if err != nil {
						return plan.Intent{}, err
					}
					if next, ok := parseChatPlanAction(retryReply); ok {
						return next.Intent, nil
					}
					return action.Intent, fmt.Errorf("model did not return valid plan intent on retry")
				},
			)
			if planErr != nil {
				msg := planErr.Error()
				if detail := formatValidationErrors(valErrs); detail != "" && detail != "unknown validation error" {
					msg = msg + "：" + detail
				}
				emit(StreamEvent{Type: "error", Error: r.scrubber.Scrub(msg)})
				if p != nil {
					emit(StreamEvent{Type: "plan_card", PlanCard: p})
				}
				emit(StreamEvent{Type: "done"})
				return planErr
			}
			emit(StreamEvent{
				Type: "tool_trace",
				Trace: &ToolTraceEvent{
					ToolName:   "plan_with_retry",
					Summary:    fmt.Sprintf("生成并校验计划 %s (rev %d)", p.ID, p.Revision),
					Output:     fmt.Sprintf("status=%s validationErrors=%d", p.Status, len(valErrs)),
					DurationMs: time.Since(tPlan).Milliseconds(),
				},
			})
			emit(StreamEvent{Type: "plan_card", PlanCard: p})
			if p.Status == plan.StatusPendingApproval {
				emit(StreamEvent{Type: "text", Text: fmt.Sprintf("已生成待批准计划 %s（v%d），请检查计划卡片后点击批准或回复「批准 %s」。", p.ID, p.Revision, p.ID)})
			} else {
				var msgs []string
				for _, ve := range valErrs {
					msgs = append(msgs, ve.Error())
				}
				emit(StreamEvent{Type: "text", Text: fmt.Sprintf("计划 %s 校验未通过，已阻断：%s", p.ID, strings.Join(msgs, "；"))})
			}
			emit(StreamEvent{Type: "done"})
			return nil
		}

		if !streamedText {
			emit(StreamEvent{Type: "text", Text: r.scrubber.Scrub(reply)})
		}
		emit(StreamEvent{Type: "done"})
		return nil
	}

	// 尝试回显最近一份待批计划卡片
	if r.plans != nil {
		if list, err := r.plans.List(ctx, 10); err == nil {
			for _, p := range list {
				if p.Status == plan.StatusPendingApproval {
					raw, _ := json.Marshal(p)
					_ = raw
					emit(StreamEvent{Type: "plan_card", PlanCard: p})
					break
				}
			}
		}
	}

	emit(StreamEvent{
		Type: "text",
		Text: "当前未配置 COORDINATOR_MODEL_BASE_URL / COORDINATOR_MODEL_NAME。看板只读探测、手动批准与确定性步骤执行仍可用；验证判定会因模型缺失兜底为 doubt，已批准计划会停下并回滚，因此无模型时发布不能成功。配置模型后即可启用对话规划与验证判定。",
	})
	emit(StreamEvent{Type: "done"})
	return nil
}

// parseNoteCommand 解析对话中的「记一下」指令，支持：
// - 记一下 projects/<name> <内容>
// - 记一下 servers/<name> <内容>
// - 记一下 项目 <name> <内容> / 记一下 机器 <name> <内容>
// - 记一下 <已知项目名或机器名>[:：] <内容>
func parseNoteCommand(message string, inv *inventory.Inventory) (scope, name, text string, err error) {
	rest := strings.TrimSpace(strings.TrimPrefix(message, "记一下"))
	rest = strings.TrimLeft(rest, ":：,， ")
	if rest == "" {
		return "", "", "", fmt.Errorf("请说明要记录的对象和内容，例如：记一下 项目 portal 发布前先预热")
	}

	fields := strings.FieldsFunc(rest, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == ':' || r == '：' || r == ',' || r == '，'
	})
	if len(fields) == 0 {
		return "", "", "", fmt.Errorf("请说明要记录的对象和内容，例如：记一下 项目 portal 发布前先预热")
	}
	first := fields[0]
	afterFirst := strings.TrimLeft(strings.TrimSpace(strings.TrimPrefix(rest, first)), ":：,， ")

	// 1. projects/<name> 或 servers/<name>
	for _, prefix := range []struct {
		p     string
		scope string
	}{
		{"projects/", knowledge.ScopeProjects},
		{"project/", knowledge.ScopeProjects},
		{"servers/", knowledge.ScopeServers},
		{"server/", knowledge.ScopeServers},
	} {
		if strings.HasPrefix(first, prefix.p) {
			name = strings.TrimSpace(strings.TrimPrefix(first, prefix.p))
			if name == "" || afterFirst == "" {
				return "", "", "", fmt.Errorf("记一下格式无效：请提供名称与经验内容")
			}
			return prefix.scope, name, afterFirst, nil
		}
	}

	// 2. 项目 <name> <内容> / 机器 <name> <内容> / 服务器 <name> <内容>
	switch first {
	case "项目", "project":
		if len(fields) < 3 {
			return "", "", "", fmt.Errorf("记一下格式无效：例如 记一下 项目 portal 内容")
		}
		name = strings.TrimRight(fields[1], ":：,，")
		idx := strings.Index(afterFirst, fields[1])
		body := strings.TrimLeft(strings.TrimSpace(afterFirst[idx+len(fields[1]):]), ":：,， ")
		if name == "" || body == "" {
			return "", "", "", fmt.Errorf("记一下格式无效：请提供项目名与经验内容")
		}
		return knowledge.ScopeProjects, name, body, nil
	case "机器", "服务器", "server":
		if len(fields) < 3 {
			return "", "", "", fmt.Errorf("记一下格式无效：例如 记一下 机器 gz-prod-1 内容")
		}
		name = strings.TrimRight(fields[1], ":：,，")
		idx := strings.Index(afterFirst, fields[1])
		body := strings.TrimLeft(strings.TrimSpace(afterFirst[idx+len(fields[1]):]), ":：,， ")
		if name == "" || body == "" {
			return "", "", "", fmt.Errorf("记一下格式无效：请提供机器名与经验内容")
		}
		return knowledge.ScopeServers, name, body, nil
	}

	// 3. 按当前清单中已知的项目名或机器名匹配
	if inv != nil && afterFirst != "" {
		for _, p := range inv.Projects {
			if p.Name == first {
				return knowledge.ScopeProjects, p.Name, afterFirst, nil
			}
		}
		for _, s := range inv.Servers {
			if s.Name == first {
				return knowledge.ScopeServers, s.Name, afterFirst, nil
			}
		}
	}

	return "", "", "", fmt.Errorf("无法识别要记录的项目或机器 %q，请使用：记一下 项目 <名称> <内容> 或 记一下 机器 <名称> <内容>", first)
}

type chatPlanAction struct {
	Action   string      `json:"action"`
	Project  string      `json:"project"`
	Version  string      `json:"version"`
	ParentID string      `json:"parentId,omitempty"`
	Intent   plan.Intent `json:"intent"`
}

func (r *Runtime) planRetryPrompt(project, errJSON string) string {
	retryPrompt := fmt.Sprintf("上一轮规划校验失败：%s\n请修正后重新输出 JSON。project 与 servers 必须使用清单中的真实名称。", errJSON)
	retryPrompt = r.appendInventoryContext(retryPrompt)
	if kctx := r.KnowledgeContextForProject(project); kctx != "" {
		retryPrompt += "\n\n历史经验：\n" + kctx
	}
	return retryPrompt
}

func parseChatPlanAction(raw string) (chatPlanAction, bool) {
	candidate := extractJSONObject(raw)
	if !strings.HasPrefix(strings.TrimSpace(candidate), "{") {
		return chatPlanAction{}, false
	}
	var act chatPlanAction
	if err := json.Unmarshal([]byte(candidate), &act); err != nil {
		return chatPlanAction{}, false
	}
	if act.Action != "plan" && act.Action != "revise" {
		// 模型有时直接返回完整意图 JSON，没有外包 action 字段。
		var intent plan.Intent
		if err := json.Unmarshal([]byte(candidate), &intent); err != nil {
			return chatPlanAction{}, false
		}
		if intent.Project == "" || len(intent.Waves) == 0 {
			return chatPlanAction{}, false
		}
		act = chatPlanAction{
			Action:  "plan",
			Project: intent.Project,
			Version: intent.Version,
			Intent:  intent,
		}
	}
	if act.Project == "" {
		act.Project = act.Intent.Project
	}
	if act.Version == "" {
		act.Version = act.Intent.Version
	}
	if act.Project == "" {
		return chatPlanAction{}, false
	}
	return act, true
}
