package plan

import (
	"fmt"
	"slices"
)

// PlanDiff 描述新版计划与上一版计划的结构化差异。
type PlanDiff struct {
	FromID     string   `json:"fromId"`
	ToID       string   `json:"toId"`
	Changes    []string `json:"changes"`
}

// Diff 比较 prev 与 curr 的关键差异。
func Diff(prev, curr *Plan) PlanDiff {
	d := PlanDiff{}
	if prev != nil {
		d.FromID = prev.ID
	}
	if curr != nil {
		d.ToID = curr.ID
	}
	if prev == nil || curr == nil {
		return d
	}

	if prev.Version != curr.Version {
		d.Changes = append(d.Changes, fmt.Sprintf("version: %s -> %s", prev.Version, curr.Version))
	}
	if prev.Ref != curr.Ref {
		d.Changes = append(d.Changes, fmt.Sprintf("ref: %s -> %s", prev.Ref, curr.Ref))
	}
	if len(prev.Waves) != len(curr.Waves) {
		d.Changes = append(d.Changes, fmt.Sprintf("waves: %d -> %d", len(prev.Waves), len(curr.Waves)))
	}
	prevTargets := flattenServers(prev)
	currTargets := flattenServers(curr)
	if !slices.Equal(prevTargets, currTargets) {
		d.Changes = append(d.Changes, fmt.Sprintf("targets: %v -> %v", prevTargets, currTargets))
	}
	if prev.Artifact != nil && curr.Artifact != nil && prev.Artifact.SHA256 != curr.Artifact.SHA256 {
		d.Changes = append(d.Changes, fmt.Sprintf("artifact.sha256: %s -> %s", shortHash(prev.Artifact.SHA256), shortHash(curr.Artifact.SHA256)))
	}
	if prev.Impact.EstimatedDuration != curr.Impact.EstimatedDuration {
		d.Changes = append(d.Changes, fmt.Sprintf("estimatedDuration: %s -> %s", prev.Impact.EstimatedDuration, curr.Impact.EstimatedDuration))
	}
	if prev.Hash != curr.Hash && len(d.Changes) == 0 {
		d.Changes = append(d.Changes, fmt.Sprintf("hash: %s -> %s", shortHash(prev.Hash), shortHash(curr.Hash)))
	}
	return d
}

func flattenServers(p *Plan) []string {
	var out []string
	for _, w := range p.Waves {
		for _, t := range w.Targets {
			out = append(out, t.Server)
		}
	}
	return out
}

func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
