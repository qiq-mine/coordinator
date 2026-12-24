package runbook

import (
	"regexp"
	"strings"
)

var (
	reLinuxRmRFDir   = regexp.MustCompile(`(?i)\brm\s+(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|--recursive)\s+['"]?(\{\{dir\}\}|/[^'"\s]*releases)`)
	reWinRemoveDir   = regexp.MustCompile(`(?i)Remove-Item\s+.*-Recurse.*(\{\{dir\}\}|releases)`)
	reRollbackDelRel = regexp.MustCompile(`(?i)(rm\s+-[a-z]*r|Remove-Item\s+.*-Recurse).*releases`)
)

// LintSafety 对部署手册执行安全检查，返回严重错误和警告。
func LintSafety(spec Spec, osName string) []LintIssue {
	var issues []LintIssue
	_ = osName

	for _, st := range spec.Rollback {
		if reLinuxRmRFDir.MatchString(st.Run) || reWinRemoveDir.MatchString(st.Run) || reRollbackDelRel.MatchString(st.Run) {
			issues = append(issues, LintIssue{
				Severity: SeverityError,
				Phase:    "rollback",
				Step:     st.Name,
				Message:  "回滚步骤禁止删除部署目录或 releases/ 版本目录",
			})
		}
	}

	if len(spec.Deploy) > 0 {
		first := strings.ToLower(spec.Deploy[0].Run)
		if !strings.Contains(first, "previous.") && !strings.Contains(first, "readlink") && !strings.Contains(first, "target") {
			issues = append(issues, LintIssue{
				Severity: SeverityWarning,
				Phase:    "deploy",
				Step:     spec.Deploy[0].Name,
				Message:  "部署第一步建议记录当前版本指向（previous.{{planID}}）以保证安全回滚",
			})
		}
	}

	for _, st := range spec.Deploy {
		low := strings.ToLower(st.Run)
		if (strings.Contains(low, "curl") || strings.Contains(low, "invoke-webrequest")) &&
			strings.Contains(low, "artifacturl") &&
			!strings.Contains(low, "sha256") &&
			!strings.Contains(low, "get-filehash") {
			issues = append(issues, LintIssue{
				Severity: SeverityWarning,
				Phase:    "deploy",
				Step:     st.Name,
				Message:  "下载产物步骤未检测到 sha256 校验",
			})
		}
	}

	return issues
}

// HasErrors 判断 lint 结果中是否包含阻断级别的严重问题。
func HasErrors(issues []LintIssue) bool {
	for _, is := range issues {
		if is.Severity == SeverityError {
			return true
		}
	}
	return false
}
