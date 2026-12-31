package plan

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

// BuildFromIntent 将规划智能体输出的结构化意图与真实探测、手册、产物元数据组装为锁定计划。
// Basis 只从 probes（会话 ProbeCache）回填；Artifact 只从 artifactMeta（artifact.Resolve）填入。
func BuildFromIntent(
	intent Intent,
	inv *inventory.Inventory,
	probes map[inventory.CellKey]probe.CellReport,
	rbStore *runbook.Store,
	artifactMeta *artifact.Meta,
	parentID string,
	revision int,
) (*Plan, error) {
	if inv == nil {
		return nil, fmt.Errorf("inventory is nil")
	}
	if revision <= 0 {
		revision = 1
	}

	var proj inventory.Project
	foundProj := false
	for _, p := range inv.Projects {
		if p.Name == intent.Project {
			proj = p
			foundProj = true
			break
		}
	}
	if !foundProj {
		return nil, fmt.Errorf("project %q not found in inventory", intent.Project)
	}

	planID := "plan-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	now := time.Now().UTC()

	p := &Plan{
		ID:            planID,
		Title:         intent.Title,
		Request:       intent.Request,
		Revision:      revision,
		ParentID:      parentID,
		Project:       intent.Project,
		Ref:           intent.Ref,
		Version:       intent.Version,
		Untouched:     intent.Untouched,
		FailurePlan:   intent.FailurePlan,
		Risks:         intent.Risks,
		Uncertainties: intent.Uncertainties,
		Impact:        intent.Impact,
		Deviations:    intent.Deviations,
		Irreversible:  intent.Irreversible,
		RunbookDraft:  intent.RunbookDraft,
		Status:        StatusDraft,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	// 只接受程序传入的 artifactMeta，防止模型伪造 sha256 或 URL。
	if artifactMeta != nil {
		copied := *artifactMeta
		p.Artifact = &copied
	}

	if p.Title == "" {
		p.Title = fmt.Sprintf("发布 %s %s", p.Project, p.Version)
	}

	// 构建波次并渲染步骤
	seenBasis := make(map[inventory.CellKey]bool)
	for wi, iw := range intent.Waves {
		wave := Wave{
			Index:    wi,
			Name:     iw.Name,
			Criteria: iw.Criteria,
		}
		if wave.Name == "" {
			wave.Name = fmt.Sprintf("波次 %d", wi+1)
		}
		for _, srvName := range iw.Servers {
			key := inventory.CellKey{Project: intent.Project, Server: srvName}
			cell, ok := lookupCell(inv, key)
			if !ok {
				return nil, fmt.Errorf("deployment cell %s not found in inventory", key)
			}

			// 回填 Basis（仅从本次 ProbeCache）
			if !seenBasis[key] {
				if rep, ok := probes[key]; ok {
					bi := BasisItem{
						Cell:       key,
						Version:    rep.Version,
						Status:     rep.Status,
						WeakVerify: rep.WeakVerify,
						CheckedAt:  rep.CheckedAt,
					}
					if rep.Status != probe.StatusHealthy {
						bi.Anomaly = rep.Error
						if bi.Anomaly == "" {
							bi.Anomaly = "status=" + rep.Status
						}
					}
					p.Basis = append(p.Basis, bi)
					seenBasis[key] = true
				}
			}

			var doc *runbook.Document
			var err error
			if strings.TrimSpace(intent.RunbookDraft) != "" {
				doc, err = runbook.Parse(intent.RunbookDraft, cell.Server.OS)
				if err != nil && rbStore != nil {
					if loaded, loadErr := rbStore.Load(intent.Project, cell.Server.OS); loadErr == nil {
						log.Printf("parse runbookDraft for %s (%s) failed: %v; falling back to stored runbook runbooks/%s.md", intent.Project, cell.Server.OS, err, intent.Project)
						doc, err = loaded, nil
					}
				}
				if err != nil {
					return nil, fmt.Errorf("parse runbookDraft for %s (%s): %w", intent.Project, cell.Server.OS, err)
				}
			} else if rbStore != nil {
				doc, err = rbStore.Load(intent.Project, cell.Server.OS)
				if err != nil {
					return nil, fmt.Errorf("load runbook for %s (%s): %w", intent.Project, cell.Server.OS, err)
				}
			} else {
				return nil, fmt.Errorf("no runbook or runbookDraft available for %s", intent.Project)
			}

			prevVer := "none"
			if rep, ok := probes[key]; ok && rep.Version != "" && rep.Version != probe.StatusUnknown {
				prevVer = rep.Version
			}

			vars := runbook.Vars{
				Dir:             cell.Deployment.Dir,
				Port:            strconv.Itoa(cell.Deployment.Port),
				Service:         cell.Deployment.Service,
				Ref:             intent.Ref,
				Version:         intent.Version,
				HealthURL:       inventory.CellHealthURL(cell.Deployment, proj),
				PreviousVersion: prevVer,
				PlanID:          planID,
			}
			if p.Artifact != nil {
				vars.ArtifactURL = p.Artifact.URL
				vars.ArtifactSHA256 = p.Artifact.SHA256
			}
			if vars.HealthURL == "" && vars.Port == "0" {
				vars.Port = ""
			}

			if issues := runbook.LintSafetyWithDir(doc.Spec, cell.Server.OS, cell.Deployment.Dir); runbook.HasErrors(issues) {
				return nil, fmt.Errorf("runbook safety lint failed for %s: %v", key, issues)
			}
			rendered, err := runbook.RenderSpec(doc.Spec, vars, cell.Server.OS)
			if err != nil {
				return nil, fmt.Errorf("render runbook for %s: %w", key, err)
			}

			wave.Targets = append(wave.Targets, TargetSnapshot{
				Server:     cell.Server.Name,
				Address:    cell.Server.Address,
				OS:         cell.Server.OS,
				AccessType: cell.Server.Access.Type,
				AccessURL:  cell.Server.Access.URL,
				AccessUser: cell.Server.Access.User,
				AccessPort: cell.Server.Access.Port,
				Credential: cell.Server.Access.Credential,
				Dir:        cell.Deployment.Dir,
				Port:       cell.Deployment.Port,
				Service:    cell.Deployment.Service,
				Tags:       cell.EffectiveTags,
				Precheck:   rendered.Precheck,
				Deploy:     rendered.Deploy,
				Verify:     rendered.Verify,
				Rollback:   rendered.Rollback,
			})
		}
		p.Waves = append(p.Waves, wave)
	}

	hash, err := ComputeHash(p)
	if err != nil {
		return nil, err
	}
	p.Hash = hash
	return p, nil
}

func lookupCell(inv *inventory.Inventory, key inventory.CellKey) (inventory.CellView, bool) {
	var dep inventory.Deployment
	found := false
	for _, d := range inv.Deployments {
		if d.Project == key.Project && d.Server == key.Server {
			dep = d
			found = true
			break
		}
	}
	if !found {
		return inventory.CellView{}, false
	}
	var proj inventory.Project
	var srv inventory.Server
	for _, p := range inv.Projects {
		if p.Name == key.Project {
			proj = p
			break
		}
	}
	for _, s := range inv.Servers {
		if s.Name == key.Server {
			srv = s
			break
		}
	}
	return inventory.CellView{
		Key:           key,
		Deployment:    dep,
		Project:       proj,
		Server:        srv,
		EffectiveTags: inventory.EffectiveTags(dep, srv),
	}, true
}
