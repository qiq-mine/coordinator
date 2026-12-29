package inventory

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// CellKey 唯一标识「项目 × 服务器」的一个部署格子。
type CellKey struct {
	Project string `json:"project" yaml:"project"`
	Server  string `json:"server" yaml:"server"`
}

func (k CellKey) String() string {
	return k.Project + "@" + k.Server
}

// Inventory 对应清单仓库 inventory.yaml 的全部结构。观测数据严禁出现在此结构中。
type Inventory struct {
	Servers     []Server     `yaml:"servers" json:"servers"`
	Projects    []Project    `yaml:"projects" json:"projects"`
	Deployments []Deployment `yaml:"deployments" json:"deployments"`
}

// Server 描述一台目标机器及其接入通道配置。
type Server struct {
	Name    string     `yaml:"name" json:"name"`
	Address string     `yaml:"address" json:"address"`
	OS      string     `yaml:"os" json:"os"`
	Access  AccessSpec `yaml:"access" json:"access"`
	Tags    []string   `yaml:"tags" json:"tags"`
}

// AccessSpec 描述 SSH 或 opencode 接入信息。凭据只允许 env:VAR 或 file:/path 引用。
type AccessSpec struct {
	Type            string `yaml:"type" json:"type"`
	URL             string `yaml:"url,omitempty" json:"url,omitempty"`
	User            string `yaml:"user,omitempty" json:"user,omitempty"`
	Port            int    `yaml:"port,omitempty" json:"port,omitempty"`
	Credential      string `yaml:"credential" json:"credential"`
	ReadOnlyAccount bool   `yaml:"readOnlyAccount,omitempty" json:"readOnlyAccount,omitempty"`
}

// Project 描述一个纳管项目。
type Project struct {
	Name      string    `yaml:"name" json:"name"`
	Type      string    `yaml:"type" json:"type"`
	Repo      string    `yaml:"repo" json:"repo"`
	Branch    string    `yaml:"branch" json:"branch"`
	Build     BuildSpec `yaml:"build" json:"build"`
	Verify    string    `yaml:"verify" json:"verify"`
	Rollback  string    `yaml:"rollback" json:"rollback"`
	HealthURL string    `yaml:"healthUrl,omitempty" json:"healthUrl,omitempty"`
	Probe     ProbeSpec `yaml:"probe,omitempty" json:"probe,omitempty"`
	DependsOn []string  `yaml:"dependsOn,omitempty" json:"dependsOn,omitempty"`
	Notes     string    `yaml:"notes,omitempty" json:"notes,omitempty"`
}

// BuildSpec 描述构建位置与产物地址模板。
type BuildSpec struct {
	Where    string `yaml:"where" json:"where"`
	Command  string `yaml:"command,omitempty" json:"command,omitempty"`
	Artifact string `yaml:"artifact,omitempty" json:"artifact,omitempty"`
}

// ProbeSpec 描述可选的版本探测命令覆盖。
type ProbeSpec struct {
	VersionCmd string `yaml:"versionCmd,omitempty" json:"versionCmd,omitempty"`
}

// Deployment 描述一个稀疏的部署格子（项目 × 服务器）。
type Deployment struct {
	Project      string   `yaml:"project" json:"project"`
	Server       string   `yaml:"server" json:"server"`
	Dir          string   `yaml:"dir" json:"dir"`
	Port         int      `yaml:"port,omitempty" json:"port,omitempty"`
	Service      string   `yaml:"service,omitempty" json:"service,omitempty"`
	Tags         []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	KeepReleases int      `yaml:"keepReleases,omitempty" json:"keepReleases,omitempty"`
	HealthURL    string   `yaml:"healthUrl,omitempty" json:"healthUrl,omitempty"`
}

// CellHealthURL 返回格子实际健康检查地址：deployment.healthUrl 覆盖项目级默认值。
func CellHealthURL(d Deployment, p Project) string {
	if strings.TrimSpace(d.HealthURL) != "" {
		return strings.TrimSpace(d.HealthURL)
	}
	return strings.TrimSpace(p.HealthURL)
}

// CellView 是聚合了 Project、Server 与有效标签的只读格子视图。
type CellView struct {
	Key           CellKey    `json:"key"`
	Deployment    Deployment `json:"deployment"`
	Project       Project    `json:"project"`
	Server        Server     `json:"server"`
	EffectiveTags []string   `json:"effectiveTags"`
}

