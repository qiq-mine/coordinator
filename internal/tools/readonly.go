package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/qiq-mine/coordinator/internal/artifact"
	"github.com/qiq-mine/coordinator/internal/channel"
	"github.com/qiq-mine/coordinator/internal/executor"
	"github.com/qiq-mine/coordinator/internal/inventory"
	"github.com/qiq-mine/coordinator/internal/knowledge"
	"github.com/qiq-mine/coordinator/internal/observe"
	"github.com/qiq-mine/coordinator/internal/plan"
	"github.com/qiq-mine/coordinator/internal/probe"
	"github.com/qiq-mine/coordinator/internal/redact"
	"github.com/qiq-mine/coordinator/internal/runbook"
)

const maxToolOutputBytes = 8192

// ReadOnlyToolset 聚合全部只读工具。严禁在此结构体或包内挂载任何修改目标机器的工具。
type ReadOnlyToolset struct {
	inv      *inventory.Manager
	rb       *runbook.Store
	prober   *probe.Prober
	obs      *observe.Store
	channels *channel.Registry
	plans    *plan.Store
	exec     *executor.Engine
	know     *knowledge.Store
	scrubber     *redact.Scrubber
	client       *http.Client
	artifactAuth artifact.StoreAuth
}

// SetKnowledge 注入经验沉淀 Store（用于 read_knowledge 只读查询）。
func (t *ReadOnlyToolset) SetKnowledge(k *knowledge.Store) {
	t.know = k
}

// SetArtifactStore 接入产物存储地址与已解析凭据，供 resolve_artifact 读取私有存储元数据。
func (t *ReadOnlyToolset) SetArtifactStore(storeURL, credential string) {
	t.artifactAuth = artifact.StoreAuth{StoreURL: storeURL, Credential: credential}
}

// ReadKnowledge 读取项目或机器最近 limit 条经验（默认项目 15 条、机器 10 条）。
func (t *ReadOnlyToolset) ReadKnowledge(scope, name string, limit int) ([]knowledge.Entry, error) {
	if t.know == nil {
		return []knowledge.Entry{}, nil
	}
	return t.know.ReadRecent(scope, name, limit)
}

// NewReadOnlyToolset 创建只读工具集。
func NewReadOnlyToolset(
	inv *inventory.Manager,
	rb *runbook.Store,
	prober *probe.Prober,
	obs *observe.Store,
	channels *channel.Registry,
	plans *plan.Store,
	exec *executor.Engine,
	scrubber *redact.Scrubber,
) *ReadOnlyToolset {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	return &ReadOnlyToolset{
		inv:      inv,
		rb:       rb,
		prober:   prober,
		obs:      obs,
		channels: channels,
		plans:    plans,
		exec:     exec,
		scrubber: scrubber,
		client:   &http.Client{},
	}
}

func (t *ReadOnlyToolset) formatJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"error":%q}`, t.scrubber.Scrub(err.Error()))
	}
	return redact.TailLines(t.scrubber.Scrub(string(raw)), 200, maxToolOutputBytes)
}

func (t *ReadOnlyToolset) ReadInventory() string {
	if t.inv == nil || t.inv.Current() == nil {
		return `{"error":"inventory not loaded"}`
	}
	return t.formatJSON(t.inv.Current())
}

func (t *ReadOnlyToolset) ReadRunbook(project, osName string) (string, error) {
	if t.rb == nil {
		return "", fmt.Errorf("runbook store not configured")
	}
	doc, err := t.rb.Load(project, osName)
	if err != nil {
		return "", err
	}
	return redact.TailLines(t.scrubber.Scrub(doc.RawMarkdown), 200, maxToolOutputBytes), nil
}

func (t *ReadOnlyToolset) ProbeCells(ctx context.Context, project string, cache *ProbeCache) ([]probe.CellReport, error) {
	if t.inv == nil || t.prober == nil {
		return nil, fmt.Errorf("prober not configured")
	}
	cells := t.inv.CellsForProject(project)
	if len(cells) == 0 {
		return nil, fmt.Errorf("no deployment cells for project %q", project)
	}
	reps := t.prober.ProbeCells(ctx, cells)
	for i := range reps {
		reps[i].Error = t.scrubber.Scrub(reps[i].Error)
	}
	if cache != nil {
		cache.Put(reps...)
	}
	if t.obs != nil {
		_ = t.obs.Upsert(ctx, reps)
	}
	return reps, nil
}

func (t *ReadOnlyToolset) Investigate(ctx context.Context, serverName, question string) (channel.Report, error) {
	if t.inv == nil || t.channels == nil {
		return channel.Report{}, fmt.Errorf("channels not configured")
	}
	inv := t.inv.Current()
	if inv == nil {
		return channel.Report{}, fmt.Errorf("inventory not loaded")
	}
	var srv inventory.Server
	found := false
	for _, s := range inv.Servers {
		if s.Name == serverName {
			srv = s
			found = true
			break
		}
	}
	if !found {
		return channel.Report{}, fmt.Errorf("server %q not found", serverName)
	}
	investigator, err := t.channels.InvestigatorForServer(srv)
	if err != nil {
		return channel.Report{}, err
	}
	return investigator.Investigate(ctx, question)
}

func (t *ReadOnlyToolset) ResolveArtifact(ctx context.Context, projectName, version string) (artifact.Meta, error) {
	if t.inv == nil || t.inv.Current() == nil {
		return artifact.Meta{}, fmt.Errorf("inventory not loaded")
	}
	for _, p := range t.inv.Current().Projects {
		if p.Name == projectName {
			return artifact.ResolveWithStore(ctx, p, version, t.client, t.artifactAuth)
		}
	}
	return artifact.Meta{}, fmt.Errorf("project %q not found", projectName)
}

func (t *ReadOnlyToolset) ListSimilarProjects(projectType string) []inventory.Project {
	if t.inv == nil || t.inv.Current() == nil {
		return nil
	}
	var out []inventory.Project
	for _, p := range t.inv.Current().Projects {
		if p.Type == projectType {
			out = append(out, p)
		}
	}
	return out
}

func (t *ReadOnlyToolset) QueryPlans(ctx context.Context, limit int) ([]*plan.Plan, error) {
	if t.plans == nil {
		return nil, fmt.Errorf("plan store not configured")
	}
	return t.plans.List(ctx, limit)
}

func (t *ReadOnlyToolset) QueryObservations(ctx context.Context) (map[inventory.CellKey]probe.CellReport, error) {
	if t.obs == nil {
		return nil, fmt.Errorf("observe store not configured")
	}
	return t.obs.Latest(ctx)
}

func (t *ReadOnlyToolset) ReadRunLog(ctx context.Context, runID string) ([]executor.StepRecord, error) {
	if t.exec == nil {
		return nil, fmt.Errorf("executor not configured")
	}
	steps, err := t.exec.ListSteps(ctx, runID)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		steps[i].Output = t.scrubber.Scrub(steps[i].Output)
	}
	return steps, nil
}
