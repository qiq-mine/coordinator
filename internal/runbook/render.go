package runbook

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

var (
	rePlaceholder = regexp.MustCompile(`\{\{([a-zA-Z0-9_]+)\}\}`)
	reGitRefSafe  = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]{0,127}$`)
	rePlanIDSafe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	reSHA256      = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	reServiceSafe = regexp.MustCompile(`^[A-Za-z0-9._@:-]{1,128}$`)
	reLinuxDir    = regexp.MustCompile(`^/[A-Za-z0-9._@+/-]+$`)
	reWindowsDir  = regexp.MustCompile(`^[A-Za-z]:[\\/][A-Za-z0-9._@+\\/-]*$`)
)

// RenderSpec 使用白名单变量与严格格式校验渲染整个 Spec，按目标 OS 执行 single-quote 转义。
func RenderSpec(spec Spec, vars Vars, osName string) (Spec, error) {
	if osName != "linux" && osName != "windows" {
		return Spec{}, fmt.Errorf("unsupported os %q", osName)
	}
	// 必须在渲染前执行安全 lint，否则 {{dir}} 被替换为具体路径后会绕过检查。
	if issues := LintSafetyWithDir(spec, osName, vars.Dir); HasErrors(issues) {
		return Spec{}, fmt.Errorf("runbook lint safety failed before render: %s", lintErrorSummary(issues))
	}
	out := Spec{
		Precheck: make([]Step, len(spec.Precheck)),
		Deploy:   make([]Step, len(spec.Deploy)),
		Verify:   make([]Step, len(spec.Verify)),
		Rollback: make([]Step, len(spec.Rollback)),
	}
	renderSlice := func(src, dst []Step) error {
		for i, st := range src {
			rendered, err := renderCommand(st.Run, vars, osName)
			if err != nil {
				return fmt.Errorf("step %q: %w", st.Name, err)
			}
			dst[i] = Step{
				Name:         st.Name,
				Run:          rendered,
				Timeout:      st.Timeout,
				TimeoutRaw:   st.TimeoutRaw,
				Irreversible: st.Irreversible,
			}
		}
		return nil
	}
	if err := renderSlice(spec.Precheck, out.Precheck); err != nil {
		return Spec{}, err
	}
	if err := renderSlice(spec.Deploy, out.Deploy); err != nil {
		return Spec{}, err
	}
	if err := renderSlice(spec.Verify, out.Verify); err != nil {
		return Spec{}, err
	}
	if err := renderSlice(spec.Rollback, out.Rollback); err != nil {
		return Spec{}, err
	}
	return out, nil
}

func renderCommand(tmpl string, vars Vars, osName string) (string, error) {
	if err := rejectQuotedPlaceholders(tmpl); err != nil {
		return "", err
	}
	var renderErr error
	replaced := rePlaceholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		if renderErr != nil {
			return m
		}
		key := m[2 : len(m)-2]
		val, err := lookupAndValidateVar(key, vars)
		if err != nil {
			renderErr = err
			return m
		}
		return quoteForOS(val, osName)
	})
	if renderErr != nil {
		return "", renderErr
	}
	if strings.Contains(replaced, "{{") || strings.Contains(replaced, "}}") {
		return "", fmt.Errorf("unresolved or malformed template placeholder remaining")
	}
	return replaced, nil
}

func rejectQuotedPlaceholders(tmpl string) error {
	matches := rePlaceholder.FindAllStringIndex(tmpl, -1)
	if len(matches) == 0 {
		return nil
	}
	matchIdx := 0
	quote := byte(0)
	for i := 0; i < len(tmpl); i++ {
		if matchIdx < len(matches) && i == matches[matchIdx][0] {
			start, end := matches[matchIdx][0], matches[matchIdx][1]
			adjacentQuote := (start > 0 && (tmpl[start-1] == '\'' || tmpl[start-1] == '"')) ||
				(end < len(tmpl) && (tmpl[end] == '\'' || tmpl[end] == '"'))
			if quote != 0 || adjacentQuote {
				return fmt.Errorf("template placeholder %s must not be wrapped in quotes or nested inside quotes", tmpl[start:end])
			}
			i = end - 1
			matchIdx++
			continue
		}
		c := tmpl[i]
		if quote == 0 {
			switch c {
			case '\'', '"':
				quote = c
			case '\\':
				if i+1 < len(tmpl) {
					i++
				}
			}
			continue
		}
		if quote == '\'' {
			if c == '\'' {
				if i+1 < len(tmpl) && tmpl[i+1] == '\'' {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		// double quoted
		if c == '"' {
			quote = 0
		} else if c == '\\' && i+1 < len(tmpl) {
			i++
		}
	}
	return nil
}

func lintErrorSummary(issues []LintIssue) string {
	var msgs []string
	for _, is := range issues {
		if is.Severity == SeverityError {
			msgs = append(msgs, is.Phase+"/"+is.Step+": "+is.Message)
		}
	}
	return strings.Join(msgs, "; ")
}

func lookupAndValidateVar(name string, v Vars) (string, error) {
	switch name {
	case "dir":
		if err := validateDir(v.Dir); err != nil {
			return "", err
		}
		return v.Dir, nil
	case "port":
		if strings.TrimSpace(v.Port) == "" {
			return "", fmt.Errorf("missing variable {{port}}")
		}
		p, err := strconv.Atoi(v.Port)
		if err != nil || p < 1 || p > 65535 {
			return "", fmt.Errorf("invalid port %q (want 1-65535)", v.Port)
		}
		return strconv.Itoa(p), nil
	case "service":
		if v.Service == "" {
			return "", fmt.Errorf("missing variable {{service}}")
		}
		if !reServiceSafe.MatchString(v.Service) || strings.HasPrefix(v.Service, "-") {
			return "", fmt.Errorf("invalid service name %q", v.Service)
		}
		return v.Service, nil
	case "ref":
		if err := validateRefOrVersion("ref", v.Ref); err != nil {
			return "", err
		}
		return v.Ref, nil
	case "version":
		if err := validateRefOrVersion("version", v.Version); err != nil {
			return "", err
		}
		return v.Version, nil
	case "previousVersion":
		if v.PreviousVersion == "" {
			return "", fmt.Errorf("missing variable {{previousVersion}}")
		}
		if v.PreviousVersion != "none" {
			if err := validateRefOrVersion("previousVersion", v.PreviousVersion); err != nil {
				return "", err
			}
		}
		return v.PreviousVersion, nil
	case "planID":
		if !rePlanIDSafe.MatchString(v.PlanID) {
			return "", fmt.Errorf("invalid planID %q", v.PlanID)
		}
		return v.PlanID, nil
	case "healthUrl":
		if err := validateHTTPURL("healthUrl", v.HealthURL); err != nil {
			return "", err
		}
		return v.HealthURL, nil
	case "artifactUrl":
		if err := validateHTTPURL("artifactUrl", v.ArtifactURL); err != nil {
			return "", err
		}
		return v.ArtifactURL, nil
	case "artifactSha256":
		if !reSHA256.MatchString(v.ArtifactSHA256) {
			return "", fmt.Errorf("invalid artifactSha256 %q (want 64 hex chars)", v.ArtifactSHA256)
		}
		return strings.ToLower(v.ArtifactSHA256), nil
	default:
		return "", fmt.Errorf("unknown template variable {{%s}}", name)
	}
}

func validateDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("missing variable {{dir}}")
	}
	if strings.ContainsAny(dir, "\x00\r\n\t") {
		return fmt.Errorf("dir contains control characters")
	}
	normalized := strings.ReplaceAll(dir, "\\", "/")
	// 检查路径穿越
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return fmt.Errorf("dir must not contain '..': %q", dir)
		}
	}
	// 禁止根目录
	if normalized == "/" || path.Clean(normalized) == "/" {
		return fmt.Errorf("dir must not be root '/'")
	}
	isLinuxAbs := strings.HasPrefix(dir, "/")
	isWinAbs := len(dir) >= 3 && ((dir[0] >= 'A' && dir[0] <= 'Z') || (dir[0] >= 'a' && dir[0] <= 'z')) && dir[1] == ':' && (dir[2] == '\\' || dir[2] == '/')
	if !isLinuxAbs && !isWinAbs {
		return fmt.Errorf("dir must be an absolute path: %q", dir)
	}
	if isWinAbs && len(strings.Trim(normalized[2:], "/")) == 0 {
		return fmt.Errorf("dir must not be drive root: %q", dir)
	}
	if isLinuxAbs {
		if !reLinuxDir.MatchString(dir) {
			return fmt.Errorf("dir contains forbidden characters: %q", dir)
		}
	} else if !reWindowsDir.MatchString(dir) {
		return fmt.Errorf("dir contains forbidden characters: %q", dir)
	}
	return nil
}

func validateRefOrVersion(field, val string) error {
	if val == "" {
		return fmt.Errorf("missing variable {{%s}}", field)
	}
	if strings.HasPrefix(val, "-") {
		return fmt.Errorf("%s must not start with '-': %q", field, val)
	}
	if strings.Contains(val, "..") || strings.ContainsAny(val, "/\\ \t\r\n;|&$`<>") {
		return fmt.Errorf("%s contains forbidden characters: %q", field, val)
	}
	if !reGitRefSafe.MatchString(val) {
		return fmt.Errorf("invalid %s %q", field, val)
	}
	return nil
}

func validateHTTPURL(field, raw string) error {
	if raw == "" {
		return fmt.Errorf("missing variable {{%s}}", field)
	}
	if strings.ContainsAny(raw, "\x00\r\n\t \"'`$(){}<>|\\^;") {
		return fmt.Errorf("%s contains forbidden characters: %q", field, raw)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be http/https URL: %q", field, raw)
	}
	return nil
}

func quoteForOS(val, osName string) string {
	if osName == "windows" {
		return "'" + strings.ReplaceAll(val, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'"
}