// ParseYAML 严格解析 inventory.yaml（拒绝未知字段，包括误写入的 observed 字段），并执行完整校验。
func ParseYAML(data []byte) (*Inventory, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var inv Inventory
	if err := dec.Decode(&inv); err != nil {
		if err == io.EOF {
			return &Inventory{}, nil
		}
		if strings.Contains(err.Error(), "observed") {
			return nil, fmt.Errorf("inventory parse error: 观测数据不在清单里 (%w)", err)
		}
		return nil, fmt.Errorf("inventory parse error: %w", err)
	}
	// 默认 keepReleases = 3（未显式设置时）
	for i := range inv.Deployments {
		if inv.Deployments[i].KeepReleases == 0 {
			// 注意：区分未设置与显式写 0 需要看 raw node；此处交由 ValidateRawYAML 精确处理。
			inv.Deployments[i].KeepReleases = 3
		}
	}
	if err := Validate(&inv); err != nil {
		return nil, err
	}
	return &inv, nil
}

// ParseYAMLStrict 与 ParseYAML 相同，但能够区分 keepReleases 未填写与显式填 0。
func ParseYAMLStrict(data []byte) (*Inventory, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("inventory parse error: %w", err)
	}
	if hasObservedKey(&root) {
		return nil, fmt.Errorf("inventory parse error: 观测数据不在清单里 (found forbidden field 'observed')")
	}
	explicitZeroKeepReleases := findExplicitZeroKeepReleases(&root)

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var inv Inventory
	if err := dec.Decode(&inv); err != nil {
		if err == io.EOF {
			return &Inventory{}, nil
		}
		return nil, fmt.Errorf("inventory parse error: %w", err)
	}
	for i := range inv.Deployments {
		if inv.Deployments[i].KeepReleases == 0 && !explicitZeroKeepReleases[i] {
			inv.Deployments[i].KeepReleases = 3
		}
	}
	if err := Validate(&inv); err != nil {
		return nil, err
	}
	return &inv, nil
}

func hasObservedKey(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Value == "observed" {
				return true
			}
			if hasObservedKey(n.Content[i+1]) {
				return true
			}
		}
		return false
	}
	for _, c := range n.Content {
		if hasObservedKey(c) {
			return true
		}
	}
	return false
}

func findExplicitZeroKeepReleases(root *yaml.Node) map[int]bool {
	out := make(map[int]bool)
	if root == nil || len(root.Content) == 0 {
		return out
	}
	doc := root.Content[0]
	if doc.Kind != yaml.MappingNode {
		return out
	}
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value != "deployments" {
			continue
		}
		seq := doc.Content[i+1]
		if seq.Kind != yaml.SequenceNode {
			continue
		}
		for idx, item := range seq.Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j+1 < len(item.Content); j += 2 {
				if item.Content[j].Value == "keepReleases" && strings.TrimSpace(item.Content[j+1].Value) == "0" {
					out[idx] = true
				}
			}
		}
	}
	return out
}

