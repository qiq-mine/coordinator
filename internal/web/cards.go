package web

import (
	"time"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/redact"
)

// PlanCardView 是对话流内联卡片与右侧看板「待批计划」共用的唯一确定性 JSON 视图。
// 所有字段均直接来源于数据库锁定快照，不经模型拼装。
type PlanCardView struct {
	ID             string               `json:"id"`
	Title          string               `json:"title"`
	Revision       int                  `json:"revision"`
	ParentID       string               `json:"parentId,omitempty"`
	Project        string               `json:"project"`
	Ref            string               `json:"ref"`
	Version        string               `json:"version"`
	Status         plan.PlanStatus      `json:"status"`
	Hash           string               `json:"hash"`
	ShortHash      string               `json:"shortHash"`
	Basis          []plan.BasisItem     `json:"basis"`
	Waves          []plan.Wave          `json:"waves"`
	Untouched      []plan.UntouchedItem `json:"untouched,omitempty"`
	FailurePlan    plan.FailurePlan     `json:"failurePlan"`
	Risks          []string             `json:"risks"`
	Uncertainties  []string             `json:"uncertainties"`
	Impact         plan.Impact          `json:"impact"`
	Deviations     []plan.Deviation     `json:"deviations,omitempty"`
	Artifact       *artifact.Meta       `json:"artifact,omitempty"`
	Irreversible   []plan.Irreversible  `json:"irreversible,omitempty"`
	RunbookDraft   string               `json:"runbookDraft,omitempty"`
	WeakVerify     bool                 `json:"weakVerify"`
	ApprovedBy     string               `json:"approvedBy,omitempty"`
	ApprovedAt     time.Time            `json:"approvedAt,omitempty"`
	ResolutionNote string               `json:"resolutionNote,omitempty"`
	Diff           *plan.PlanDiff       `json:"diff,omitempty"`
	CreatedAt      time.Time            `json:"createdAt"`
	UpdatedAt      time.Time            `json:"updatedAt"`
}

// BuildPlanCardView 从锁定快照构建确定性 PlanCardView。
func BuildPlanCardView(p *plan.Plan, prev *plan.Plan, scrubber *redact.Scrubber) PlanCardView {
	if p == nil {
		return PlanCardView{}
	}
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	short := p.Hash
	if len(short) > 12 {
		short = short[:12]
	}
	weak := false
	for _, b := range p.Basis {
		if b.WeakVerify {
			weak = true
			break
		}
	}
	view := PlanCardView{
		ID:             p.ID,
		Title:          scrubber.Scrub(p.Title),
		Revision:       p.Revision,
		ParentID:       p.ParentID,
		Project:        p.Project,
		Ref:            p.Ref,
		Version:        p.Version,
		Status:         p.Status,
		Hash:           p.Hash,
		ShortHash:      short,
		Basis:          p.Basis,
		Waves:          p.Waves,
		Untouched:      p.Untouched,
		FailurePlan:    p.FailurePlan,
		Risks:          p.Risks,
		Uncertainties:  p.Uncertainties,
		Impact:         p.Impact,
		Deviations:     p.Deviations,
		Artifact:       p.Artifact,
		Irreversible:   p.Irreversible,
		RunbookDraft:   scrubber.Scrub(p.RunbookDraft),
		WeakVerify:     weak,
		ApprovedBy:     p.ApprovedBy,
		ApprovedAt:     p.ApprovedAt,
		ResolutionNote: scrubber.Scrub(p.ResolutionNote),
		CreatedAt:      p.CreatedAt,
		UpdatedAt:      p.UpdatedAt,
	}
	if prev != nil {
		d := plan.Diff(prev, p)
		view.Diff = &d
	}
	return view
}
