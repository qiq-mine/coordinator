package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/qiq-mine/coordinator/internal/artifact"
)

// canonicalPayload 仅包含必须被锁定的执行快照字段（不含 Title/Status/ApprovedBy/ApprovedAt 等元信息）。
type canonicalPayload struct {
	Project      string          `json:"project"`
	Ref          string          `json:"ref"`
	Version      string          `json:"version"`
	Basis        []BasisItem     `json:"basis"`
	Waves        []Wave          `json:"waves"`
	Untouched    []UntouchedItem `json:"untouched"`
	FailurePlan  FailurePlan     `json:"failurePlan"`
	Deviations   []Deviation     `json:"deviations"`
	Artifact     *artifact.Meta  `json:"artifact"`
	Irreversible []Irreversible  `json:"irreversible"`
	Impact       Impact          `json:"impact"`
	RunbookDraft string          `json:"runbookDraft"`
}

// ComputeHash 对锁定执行快照的规范化 JSON 计算 SHA-256。
func ComputeHash(p *Plan) (string, error) {
	if p == nil {
		return "", fmt.Errorf("plan is nil")
	}
	payload := canonicalPayload{
		Project:      p.Project,
		Ref:          p.Ref,
		Version:      p.Version,
		Basis:        nonNilSlice(p.Basis),
		Waves:        nonNilSlice(p.Waves),
		Untouched:    nonNilSlice(p.Untouched),
		FailurePlan:  p.FailurePlan,
		Deviations:   nonNilSlice(p.Deviations),
		Artifact:     p.Artifact,
		Irreversible: nonNilSlice(p.Irreversible),
		Impact:       p.Impact,
		RunbookDraft: p.RunbookDraft,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical plan: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