// Validate 对 Inventory 执行引用完整性、枚举值、凭据前缀与构建产物约束校验。
func Validate(inv *Inventory) error {
	if inv == nil {
		return fmt.Errorf("inventory is nil")
	}

	servers := make(map[string]Server, len(inv.Servers))
	for i, s := range inv.Servers {
		prefix := fmt.Sprintf("servers[%d]", i)
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("%s.name: required", prefix)
		}
		if _, dup := servers[s.Name]; dup {
			return fmt.Errorf("%s.name: duplicate server %q", prefix, s.Name)
		}
		if strings.TrimSpace(s.Address) == "" {
			return fmt.Errorf("%s.address: required", prefix)
		}
		switch s.OS {
		case "linux", "windows":
		default:
			return fmt.Errorf("%s.os: invalid value %q (want linux|windows)", prefix, s.OS)
		}
		switch s.Access.Type {
		case "ssh":
			if strings.TrimSpace(s.Access.User) == "" {
				return fmt.Errorf("%s.access.user: required for ssh", prefix)
			}
		case "opencode":
			if strings.TrimSpace(s.Access.URL) == "" {
				return fmt.Errorf("%s.access.url: required for opencode", prefix)
			}
		default:
			return fmt.Errorf("%s.access.type: invalid value %q (want ssh|opencode)", prefix, s.Access.Type)
		}
		if !isValidCredentialRef(s.Access.Credential) {
			return fmt.Errorf("%s.access.credential: must start with env: or file: (plaintext forbidden)", prefix)
		}
		servers[s.Name] = s
	}

	projects := make(map[string]Project, len(inv.Projects))
	for i, p := range inv.Projects {
		prefix := fmt.Sprintf("projects[%d]", i)
		if strings.TrimSpace(p.Name) == "" {
			return fmt.Errorf("%s.name: required", prefix)
		}
		if _, dup := projects[p.Name]; dup {
			return fmt.Errorf("%s.name: duplicate project %q", prefix, p.Name)
		}
		switch p.Type {
		case "web", "electron", "service", "other":
		default:
			return fmt.Errorf("%s.type: invalid value %q (want web|electron|service|other)", prefix, p.Type)
		}
		if strings.TrimSpace(p.Repo) == "" {
			return fmt.Errorf("%s.repo: required", prefix)
		}
		if strings.TrimSpace(p.Branch) == "" {
			return fmt.Errorf("%s.branch: required", prefix)
		}
		switch p.Build.Where {
		case "ci", "packer":
			if strings.TrimSpace(p.Build.Artifact) == "" {
				return fmt.Errorf("%s.build.artifact: required when build.where is %q", prefix, p.Build.Where)
			}
		case "target":
		default:
			return fmt.Errorf("%s.build.where: invalid value %q (want ci|packer|target)", prefix, p.Build.Where)
		}
		switch p.Verify {
		case "pre-release-e2e", "canary-then-prod", "smoke":
		default:
			return fmt.Errorf("%s.verify: invalid value %q (want pre-release-e2e|canary-then-prod|smoke)", prefix, p.Verify)
		}
		if err := ValidateVersionCmd(p.Probe.VersionCmd); err != nil {
			return fmt.Errorf("%s.probe.versionCmd: %w", prefix, err)
		}
		projects[p.Name] = p
	}

	seenCells := make(map[CellKey]struct{}, len(inv.Deployments))
	for i, d := range inv.Deployments {
		prefix := fmt.Sprintf("deployments[%d]", i)
		if _, ok := projects[d.Project]; !ok {
			return fmt.Errorf("%s.project: unknown project %q", prefix, d.Project)
		}
		if _, ok := servers[d.Server]; !ok {
			return fmt.Errorf("%s.server: unknown server %q", prefix, d.Server)
		}
		if strings.TrimSpace(d.Dir) == "" {
			return fmt.Errorf("%s.dir: required", prefix)
		}
		if d.KeepReleases < 1 {
			return fmt.Errorf("%s.keepReleases: must be >= 1, got %d", prefix, d.KeepReleases)
		}
		if u := strings.TrimSpace(d.HealthURL); u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("%s.healthUrl: must start with http:// or https://", prefix)
		}
		key := CellKey{Project: d.Project, Server: d.Server}
		if _, dup := seenCells[key]; dup {
			return fmt.Errorf("%s: duplicate deployment cell %s", prefix, key)
		}
		seenCells[key] = struct{}{}
	}

	return nil
}

// ValidateVersionCmd 校验 probe.versionCmd 仅包含白名单只读版本查询命令。
// 命令会嵌入 Linux 子 shell / PowerShell 括号中执行，因此默认拒绝任何 shell
// 元字符、变量与命令替换、括号/花括号分组、通配符、引号与重定向。
func ValidateVersionCmd(cmd string) error {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsAny(trimmed, "\r\n\t\x00") {
		return fmt.Errorf("versionCmd contains control characters")
	}
	forbidden := ";&|`><$(){}[]*?'\"!~#%"
	if strings.ContainsAny(trimmed, forbidden) {
		return fmt.Errorf("versionCmd contains forbidden shell metacharacters")
	}
	tokens := strings.Fields(trimmed)
	if len(tokens) == 0 {
		return fmt.Errorf("versionCmd is empty")
	}

	switch tokens[0] {
	case "cat":
		return validateVersionCat(tokens[1:])
	case "head", "tail":
		return validateVersionHeadTail(tokens[0], tokens[1:])
	case "git":
		return validateVersionGit(tokens[1:])
	case "Get-Content", "Get-Item":
		return validateVersionWindowsFile(tokens[0], tokens[1:])
	default:
		if strings.HasPrefix(tokens[0], "./") {
			return validateVersionLocalBinary(tokens[0], tokens[1:])
		}
		return fmt.Errorf("versionCmd command %q is not in read-only allowlist", tokens[0])
	}
}

