package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/qiq-mine/coordinator/internal/auth"
	"github.com/qiq-mine/coordinator/internal/knowledge"
	"github.com/qiq-mine/coordinator/internal/plan"
)

// ErrAmbiguousPendingPlan 表示当前存在多份待批准计划，调用方未指明 planID。
var ErrAmbiguousPendingPlan = errors.New("multiple pending plans exist; please specify planID")

// ActionToolset 提供受鉴权保护的计划写操作工具。
// 所有方法均只从 context.Context 校验 auth.Principal，严禁接收口令或自由填写的 hash 参数。
type ActionToolset struct {
	plans         *plan.Store
	know          *knowledge.Store
	isProjectBusy func(ctx context.Context, project string) (bool, error)
}

// SetProjectBusyChecker 注入项目互斥检查函数，避免项目正忙时批准后留下无人执行的 approved 计划。
func (a *ActionToolset) SetProjectBusyChecker(fn func(ctx context.Context, project string) (bool, error)) {
	a.isProjectBusy = fn
}

// NewActionToolset 创建受鉴权动作工具集。
func NewActionToolset(plans *plan.Store) *ActionToolset {
	return &ActionToolset{plans: plans}
}

// SetKnowledge 注入经验沉淀 Store（用于受鉴权的「记一下」note 工具）。
func (a *ActionToolset) SetKnowledge(k *knowledge.Store) {
	a.know = k
}

// Note 记录一条人工经验（"记一下"），强制要求 ctx 携带已认证 auth.Principal。
func (a *ActionToolset) Note(ctx context.Context, scope, name, text string) error {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return err
	}
	if a.know == nil {
		return fmt.Errorf("knowledge store not configured")
	}
	return a.know.Append(ctx, scope, name, text, "manual")
}

// ApprovePlan 从数据库锁定快照读取 hash 并批准计划。
// 若 planID 为空：仅当存在唯一一份 pending_approval 计划时自动绑定，否则返回 ErrAmbiguousPendingPlan。
func (a *ActionToolset) ApprovePlan(ctx context.Context, planID string) (*plan.Plan, error) {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return nil, err
	}
	if a.plans == nil {
		return nil, fmt.Errorf("plan store not configured")
	}

	targetID := planID
	if targetID == "" {
		list, err := a.plans.List(ctx, 50)
		if err != nil {
			return nil, err
		}
		var pending []*plan.Plan
		for _, p := range list {
			if p.Status == plan.StatusPendingApproval {
				pending = append(pending, p)
			}
		}
		if len(pending) == 0 {
			return nil, fmt.Errorf("no pending_approval plan found")
		}
		if len(pending) > 1 {
			return nil, ErrAmbiguousPendingPlan
		}
		targetID = pending[0].ID
	}

	p, err := a.plans.Get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if a.isProjectBusy != nil {
		busy, err := a.isProjectBusy(ctx, p.Project)
		if err != nil {
			return nil, err
		}
		if busy {
			return nil, fmt.Errorf("project %s is busy: another plan is currently running", p.Project)
		}
	}
	// 使用锁定快照中的 Hash，绝不接受模型传入的 hash。
	if err := a.plans.ApprovePlan(ctx, p.ID, p.Hash); err != nil {
		if errors.Is(err, plan.ErrProjectBusy) {
			return nil, fmt.Errorf("project %s is busy: another plan is currently running", p.Project)
		}
		return nil, err
	}
	return a.plans.Get(ctx, p.ID)
}

// RejectPlan 驳回指定待批准计划（需已认证 ctx）。
func (a *ActionToolset) RejectPlan(ctx context.Context, planID, reason string) error {
	if _, err := auth.RequireAuthenticated(ctx); err != nil {
		return err
	}
	if a.plans == nil {
		return fmt.Errorf("plan store not configured")
	}
	return a.plans.RejectPlan(ctx, planID, reason)
}
