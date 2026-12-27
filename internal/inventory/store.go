package inventory

import (
	"context"
	"fmt"
	"sync"
)

// Manager 负责加载、缓存清单并提供只读查询和部署手册回写。
type Manager struct {
	repo *GitRepo
	mu   sync.RWMutex
	inv  *Inventory
}

// NewManager 创建一个新的清单 Manager。
func NewManager(repo *GitRepo) *Manager {
	return &Manager{repo: repo}
}

// Repo 返回底层 GitRepo（供 runbook / knowledge 复用）。
func (m *Manager) Repo() *GitRepo {
	return m.repo
}

// Load 从本地仓库读取并校验 inventory.yaml（不强拉远端，适合启动或离线测试）。
func (m *Manager) Load(ctx context.Context) (*Inventory, error) {
	_ = ctx
	data, err := m.repo.ReadFile("inventory.yaml")
	if err != nil {
		return nil, fmt.Errorf("read inventory.yaml: %w", err)
	}
	inv, err := ParseYAMLStrict(data)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.inv = inv
	m.mu.Unlock()
	return inv, nil
}

// Reload 先拉取远端清单仓库（若配置了 remote），再重新解析 inventory.yaml。
// 部署手册按文件现读，重载后下一次 Load 即生效。
func (m *Manager) Reload(ctx context.Context) (*Inventory, error) {
	if m.repo != nil && m.repo.HasRemote() {
		if err := m.repo.Pull(ctx); err != nil {
			return nil, err
		}
	}
	return m.Load(ctx)
}

// Current 返回最近一次加载的清单副本指针。
func (m *Manager) Current() *Inventory {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.inv
}

// CellByKey 查询指定部署格子视图。
func (m *Manager) CellByKey(key CellKey) (CellView, bool) {
	m.mu.RLock()
	inv := m.inv
	m.mu.RUnlock()
	if inv == nil {
		return CellView{}, false
	}
	var dep Deployment
	found := false
	for _, d := range inv.Deployments {
		if d.Project == key.Project && d.Server == key.Server {
			dep = d
			found = true
			break
		}
	}
	if !found {
		return CellView{}, false
	}
	var proj Project
	var srv Server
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
	return CellView{
		Key:           key,
		Deployment:    dep,
		Project:       proj,
		Server:        srv,
		EffectiveTags: EffectiveTags(dep, srv),
	}, true
}

// EffectiveTags 返回指定格子的有效标签。
func (m *Manager) EffectiveTags(key CellKey) []string {
	cell, ok := m.CellByKey(key)
	if !ok {
		return nil
	}
	return cell.EffectiveTags
}

// CellsForProject 返回某项目的所有部署格子。
func (m *Manager) CellsForProject(project string) []CellView {
	m.mu.RLock()
	inv := m.inv
	m.mu.RUnlock()
	if inv == nil {
		return nil
	}
	var out []CellView
	for _, d := range inv.Deployments {
		if d.Project != project {
			continue
		}
		if cv, ok := m.CellByKey(CellKey{Project: d.Project, Server: d.Server}); ok {
			out = append(out, cv)
		}
	}
	return out
}

// CommitRunbook 将经批准且执行成功的部署手册草稿提交并推送到清单仓库。
func (m *Manager) CommitRunbook(ctx context.Context, project string, content []byte, planID string) error {
	rel := fmt.Sprintf("runbooks/%s.md", project)
	msg := fmt.Sprintf("chore(runbook): update %s runbook from %s", project, planID)
	return m.repo.CommitAndPush(ctx, map[string][]byte{rel: content}, msg)
}