var (
	reVersionRelativePath = regexp.MustCompile(`^[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)
	reVersionLocalBinary  = regexp.MustCompile(`^\./[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*$`)
	reVersionNumber       = regexp.MustCompile(`^[0-9]{1,6}$`)
	reVersionPathSegment  = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

func isSafeVersionRelativePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || !reVersionRelativePath.MatchString(p) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

func validateVersionCat(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("versionCmd cat requires exactly one safe relative path")
	}
	if !isSafeVersionRelativePath(args[0]) {
		return fmt.Errorf("versionCmd cat path %q is not allowed", args[0])
	}
	return nil
}

func validateVersionHeadTail(cmd string, args []string) error {
	if len(args) != 3 || args[0] != "-n" || !reVersionNumber.MatchString(args[1]) || !isSafeVersionRelativePath(args[2]) {
		return fmt.Errorf("versionCmd %s supports only: %s -n <count> <safe-relative-path>", cmd, cmd)
	}
	return nil
}

func validateVersionGit(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("versionCmd git requires describe or rev-parse subcommand")
	}
	switch args[0] {
	case "describe":
		if len(args) < 2 {
			return fmt.Errorf("versionCmd git describe requires arguments")
		}
		for _, a := range args[1:] {
			if a == "--tags" || a == "--always" || a == "--long" || a == "--dirty" || a == "--abbrev" ||
				strings.HasPrefix(a, "--abbrev=") && reVersionNumber.MatchString(strings.TrimPrefix(a, "--abbrev=")) {
				continue
			}
			if a == "HEAD" {
				continue
			}
			return fmt.Errorf("versionCmd git describe argument %q is not allowed", a)
		}
		return nil
	case "rev-parse":
		if len(args) < 2 {
			return fmt.Errorf("versionCmd git rev-parse requires arguments")
		}
		for _, a := range args[1:] {
			switch a {
			case "--short", "--verify", "HEAD", "--abbrev-ref":
			default:
				if strings.HasPrefix(a, "--short=") && reVersionNumber.MatchString(strings.TrimPrefix(a, "--short=")) {
					continue
				}
				return fmt.Errorf("versionCmd git rev-parse argument %q is not allowed", a)
			}
		}
		return nil
	default:
		return fmt.Errorf("versionCmd git subcommand %q is not allowed", args[0])
	}
}

func validateVersionLocalBinary(bin string, args []string) error {
	if !reVersionLocalBinary.MatchString(bin) {
		return fmt.Errorf("versionCmd binary %q is not allowed", bin)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(bin, "./"), "/") {
		if seg == ".." || seg == "." {
			return fmt.Errorf("versionCmd binary %q contains traversal", bin)
		}
	}
	if len(args) == 0 {
		return fmt.Errorf("versionCmd %s requires --version or version argument", bin)
	}
	for _, a := range args {
		switch a {
		case "--version", "-v", "version", "--short":
		default:
			return fmt.Errorf("versionCmd %s argument %q is not allowed", bin, a)
		}
	}
	return nil
}

func validateVersionWindowsFile(cmd string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("versionCmd %s requires a safe file path", cmd)
	}
	pathArg := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.EqualFold(a, "-Path") || strings.EqualFold(a, "-LiteralPath") {
			if i+1 >= len(args) {
				return fmt.Errorf("versionCmd %s %s requires a path", cmd, a)
			}
			i++
			if pathArg != "" {
				return fmt.Errorf("versionCmd %s accepts only one path", cmd)
			}
			pathArg = args[i]
			continue
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("versionCmd %s argument %q is not allowed", cmd, a)
		}
		if pathArg != "" {
			return fmt.Errorf("versionCmd %s accepts only one path", cmd)
		}
		pathArg = a
	}
	if pathArg == "" || !isSafeWindowsVersionPath(pathArg) {
		return fmt.Errorf("versionCmd %s path %q is not allowed", cmd, pathArg)
	}
	return nil
}

func isSafeWindowsVersionPath(p string) bool {
	if p == "" || strings.Contains(p, ":") {
		if len(p) < 4 || !((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
			return false
		}
		rest := strings.ReplaceAll(p[3:], "\\", "/")
		if strings.Contains(rest, ":") {
			return false
		}
		segs := strings.Split(rest, "/")
		if len(segs) == 0 {
			return false
		}
		for _, seg := range segs {
			if seg == "" || seg == ".." || seg == "." || !reVersionPathSegment.MatchString(seg) {
				return false
			}
		}
		switch strings.ToLower(segs[0]) {
		case "logs", "srv", "portal", "apps", "deploy":
			return true
		default:
			return false
		}
	}
	return isSafeVersionRelativePath(p)
}

func isValidCredentialRef(ref string) bool {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(ref, "env:") && len(strings.TrimPrefix(ref, "env:")) > 0 {
		return true
	}
	if strings.HasPrefix(ref, "file:") && len(strings.TrimPrefix(ref, "file:")) > 0 {
		return true
	}
	return false
}

// EffectiveTags 返回部署格子的有效标签：若格子显式配置了 tags 则覆盖，否则继承服务器 tags。
func EffectiveTags(d Deployment, s Server) []string {
	if len(d.Tags) > 0 {
		return slices.Clone(d.Tags)
	}
	return slices.Clone(s.Tags)
}
