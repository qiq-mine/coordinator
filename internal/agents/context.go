package agents

import (
	"strings"
)

// inventorySummaryForPrompt 返回给规划模型看的清单摘要（项目、机器、格子），不含凭据引用。
func (r *Runtime) inventorySummaryForPrompt() string {
	if r.inv == nil || r.inv.Current() == nil {
		return ""
	}
	inv := r.inv.Current()
	var b strings.Builder
	b.WriteString("项目：\n")
	for _, p := range inv.Projects {
		b.WriteString("- ")
		b.WriteString(p.Name)
		b.WriteString(" type=")
		b.WriteString(p.Type)
		b.WriteString(" verify=")
		b.WriteString(p.Verify)
		if p.HealthURL != "" {
			b.WriteString(" healthUrl=")
			b.WriteString(p.HealthURL)
		} else {
			b.WriteString(" healthUrl=(无，验证依据较弱)")
		}
		if len(p.DependsOn) > 0 {
			b.WriteString(" dependsOn=")
			b.WriteString(strings.Join(p.DependsOn, ","))
		}
		b.WriteByte('\n')
	}
	b.WriteString("服务器：\n")
	for _, s := range inv.Servers {
		b.WriteString("- ")
		b.WriteString(s.Name)
		b.WriteString(" os=")
		b.WriteString(s.OS)
		b.WriteString(" access=")
		b.WriteString(s.Access.Type)
		if len(s.Tags) > 0 {
			b.WriteString(" tags=")
			b.WriteString(strings.Join(s.Tags, ","))
		}
		b.WriteByte('\n')
	}
	b.WriteString("部署格子：\n")
	for _, d := range inv.Deployments {
		b.WriteString("- ")
		b.WriteString(d.Project)
		b.WriteByte('@')
		b.WriteString(d.Server)
		b.WriteString(" dir=")
		b.WriteString(d.Dir)
		if d.Service != "" {
			b.WriteString(" service=")
			b.WriteString(d.Service)
		}
		b.WriteByte('\n')
	}
	if r.scrubber != nil {
		return r.scrubber.Scrub(b.String())
	}
	return b.String()
}

func (r *Runtime) appendInventoryContext(prompt string) string {
	sum := r.inventorySummaryForPrompt()
	if sum == "" {
		return prompt
	}
	return prompt + "\n\n当前清单摘要：\n" + sum
}
