package plan

import (
	"time"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

// PlanStatus 表示计划的生命周期状态。
type PlanStatus string

const (
	StatusDraft           PlanStatus = "draft"
	StatusPendingApproval PlanStatus = "pending_approval"
	StatusBlocked         PlanStatus = "blocked"
	StatusApproved        PlanStatus = "approved"
	StatusSuperseded      PlanStatus = "superseded"
	StatusRejected        PlanStatus = "rejected"
	StatusCancelled       PlanStatus = "cancelled"
	StatusRunning         PlanStatus = "running"
	StatusSucceeded       PlanStatus = "succeeded"
	StatusHalted          PlanStatus = "halted"
	StatusFailed          PlanStatus = "failed"
	StatusResolved        PlanStatus = "resolved"
)

// BasisItem 记录计划的现状依据（只能从会话 ProbeCache 自动回填）。
type BasisItem struct {
	Cell       inventory.CellKey `json:"cell"`
	Version    string            `json:"version"`
	Status     string            `json:"status"`
	WeakVerify bool              `json:"weakVerify"`
	Anomaly    string            `json:"anomaly,omitempty"`
	CheckedAt  time.Time         `json:"checkedAt"`
}

// TargetSnapshot 是锁定的目标格子元数据及渲染后的执行步骤。
// Address / Access* / Credential 用于锁定批准时刻的连接信息，防止批准后改清单把命令打到另一台机器。
type TargetSnapshot struct {
	Server     string         `json:"server"`
	Address    string         `json:"address,omitempty"`
	OS         string         `json:"os"`
	AccessType string         `json:"accessType,omitempty"`
	AccessURL  string         `json:"accessUrl,omitempty"`
	AccessUser string         `json:"accessUser,omitempty"`
	AccessPort int            `json:"accessPort,omitempty"`
	Credential string         `json:"credential,omitempty"`
	Dir        string         `json:"dir"`
	Port       int            `json:"port,omitempty"`
	Service    string         `json:"service,omitempty"`
	Tags       []string       `json:"tags,omitempty"`
	Precheck   []runbook.Step `json:"precheck,omitempty"`
	Deploy     []runbook.Step `json:"deploy"`
	Verify     []runbook.Step `json:"verify"`
	Rollback   []runbook.Step `json:"rollback"`
}

// Wave 描述一个发布波次。
type Wave struct {
	Index    int              `json:"index"`
	Name     string           `json:"name"`
	Targets  []TargetSnapshot `json:"targets"`
	Criteria string           `json:"criteria"`
}

// UntouchedItem 描述本次不动的部署格子及原因。
type UntouchedItem struct {
	Cell   inventory.CellKey `json:"cell"`
	Reason string            `json:"reason"`
}

// FailurePlan 描述失败预案。
type FailurePlan struct {
	StopAt         string   `json:"stopAt"`
	RollbackTo     string   `json:"rollbackTo"`
	UntouchedCells []string `json:"untouchedCells,omitempty"`
	Notes          string   `json:"notes,omitempty"`
}

// Deviation 描述偏离部署手册的步骤与理由。
type Deviation struct {
	Step   string `json:"step"`
	Server string `json:"server,omitempty"`
	Reason string `json:"reason"`
}

// Irreversible 描述不可自动回滚的步骤及其失败处理方式。
type Irreversible struct {
	Step            string `json:"step"`
	Server          string `json:"server,omitempty"`
	FailureHandling string `json:"failureHandling"`
}

// Impact 描述本次发布的影响预估。
type Impact struct {
	EstimatedDuration time.Duration `json:"estimatedDuration"`
	Downtime          bool          `json:"downtime"`
	DowntimeNote      string        `json:"downtimeNote"`
}

// Plan 是锁定的执行计划数据结构。
type Plan struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Request        string          `json:"request"`
	Revision       int             `json:"revision"`
	ParentID       string          `json:"parentId,omitempty"`
	Project        string          `json:"project"`
	Ref            string          `json:"ref"`
	Version        string          `json:"version"`
	Basis          []BasisItem     `json:"basis"`
	Waves          []Wave          `json:"waves"`
	Untouched      []UntouchedItem `json:"untouched,omitempty"`
	FailurePlan    FailurePlan     `json:"failurePlan"`
	Risks          []string        `json:"risks"`
	Uncertainties  []string        `json:"uncertainties"`
	Impact         Impact          `json:"impact"`
	Deviations     []Deviation     `json:"deviations,omitempty"`
	Artifact       *artifact.Meta  `json:"artifact,omitempty"`
	Irreversible   []Irreversible  `json:"irreversible,omitempty"`
	RunbookDraft   string          `json:"runbookDraft,omitempty"`
	Status         PlanStatus      `json:"status"`
	Hash           string          `json:"hash"`
	ApprovedBy     string          `json:"approvedBy,omitempty"`
	ApprovedAt     time.Time       `json:"approvedAt,omitempty"`
	ResolutionNote string          `json:"resolutionNote,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

// IntentWave 是规划智能体输出的波次意图（不含标准命令）。
type IntentWave struct {
	Name     string   `json:"name"`
	Servers  []string `json:"servers"`
	Criteria string   `json:"criteria"`
}

// Intent 是规划智能体的结构化输出意图。模型夹带的 Basis/Artifact 会被程序忽略。
type Intent struct {
	Title         string          `json:"title"`
	Request       string          `json:"request"`
	Project       string          `json:"project"`
	Ref           string          `json:"ref"`
	Version       string          `json:"version"`
	Waves         []IntentWave    `json:"waves"`
	Untouched     []UntouchedItem `json:"untouched,omitempty"`
	FailurePlan   FailurePlan     `json:"failurePlan"`
	Risks         []string        `json:"risks"`
	Uncertainties []string        `json:"uncertainties"`
	Impact        Impact          `json:"impact"`
	Deviations    []Deviation     `json:"deviations,omitempty"`
	Irreversible  []Irreversible  `json:"irreversible,omitempty"`
	RunbookDraft  string          `json:"runbookDraft,omitempty"`
}

// ValidationError 表示计划校验未通过的具体规则。
type ValidationError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e ValidationError) Error() string {
	return e.Field + ": " + e.Message
}
