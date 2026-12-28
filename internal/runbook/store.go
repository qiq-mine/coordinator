package runbook

import (
	"fmt"

	"github.com/qiq-mine/coordinator/internal/inventory"
)

// Store 从清单仓库读取并解析部署手册。
type Store struct {
	repo *inventory.GitRepo
}

// NewStore 创建手册 Store。
func NewStore(repo *inventory.GitRepo) *Store {
	return &Store{repo: repo}
}

// Load 读取指定项目与 OS 的部署手册。
func (s *Store) Load(project, osName string) (*Document, error) {
	raw, err := s.repo.ReadFile(fmt.Sprintf("runbooks/%s.md", project))
	if err != nil {
		return nil, err
	}
	doc, err := Parse(string(raw), osName)
	if err != nil {
		return nil, err
	}
	if issues := LintSafety(doc.Spec, osName); HasErrors(issues) {
		return nil, fmt.Errorf("runbook %s (%s) failed safety lint: %s", project, osName, lintErrorSummary(issues))
	}
	doc.Project = project
	return doc, nil
}
