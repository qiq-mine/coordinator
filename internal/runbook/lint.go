package runbook

import (
	"strings"
)

// LintSafety 对部署手册执行安全检查，返回严重错误和警告。
func LintSafety(spec Spec, osName string) []LintIssue {
	return LintSafetyWithDir(spec, osName, "")
}

// LintSafetyWithDir 在 LintSafety 基础上结合部署目录检查渲染后或具体路径形式的
// 危险回滚删除命令。RenderSpec 之前传入模板 var，渲染后传入 TargetSnapshot.Dir。
func LintSafetyWithDir(spec Spec, osName, dir string) []LintIssue {
	var issues []LintIssue
	_ = osName

	for _, st := range spec.Rollback {
		if dangerousRollbackDeletion(st.Run, dir) {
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

// dangerousRollbackDeletion 将脚本拆成词法 token 与命令段，识别拆散的 flag、
// 不同顺序的 Remove-Item 参数以及模板/具体部署目录/版本目录删除目标。
func dangerousRollbackDeletion(script, dir string) bool {
	for _, tokens := range shellSegments(script) {
		if linuxRmDangerous(tokens, dir) || windowsRemoveDangerous(tokens, dir) {
			return true
		}
	}
	return false
}

func shellSegments(script string) [][]string {
	var segments [][]string
	var cur []string
	var buf strings.Builder
	inToken := false
	quote := byte(0)
	flushToken := func() {
		if inToken {
			cur = append(cur, buf.String())
			buf.Reset()
			inToken = false
		}
	}
	flushSegment := func() {
		flushToken()
		if len(cur) > 0 {
			segments = append(segments, cur)
			cur = nil
		}
	}
	for i := 0; i < len(script); i++ {
		c := script[i]
		if quote != 0 {
			if quote == '\'' {
				if c == '\'' {
					if i+1 < len(script) && script[i+1] == '\'' {
						buf.WriteByte('\'')
						i++
						continue
					}
					quote = 0
					continue
				}
				buf.WriteByte(c)
				continue
			}
			// Double quote: keep backslashes for Windows paths unless escaping a quote/backslash.
			if c == '"' {
				quote = 0
				continue
			}
			if c == '\\' && i+1 < len(script) {
				next := script[i+1]
				if next == '"' || next == '\\' || next == '$' || next == '`' {
					buf.WriteByte(next)
					i++
					continue
				}
			}
			buf.WriteByte(c)
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			inToken = true
		case ' ', '\t', '\r':
			flushToken()
		case '\n', ';', '|', '&', '(', ')':
			flushSegment()
		case '\\':
			if i+1 < len(script) && script[i+1] == '\n' {
				i++
				continue
			}
			buf.WriteByte(c)
			inToken = true
		default:
			buf.WriteByte(c)
			inToken = true
		}
	}
	flushSegment()
	return segments
}

func trimCommandToken(tok string) string {
	return strings.Trim(tok, "{}()")
}

func linuxRmDangerous(tokens []string, dir string) bool {
	for i, tok := range tokens {
		if trimCommandToken(tok) != "rm" {
			continue
		}
		recursive := false
		dangerousTarget := false
		for _, a := range tokens[i+1:] {
			if a == "--" {
				continue
			}
			if strings.HasPrefix(a, "--") {
				if strings.EqualFold(a, "--recursive") {
					recursive = true
				}
				continue
			}
			if strings.HasPrefix(a, "-") && len(a) > 1 {
				if strings.ContainsAny(a[1:], "rR") {
					recursive = true
				}
				continue
			}
			if isDangerousDeletionTarget(a, dir) {
				dangerousTarget = true
			}
		}
		if recursive && dangerousTarget {
			return true
		}
	}
	return false
}

func windowsRemoveDangerous(tokens []string, dir string) bool {
	for i, tok := range tokens {
		cmd := strings.ToLower(trimCommandToken(tok))
		switch cmd {
		case "remove-item", "ri", "del", "erase", "rd", "rmdir":
		default:
			continue
		}
		recursive := false
		dangerousTarget := false
		for _, a := range tokens[i+1:] {
			if strings.HasPrefix(a, "-") || strings.HasPrefix(a, "/") {
				low := strings.ToLower(strings.Trim(a, "{}"))
				if low == "-recurse" || strings.HasPrefix(low, "-recurse:") || low == "/s" {
					recursive = true
				}
				continue
			}
			if isDangerousDeletionTarget(a, dir) {
				dangerousTarget = true
			}
		}
		if recursive && dangerousTarget {
			return true
		}
	}
	return false
}

func isDangerousDeletionTarget(tok, dir string) bool {
	t := strings.TrimSpace(strings.Trim(tok, `"'`))
	if t == "" {
		return false
	}
	if strings.Contains(t, "{{dir}}") || strings.Contains(t, "${dir}") || strings.EqualFold(t, "$dir") {
		return true
	}
	norm := normalizePathForCompare(t)
	if norm == "" {
		return false
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == "releases" {
			return true
		}
	}
	if dir != "" {
		d := normalizePathForCompare(dir)
		if d != "" && (norm == d || strings.HasPrefix(norm, d+"/")) {
			return true
		}
	}
	return false
}

func normalizePathForCompare(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	for len(p) > 1 && strings.HasSuffix(p, "/") {
		p = strings.TrimSuffix(p, "/")
	}
	return strings.ToLower(p)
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
