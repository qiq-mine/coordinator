package runbook

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// 仅识别带唯一标记 coordinator-runbook 的 YAML 代码块，避免误解析文档示例块。
var reRunbookBlock = regexp.MustCompile("(?s)```yaml\\s+coordinator-runbook\\s*\\n(.*?)```")

type rawEnvelope struct {
	OS       osSections `yaml:"os"`
	Precheck []Step     `yaml:"precheck"`
	Deploy   []Step     `yaml:"deploy"`
	Verify   []Step     `yaml:"verify"`
	Rollback []Step     `yaml:"rollback"`
}

// osSections 接受标准写法 `os: { linux: ... }`，也接受模型常见误写 `os: linux`。
type osSections struct {
	byName map[string]Spec
	single string
}

func (o *osSections) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || value.Kind == 0 {
		return nil
	}
	switch value.Kind {
	case yaml.ScalarNode:
		o.single = strings.TrimSpace(value.Value)
		return nil
	case yaml.MappingNode:
		o.byName = map[string]Spec{}
		return value.Decode(&o.byName)
	default:
		return fmt.Errorf("os must be a mapping or OS name string")
	}
}

// Parse 从部署手册 Markdown 中提取指定 OS 的步骤规格并校验必填区块。
func Parse(markdown, osName string) (*Document, error) {
	if osName != "linux" && osName != "windows" {
		return nil, fmt.Errorf("unsupported os %q (want linux|windows)", osName)
	}
	matches := reRunbookBlock.FindAllStringSubmatch(markdown, -1)
	if len(matches) == 0 {
		return nil, fmt.Errorf("runbook missing ```yaml coordinator-runbook block")
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("runbook has multiple coordinator-runbook blocks (%d)", len(matches))
	}
	var env rawEnvelope
	if err := yaml.Unmarshal([]byte(matches[0][1]), &env); err != nil {
		return nil, fmt.Errorf("parse coordinator-runbook yaml: %w", err)
	}

	var spec Spec
	if len(env.OS.byName) > 0 {
		s, ok := env.OS.byName[osName]
		if !ok {
			return nil, fmt.Errorf("runbook has no section for os %q", osName)
		}
		spec = s
	} else {
		if env.OS.single != "" && env.OS.single != osName {
			return nil, fmt.Errorf("runbook has no section for os %q", osName)
		}
		spec = Spec{
			Precheck: env.Precheck,
			Deploy:   env.Deploy,
			Verify:   env.Verify,
			Rollback: env.Rollback,
		}
	}

	if len(spec.Deploy) == 0 {
		return nil, fmt.Errorf("runbook missing required deploy steps")
	}
	if len(spec.Verify) == 0 {
		return nil, fmt.Errorf("runbook missing required verify steps")
	}
	if len(spec.Rollback) == 0 {
		return nil, fmt.Errorf("runbook missing required rollback steps")
	}

	if err := parseStepTimeouts(&spec); err != nil {
		return nil, err
	}

	return &Document{
		OS:          osName,
		RawMarkdown: markdown,
		Spec:        spec,
	}, nil
}

func parseStepTimeouts(spec *Spec) error {
	for _, list := range []*[]Step{&spec.Precheck, &spec.Deploy, &spec.Verify, &spec.Rollback} {
		for i := range *list {
			raw := strings.TrimSpace((*list)[i].TimeoutRaw)
			if raw == "" {
				continue
			}
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return fmt.Errorf("step %q invalid timeout %q", (*list)[i].Name, raw)
			}
			(*list)[i].Timeout = d
		}
	}
	return nil
}
