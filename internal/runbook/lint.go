package runbook

import (
	"path"
	"regexp"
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

var reDotNetDirectoryDelete = regexp.MustCompile(`(?i)\[\s*(?:system\.)?io\.directory\s*\]\s*::\s*delete\s*\(`)

// dangerousRollbackDeletion 将脚本拆成词法 token 与命令段，识别拆散的 flag、
// 不同顺序的 Remove-Item 参数、变量/IFS 绕过以及模板/具体部署目录/版本目录删除目标。
func dangerousRollbackDeletion(script, dir string) bool {
	if reDotNetDirectoryDelete.MatchString(script) {
		return true
	}
	script = expandIFS(script)
	vars := make(map[string]bool)
	for _, tokens := range shellSegments(script) {
		updateDangerousAssignments(tokens, dir, vars)
		if shellInterpreterDangerous(tokens) ||
			linuxRmDangerous(tokens, dir, vars) ||
			linuxFindDangerous(tokens, dir, vars) ||
			windowsRemoveDangerous(tokens, dir, vars) {
			return true
		}
	}
	return false
}

func expandIFS(script string) string {
	script = strings.ReplaceAll(script, "${IFS}", " ")
	script = strings.ReplaceAll(script, "$IFS", " ")
	return script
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
			if i+1 < len(script) {
				next := script[i+1]
				if next == '\n' {
					i++
					continue
				}
				// find -exec ... \; 等转义分隔符属于参数，不应切段。
				if next == ';' || next == '|' || next == '&' || next == '(' || next == ')' {
					buf.WriteByte(next)
					i++
					inToken = true
					continue
				}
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

// linuxCommandName 去掉命令名前后的花括号并处理 /bin/rm、\rm、r\m 等等价写法。
func linuxCommandName(tok string) string {
	t := strings.TrimSpace(trimCommandToken(tok))
	t = strings.ReplaceAll(t, "\\", "")
	if t == "" {
		return ""
	}
	return path.Base(t)
}

func updateDangerousAssignments(tokens []string, dir string, vars map[string]bool) {
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		// POSIX / PowerShell 紧凑写法：NAME=value、$name=value；
		// 等号与值之间允许被 shellSegments 拆到下一 token：$d= "{{dir}}"。
		if eq := strings.IndexByte(tok, '='); eq > 0 {
			if name, ok := shellAssignmentName(tok[:eq]); ok {
				rhs := strings.Trim(tok[eq+1:], `"'`)
				if rhs == "" && i+1 < len(tokens) {
					rhs = strings.Trim(tokens[i+1], `"'`)
				}
				if targetOrVariableDangerous(rhs, dir, vars) {
					vars[name] = true
				}
			}
		}
		// PowerShell 空格变体：$name = value、$name =value、$name= value。
		if strings.HasPrefix(tok, "$") {
			if name, ok := shellAssignmentName(tok); ok && i+1 < len(tokens) {
				switch {
				case tokens[i+1] == "=" && i+2 < len(tokens):
					if targetOrVariableDangerous(strings.Trim(tokens[i+2], `"'`), dir, vars) {
						vars[name] = true
					}
				case strings.HasPrefix(tokens[i+1], "="):
					rhs := strings.Trim(strings.TrimPrefix(tokens[i+1], "="), `"'`)
					if rhs == "" && i+2 < len(tokens) {
						rhs = strings.Trim(tokens[i+2], `"'`)
					}
					if targetOrVariableDangerous(rhs, dir, vars) {
						vars[name] = true
					}
				}
			}
		}
	}
}

func shellAssignmentName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	name = strings.TrimPrefix(name, "$")
	if !isShellIdentifier(name) {
		return "", false
	}
	return name, true
}

func shellInterpreterDangerous(tokens []string) bool {
	if len(tokens) == 0 {
		return false
	}
	switch linuxCommandName(tokens[0]) {
	case "eval", "xargs":
		// 词法 lint 看不进引号内整串与管道下游，默认拒绝回滚段使用解释器/下游执行器。
		return true
	case "sh", "bash":
		for _, a := range tokens[1:] {
			low := strings.ToLower(a)
			if low == "--command" {
				return true
			}
			if strings.HasPrefix(low, "-") && !strings.HasPrefix(low, "--") && strings.ContainsRune(low[1:], 'c') {
				return true
			}
		}
	}
	return false
}

func isShellIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

func targetOrVariableDangerous(tok, dir string, vars map[string]bool) bool {
	t := strings.TrimSpace(strings.Trim(tok, `"'`))
	if strings.HasPrefix(t, "${") {
		if end := strings.IndexByte(t, '}'); end > 2 {
			name := t[2:end]
			if vars[name] {
				return true
			}
		}
	}
	if strings.HasPrefix(t, "$") {
		name := strings.TrimPrefix(t, "$")
		if i := strings.IndexAny(name, "/"); i >= 0 {
			name = name[:i]
		}
		if vars[name] {
			return true
		}
	}
	return isDangerousDeletionTarget(t, dir)
}

func linuxRmDangerous(tokens []string, dir string, vars map[string]bool) bool {
	for i, tok := range tokens {
		if linuxCommandName(tok) != "rm" {
			continue
		}
		recursive := false
		dangerousTarget := false
		for _, a := range tokens[i+1:] {
			if a == "--" {
				continue
			}
			if strings.HasPrefix(a, "--") {
				opt := strings.TrimPrefix(a, "--")
				if eq := strings.IndexByte(opt, '='); eq >= 0 {
					opt = opt[:eq]
				}
				// GNU getopt_long 支持无歧义前缀，如 --rec 等价 --recursive。
				if opt != "" && strings.HasPrefix("recursive", strings.ToLower(opt)) {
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
			if targetOrVariableDangerous(a, dir, vars) {
				dangerousTarget = true
			}
		}
		if recursive && dangerousTarget {
			return true
		}
	}
	return false
}

func rmSubcommandRecursive(tokens []string) bool {
	if len(tokens) == 0 || linuxCommandName(tokens[0]) != "rm" {
		return false
	}
	for _, a := range tokens[1:] {
		if a == "--" || a == "{}" || a == "+" || a == ";" {
			continue
		}
		if strings.HasPrefix(a, "--") {
			opt := strings.TrimPrefix(a, "--")
			if eq := strings.IndexByte(opt, '='); eq >= 0 {
				opt = opt[:eq]
			}
			if opt != "" && strings.HasPrefix("recursive", strings.ToLower(opt)) {
				return true
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 && strings.ContainsAny(a[1:], "rR") {
			return true
		}
	}
	return false
}

func linuxFindDangerous(tokens []string, dir string, vars map[string]bool) bool {
	for i, tok := range tokens {
		if linuxCommandName(tok) != "find" {
			continue
		}
		dangerousPath := false
		j := i + 1
		for ; j < len(tokens); j++ {
			a := tokens[j]
			if a == "!" || a == "," || strings.HasPrefix(a, "-") || strings.HasPrefix(a, "(") {
				break
			}
			if targetOrVariableDangerous(a, dir, vars) {
				dangerousPath = true
			}
		}
		if !dangerousPath {
			continue
		}
		for ; j < len(tokens); j++ {
			a := tokens[j]
			low := strings.ToLower(a)
			if low == "-delete" {
				return true
			}
			if low == "-exec" || low == "-execdir" || low == "-ok" || low == "-okdir" {
				sub := tokens[j+1:]
				for k, s := range sub {
					if s == "+" || s == ";" {
						sub = sub[:k]
						break
					}
				}
				if rmSubcommandRecursive(sub) {
					return true
				}
			}
		}
	}
	return false
}

// isPowerShellPathOption 识别 -LiteralPath/-Path 的全称及合法前缀缩写（含 -lp 兼容旧写法）。
func isPowerShellPathOption(opt string) bool {
	if opt == "-lp" {
		return true
	}
	if len(opt) < 2 {
		return false
	}
	return strings.HasPrefix("-literalpath", opt) || strings.HasPrefix("-path", opt)
}

func windowsRemoveDangerous(tokens []string, dir string, vars map[string]bool) bool {
	for i, tok := range tokens {
		rawCmd := strings.ToLower(trimCommandToken(tok))
		cmd := strings.TrimSuffix(rawCmd, ".exe")
		switch cmd {
		case "remove-item", "ri", "del", "erase", "rd", "rmdir":
			recursive := false
			dangerousTarget := false
			for _, a := range tokens[i+1:] {
				if strings.HasPrefix(a, "-") || strings.HasPrefix(a, "/") {
					low := strings.ToLower(strings.Trim(a, "{}"))
					opt := low
					if colon := strings.IndexByte(opt, ':'); colon >= 0 {
						opt = opt[:colon]
						// PowerShell 允许把路径值直接粘在参数后：-LiteralPath:{{dir}}、-Path:$d
						// 及其合法前缀缩写（-Lit:、-Pa: 等）；变量追踪与普通目标一致。
						if isPowerShellPathOption(opt) {
							if c := strings.IndexByte(a, ':'); c >= 0 && targetOrVariableDangerous(a[c+1:], dir, vars) {
								dangerousTarget = true
							}
						}
					}
					if (strings.HasPrefix(opt, "-") && len(opt) >= 2 && strings.HasPrefix("-recurse", opt)) ||
						strings.HasPrefix(low, "-recurse:") || low == "/s" {
						recursive = true
					}
					continue
				}
				if targetOrVariableDangerous(a, dir, vars) {
					dangerousTarget = true
				}
			}
			if recursive && dangerousTarget {
				return true
			}
		case "robocopy":
			for _, a := range tokens[i+1:] {
				if strings.EqualFold(strings.TrimSpace(a), "/MIR") {
					return true
				}
			}
		}
	}
	return false
}

func isDangerousDeletionTarget(tok, dir string) bool {
	t := strings.TrimSpace(strings.Trim(tok, `"'`))
	if t == "" {
		return false
	}
	if t == "." || t == "./" || t == "*" || t == "./*" {
		return true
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
	p = path.Clean(p)
	if p == "" || p == "." {
		return p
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
