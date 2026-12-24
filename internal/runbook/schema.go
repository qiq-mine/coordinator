package runbook

import "time"

// Step 描述部署手册中的单个可执行步骤。
type Step struct {
	Name         string        `yaml:"name" json:"name"`
	Run          string        `yaml:"run" json:"run"`
	Timeout      time.Duration `yaml:"-" json:"timeout,omitempty"`
	TimeoutRaw   string        `yaml:"timeout,omitempty" json:"-"`
	Irreversible bool          `yaml:"irreversible,omitempty" json:"irreversible,omitempty"`
}

// Spec 描述某个 OS 下的四阶段步骤定义。
type Spec struct {
	Precheck []Step `yaml:"precheck,omitempty" json:"precheck,omitempty"`
	Deploy   []Step `yaml:"deploy" json:"deploy"`
	Verify   []Step `yaml:"verify" json:"verify"`
	Rollback []Step `yaml:"rollback" json:"rollback"`
}

// Document 表示解析后的部署手册。
type Document struct {
	Project     string `json:"project"`
	OS          string `json:"os"`
	RawMarkdown string `json:"rawMarkdown"`
	Spec        Spec   `json:"spec"`
}

// Vars 是部署手册模板渲染唯一允许的白名单变量集合。
type Vars struct {
	Dir             string
	Port            string
	Service         string
	Ref             string
	Version         string
	HealthURL       string
	PreviousVersion string
	PlanID          string
	ArtifactURL     string
	ArtifactSHA256  string
}

// LintSeverity 表示安全 lint 问题级别。
type LintSeverity string

const (
	SeverityError   LintSeverity = "error"
	SeverityWarning LintSeverity = "warning"
)

// LintIssue 描述部署手册安全 lint 发现的问题。
type LintIssue struct {
	Severity LintSeverity `json:"severity"`
	Phase    string       `json:"phase"`
	Step     string       `json:"step"`
	Message  string       `json:"message"`
}
