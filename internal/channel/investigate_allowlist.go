package channel

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiq-mine/coordinator/internal/redact"
)

var (
	reUnitName    = regexp.MustCompile(`^[A-Za-z0-9_.@:-]{1,128}$`)
	reCountValue  = regexp.MustCompile(`^[+-]?[0-9]+[kKmMgG]?$`)
	reSafeOption  = regexp.MustCompile(`^[A-Za-z0-9_.:=,+%@/-]+$`)
	reWinSafeWord = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	reWinNumber   = regexp.MustCompile(`^[0-9]{1,5}$`)
	reWinAddress  = regexp.MustCompile(`^[0-9a-fA-F:.]+$`)
	reJournalPrio = regexp.MustCompile(`^[0-7]$`)
)

var linuxReadOnlyRoots = []string{
	"/var/log",
	"/srv",
	"/opt",
	"/var/lib",
	"/var/www",
	"/data",
}

var windowsReadOnlyTopDirs = map[string]bool{
	"logs":   true,
	"srv":    true,
	"portal": true,
	"apps":   true,
	"deploy": true,
}

// ValidateReadOnlyCommand 硬校验一条只读排查命令是否符合白名单。
// 采用“先按 argv 分词、再逐命令校验命令名/参数/只读路径”的默认拒绝策略，
// 不接受引号、变量展开、命令替换、通配符或任何 shell 元字符。
func ValidateReadOnlyCommand(cmd, osName string) error {
	args, err := parseReadOnlyArgv(cmd, osName)
	if err != nil {
		return err
	}
	if osName == "windows" {
		return validateWindowsReadOnly(args)
	}
	if osName == "" {
		osName = "linux"
	}
	if osName != "linux" {
		return fmt.Errorf("unsupported os %q for read-only command", osName)
	}
	return validateLinuxReadOnly(args)
}

func parseReadOnlyArgv(cmd, osName string) ([]string, error) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return nil, fmt.Errorf("empty command")
	}
	if strings.ContainsAny(trimmed, "\r\n\t\x00") {
		return nil, fmt.Errorf("command contains control characters")
	}
	// 全局禁止 shell 展开、引号、通配符、重定向、管道、命令替换与参数分组。
	forbidden := ";&|`><$(){}[]*?'\"!~#"
	if osName == "windows" {
		forbidden += "%@,"
	} else {
		forbidden += "\\"
	}
	if strings.ContainsAny(trimmed, forbidden) {
		return nil, fmt.Errorf("command contains forbidden shell metacharacters: %q", trimmed)
	}
	args := strings.Fields(trimmed)
	if len(args) == 0 {
		return nil, fmt.Errorf("empty command")
	}
	return args, nil
}

func validateLinuxReadOnly(args []string) error {
	cmd := args[0]
	rest := args[1:]
	switch cmd {
	case "systemctl":
		return validateSystemctlReadOnly(rest)
	case "journalctl":
		return validateJournalctlReadOnly(rest)
	case "tail", "head":
		return validateHeadTailReadOnly(cmd, rest)
	case "cat":
		return validateCatReadOnly(rest)
	case "ls", "df", "du":
		return validatePathCommandReadOnly(cmd, rest)
	case "readlink":
		return validateReadlinkReadOnly(rest)
	case "ps", "ss", "netstat":
		return validateProcessNetworkReadOnly(cmd, rest)
	case "uname":
		return validateUnameReadOnly(rest)
	case "uptime":
		return validateUptimeReadOnly(rest)
	case "free":
		return validateFreeReadOnly(rest)
	default:
		return fmt.Errorf("command %q not in linux read-only allowlist", cmd)
	}
}

func validateSystemctlReadOnly(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("systemctl requires status or is-active subcommand")
	}
	sub := ""
	units := 0
	for _, a := range args {
		if a == "--no-pager" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("systemctl flag %q is not allowed in read-only command", a)
		}
		if sub == "" {
			if a != "status" && a != "is-active" {
				return fmt.Errorf("systemctl subcommand %q is not read-only", a)
			}
			sub = a
			continue
		}
		if !reUnitName.MatchString(a) || strings.HasPrefix(a, "-") {
			return fmt.Errorf("invalid systemd unit name %q", a)
		}
		units++
	}
	if sub == "" || units == 0 {
		return fmt.Errorf("systemctl read-only command requires a unit")
	}
	return nil
}

func validateJournalctlReadOnly(args []string) error {
	hasLines := false
	valueFlags := map[string]bool{
		"-u": true, "--unit": true,
		"-p": true, "--priority": true,
		"-n": true, "--lines": true,
		"--since": true, "--until": true,
		"-t": true, "--identifier": true,
		"-o": true, "--output": true,
		"--cursor": true,
	}
	boolFlags := map[string]bool{
		"--no-pager": true, "--no-hostname": true, "--utc": true,
		"-e": true, "-x": true, "-q": true, "-r": true,
		"-b": true, "--boot": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		low := strings.ToLower(a)
		// 明确拒绝 journalctl 的破坏性/维护性动作与未知参数，而非仅黑名单。
		if strings.HasPrefix(low, "--vacuum") || low == "--rotate" || low == "--flush" ||
			low == "--sync" || strings.HasPrefix(low, "--relinquish") || low == "--setup-keys" ||
			low == "--update-catalog" {
			return fmt.Errorf("journalctl flag %q is destructive and forbidden", a)
		}
		if a == "-f" || a == "--follow" || strings.HasPrefix(low, "--follow=") {
			return fmt.Errorf("journalctl flag %q would follow logs indefinitely; use a bounded -n/--lines query", a)
		}
		if boolFlags[a] {
			continue
		}
		if name, val, ok := strings.Cut(a, "="); ok {
			if !valueFlags[name] || val == "" {
				return fmt.Errorf("journalctl flag %q is not allowed", a)
			}
			if err := validateJournalValue(name, val); err != nil {
				return err
			}
			if name == "-n" || name == "--lines" {
				hasLines = true
			}
			continue
		}
		if valueFlags[a] {
			if i+1 >= len(args) {
				return fmt.Errorf("journalctl flag %q requires a value", a)
			}
			i++
			if err := validateJournalValue(a, args[i]); err != nil {
				return err
			}
			if a == "-n" || a == "--lines" {
				hasLines = true
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("journalctl flag %q is not allowed in read-only command", a)
		}
		return fmt.Errorf("journalctl positional argument %q is not allowed", a)
	}
	if !hasLines {
		return fmt.Errorf("journalctl requires a bounded -n/--lines query to avoid full journal dump")
	}
	return nil
}

func validateJournalValue(flag, val string) error {
	if val == "" || strings.HasPrefix(val, "-") {
		return fmt.Errorf("journalctl flag %q has invalid value %q", flag, val)
	}
	switch flag {
	case "-u", "--unit":
		if !reUnitName.MatchString(val) {
			return fmt.Errorf("invalid journalctl unit %q", val)
		}
	case "-p", "--priority":
		if !reWinSafeWord.MatchString(val) && !reJournalPrio.MatchString(val) {
			return fmt.Errorf("invalid journalctl priority %q", val)
		}
	case "-n", "--lines":
		if !reCountValue.MatchString(val) {
			return fmt.Errorf("invalid journalctl line count %q", val)
		}
	case "-t", "--identifier":
		if !reWinSafeWord.MatchString(val) {
			return fmt.Errorf("invalid journalctl identifier %q", val)
		}
	case "-o", "--output":
		switch val {
		case "short", "short-iso", "short-precise", "short-monotonic", "short-unix", "verbose", "export", "json", "json-pretty", "json-sse", "cat":
		default:
			return fmt.Errorf("invalid journalctl output format %q", val)
		}
	}
	return nil
}

func validateHeadTailReadOnly(cmd string, args []string) error {
	expectValue := false
	paths := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if expectValue {
			if !reCountValue.MatchString(a) {
				return fmt.Errorf("%s count %q is invalid", cmd, a)
			}
			expectValue = false
			continue
		}
		switch a {
		case "-n", "--lines", "-c", "--bytes":
			expectValue = true
			continue
		case "-q", "-v", "--quiet", "--verbose":
			continue
		}
		if strings.HasPrefix(a, "--lines=") || strings.HasPrefix(a, "--bytes=") {
			if !reCountValue.MatchString(a[strings.IndexByte(a, '=')+1:]) {
				return fmt.Errorf("%s count in %q is invalid", cmd, a)
			}
			continue
		}
		if strings.HasPrefix(a, "-n") && len(a) > 2 {
			if !reCountValue.MatchString(a[2:]) {
				return fmt.Errorf("%s count in %q is invalid", cmd, a)
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("%s flag %q is not allowed in read-only command", cmd, a)
		}
		if !isAllowedLinuxReadOnlyPath(a) {
			return fmt.Errorf("%s path %q is outside allowed read-only roots", cmd, a)
		}
		paths++
	}
	if expectValue {
		return fmt.Errorf("%s flag requires a count value", cmd)
	}
	if paths == 0 {
		return fmt.Errorf("%s requires a path under allowed read-only roots", cmd)
	}
	return nil
}

func validateCatReadOnly(args []string) error {
	paths := 0
	for _, a := range args {
		if a == "--" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			switch a {
			case "-n", "-b", "-E", "-T", "-v", "-A", "-s", "-e", "-t", "-u":
				continue
			default:
				return fmt.Errorf("cat flag %q is not allowed in read-only command", a)
			}
		}
		if !isAllowedLinuxReadOnlyPath(a) {
			return fmt.Errorf("cat path %q is outside allowed read-only roots", a)
		}
		paths++
	}
	if paths == 0 {
		return fmt.Errorf("cat requires a path under allowed read-only roots")
	}
	return nil
}

func validatePathCommandReadOnly(cmd string, args []string) error {
	allowedFlags := map[string]map[string]bool{
		"ls": {
			"-l": true, "-a": true, "-A": true, "-h": true, "-t": true, "-r": true,
			"-R": true, "-d": true, "-1": true, "-F": true, "-n": true, "-i": true,
			"-s": true, "-u": true, "-S": true, "-X": true, "-p": true, "-C": true,
			"-o": true, "-g": true, "-q": true, "--color=never": true,
			// 明确不包含 -L/--dereference 与 -H/--dereference-command-line：
			// 禁止跟随目标机符号链接读取根目录外内容（df 的 -H 是 human-readable，不受影响）。
		},
		"df": {
			"-h": true, "-H": true, "-P": true, "-k": true, "-m": true, "-g": true,
			"-T": true, "-i": true, "-a": true, "-l": true, "--total": true,
		},
		"du": {
			"-h": true, "-s": true, "-a": true, "-b": true, "-k": true, "-m": true,
			"-g": true, "-c": true, "-x": true, "-P": true, "-d": true,
			// 明确不包含 -L/--dereference：禁止跟随符号链接/junction。
		},
	}
	flags := allowedFlags[cmd]
	expectDepth := false
	for _, a := range args {
		if expectDepth {
			if !reWinNumber.MatchString(a) {
				return fmt.Errorf("%s depth %q is invalid", cmd, a)
			}
			expectDepth = false
			continue
		}
		if strings.HasPrefix(a, "--max-depth=") && cmd == "du" {
			if !reWinNumber.MatchString(a[strings.IndexByte(a, '=')+1:]) {
				return fmt.Errorf("du depth in %q is invalid", a)
			}
			continue
		}
		if a == "-d" && cmd == "du" {
			expectDepth = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			if !flags[a] && !isShortFlagCluster(a, flags) {
				return fmt.Errorf("%s flag %q is not allowed in read-only command", cmd, a)
			}
			continue
		}
		if cmd == "df" && a == "/" {
			continue
		}
		if !isAllowedLinuxReadOnlyPath(a) {
			return fmt.Errorf("%s path %q is outside allowed read-only roots", cmd, a)
		}
	}
	if expectDepth {
		return fmt.Errorf("du flag -d requires a depth")
	}
	return nil
}

func validateReadlinkReadOnly(args []string) error {
	allowed := map[string]bool{
		"-f": true, "-e": true, "-m": true, "-n": true, "-q": true, "-s": true, "-v": true,
	}
	paths := 0
	for _, a := range args {
		if allowed[a] || isShortFlagCluster(a, allowed) {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("readlink flag %q is not allowed in read-only command", a)
		}
		if !isAllowedLinuxReadOnlyPath(a) {
			return fmt.Errorf("readlink path %q is outside allowed read-only roots", a)
		}
		paths++
	}
	if paths != 1 {
		return fmt.Errorf("readlink requires exactly one path under allowed read-only roots")
	}
	return nil
}

func validateProcessNetworkReadOnly(cmd string, args []string) error {
	switch cmd {
	case "ps":
		return validatePSReadOnly(args)
	case "ss":
		return validateSSReadOnly(args)
	case "netstat":
		return validateNetstatReadOnly(args)
	default:
		return fmt.Errorf("command %q not in process/network read-only allowlist", cmd)
	}
}

// shortOptionValue 解析只读命令的短选项簇，返回取值的选项及其值（若有）。
// 仅允许白名单中的短选项；遇到带值选项且后面没有字符时，从 next 取下一个参数。
func shortOptionValue(cmd, arg string, allowed map[byte]bool, valueOpts map[byte]bool, next string, hasNext bool) (consumedNext bool, value string, err error) {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || len(arg) < 2 {
		return false, "", fmt.Errorf("%s flag %q is not allowed in read-only command", cmd, arg)
	}
	for i := 1; i < len(arg); i++ {
		c := arg[i]
		if !allowed[c] {
			return false, "", fmt.Errorf("%s flag %q is not allowed in read-only command", cmd, arg)
		}
		if valueOpts[c] {
			if i+1 < len(arg) {
				// 值紧随选项字符，仅允许 -oVALUE 这类简单取值。
				return false, arg[i+1:], nil
			}
			if !hasNext {
				return false, "", fmt.Errorf("%s flag %q requires a value", cmd, arg)
			}
			return true, next, nil
		}
	}
	return false, "", nil
}

func validatePSReadOnly(args []string) error {
	// ps 的短选项按白名单逐个校验，禁止任何未知/写操作参数。
	allowed := make(map[byte]bool)
	for _, c := range []byte("aAcCefFgGjlmMnNoOpPrRsStTuvwWxXyL") {
		allowed[c] = true
	}
	valueOpts := map[byte]bool{
		'p': true, 'o': true, 'O': true, 'C': true, 'g': true, 'G': true,
		'U': true, 'u': true, 't': true, 'q': true, 'N': true,
	}
	longAllowed := map[string]bool{
		"--forest": true, "--no-headers": true, "--headers": true,
	}
	if len(args) == 0 {
		return fmt.Errorf("ps requires read-only selection flags")
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "" {
			return fmt.Errorf("ps empty argument is not allowed")
		}
		if strings.HasPrefix(a, "--") {
			name, val, hasEq := strings.Cut(a, "=")
			if longAllowed[name] && !hasEq {
				continue
			}
			switch name {
			case "--sort", "--format", "--cols":
				if !hasEq {
					if i+1 >= len(args) {
						return fmt.Errorf("ps flag %q requires a value", name)
					}
					i++
					val = args[i]
				}
				if !reSafeOption.MatchString(val) {
					return fmt.Errorf("ps flag %q has invalid value %q", name, val)
				}
			default:
				return fmt.Errorf("ps flag %q is not allowed in read-only command", a)
			}
			continue
		}
		if strings.HasPrefix(a, "-") {
			hasNext := i+1 < len(args)
			next := ""
			if hasNext {
				next = args[i+1]
			}
			consumed, val, err := shortOptionValue("ps", a, allowed, valueOpts, next, hasNext)
			if err != nil {
				return err
			}
			if consumed {
				i++
			}
			if val != "" && !reSafeOption.MatchString(val) {
				return fmt.Errorf("ps option value %q is invalid", val)
			}
			continue
		}
		// BSD 风格组合选项，例如 ps aux / ps axww；仅接受白名单字符。
		if len(a) > 16 {
			return fmt.Errorf("ps argument %q is not allowed", a)
		}
		for _, r := range a {
			if r > 127 || !allowed[byte(r)] {
				return fmt.Errorf("ps argument %q is not allowed", a)
			}
		}
	}
	return nil
}

func validateSSReadOnly(args []string) error {
	allowed := make(map[byte]bool)
	for _, c := range []byte("tuwxlarpnesmoi406HA") {
		allowed[c] = true
	}
	valueOpts := map[byte]bool{'A': true}
	longAllowed := map[string]bool{
		"--tcp": true, "--udp": true, "--raw": true, "--unix": true,
		"--packet": true, "--listening": true, "--all": true, "--numeric": true,
		"--processes": true, "--extended": true, "--options": true, "--summary": true,
		"--info": true, "--memory": true, "--ipv4": true, "--ipv6": true,
		"--no-header": true, "--no-headers": true, "--diag": true,
	}
	queryTables := map[string]bool{
		"all": true, "tcp": true, "udp": true, "raw": true, "unix": true,
		"packet": true, "netlink": true, "vsock": true, "dccp": true, "sctp": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "--") {
			name, val, hasEq := strings.Cut(a, "=")
			if name == "--kill" || strings.HasPrefix(name, "--kill") {
				return fmt.Errorf("ss flag %q is destructive and forbidden", a)
			}
			if name == "--query" || name == "--socket" {
				if !hasEq {
					if i+1 >= len(args) {
						return fmt.Errorf("ss flag %q requires a table", name)
					}
					i++
					val = args[i]
				}
				for _, table := range strings.Split(val, ",") {
					if !queryTables[strings.ToLower(table)] {
						return fmt.Errorf("ss query table %q is not allowed", table)
					}
				}
				continue
			}
			if longAllowed[name] && !hasEq {
				continue
			}
			return fmt.Errorf("ss flag %q is not allowed in read-only command", a)
		}
		if strings.HasPrefix(a, "-") {
			hasNext := i+1 < len(args)
			next := ""
			if hasNext {
				next = args[i+1]
			}
			consumed, val, err := shortOptionValue("ss", a, allowed, valueOpts, next, hasNext)
			if err != nil {
				return err
			}
			if consumed {
				i++
			}
			if val != "" {
				for _, table := range strings.Split(val, ",") {
					if !queryTables[strings.ToLower(table)] {
						return fmt.Errorf("ss query table %q is not allowed", table)
					}
				}
			}
			continue
		}
		// ss 过滤表达式（如 state established / dst 10.0.0.1）仅允许无 shell 元字符的安全词。
		if len(a) > 64 || !reSafeOption.MatchString(a) {
			return fmt.Errorf("ss filter argument %q is not allowed", a)
		}
	}
	return nil
}

func validateNetstatReadOnly(args []string) error {
	allowed := make(map[byte]bool)
	for _, c := range []byte("tulnpwaxrseioWFAZ46H") {
		allowed[c] = true
	}
	longAllowed := map[string]bool{
		"--tcp": true, "--udp": true, "--raw": true, "--unix": true,
		"--listening": true, "--all": true, "--numeric": true,
		"--numeric-hosts": true, "--numeric-ports": true, "--numeric-users": true,
		"--program": true, "--route": true, "--statistics": true,
		"--interfaces": true, "--extend": true, "--wide": true, "--timers": true,
		"--tree": true, "--groups": true,
	}
	for _, a := range args {
		if a == "" {
			return fmt.Errorf("netstat empty argument is not allowed")
		}
		if strings.HasPrefix(a, "--") {
			if longAllowed[a] {
				continue
			}
			return fmt.Errorf("netstat flag %q is not allowed in read-only command", a)
		}
		if strings.HasPrefix(a, "-") {
			if _, _, err := shortOptionValue("netstat", a, allowed, nil, "", false); err != nil {
				return err
			}
			continue
		}
		if len(a) > 64 || !reSafeOption.MatchString(a) {
			return fmt.Errorf("netstat argument %q is not allowed", a)
		}
	}
	return nil
}

func validateUnameReadOnly(args []string) error {
	for _, a := range args {
		if !regexp.MustCompile(`^-[asnrvmpio]+$`).MatchString(a) {
			return fmt.Errorf("uname flag %q is not allowed", a)
		}
	}
	return nil
}

func validateUptimeReadOnly(args []string) error {
	for _, a := range args {
		switch a {
		case "-p", "--pretty", "-s", "--since", "-h", "--help", "-V", "--version":
		default:
			return fmt.Errorf("uptime flag %q is not allowed", a)
		}
	}
	return nil
}

func validateFreeReadOnly(args []string) error {
	expectCount := false
	for _, a := range args {
		if expectCount {
			if !reWinNumber.MatchString(a) {
				return fmt.Errorf("free count %q is invalid", a)
			}
			n, _ := strconv.Atoi(a)
			if n < 1 || n > 100 {
				return fmt.Errorf("free count %q must be between 1 and 100", a)
			}
			expectCount = false
			continue
		}
		if a == "-s" || a == "--seconds" || strings.HasPrefix(a, "--seconds=") || (strings.HasPrefix(a, "-s") && len(a) > 2) {
			return fmt.Errorf("free flag %q would sample indefinitely; use a bounded -c/--count query", a)
		}
		switch a {
		case "-c", "--count":
			expectCount = true
		case "-b", "-k", "-m", "-g", "-h", "--human", "--si", "-t", "-l", "-v", "-w", "-L":
		default:
			return fmt.Errorf("free flag %q is not allowed", a)
		}
	}
	if expectCount {
		return fmt.Errorf("free count flag requires a numeric value")
	}
	return nil
}

func isShortFlagCluster(arg string, allowed map[string]bool) bool {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") || len(arg) <= 2 {
		return false
	}
	for _, r := range arg[1:] {
		if !allowed["-"+string(r)] {
			return false
		}
	}
	return true
}

// isAllowedLinuxReadOnlyPath 限定协调端只读排查的可读面为 linuxReadOnlyRoots 六个目录，
// 不因符号链接风险而自动放宽根目录；同时按文件名拒绝 .env、私钥与凭据文件。
//
// 残余风险：这里是协调端词法校验，不会 SSH/HTTP 到目标机解析符号链接。若部署目录内
// 已有指向根目录外（如 /etc）的符号链接，显式路径 `cat <link>/shadow` 仍可能在目标机
// 读到根目录外文件。因此已拒绝所有 -L/--dereference，并要求目标机部署目录与只读账号
// 权限受控；白名单内普通文件内容仍会进入排查报告与模型上下文（仅做密钥脱敏）。
func isAllowedLinuxReadOnlyPath(p string) bool {
	if p == "" || !strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	cleaned := path.Clean(p)
	if isDeniedReadOnlyPath(cleaned) {
		return false
	}
	for _, root := range linuxReadOnlyRoots {
		if cleaned == root || strings.HasPrefix(cleaned, root+"/") {
			return true
		}
	}
	return false
}

// isDeniedReadOnlyPath 拒绝 .env、私钥、凭据文件名及常见凭据目录段，Linux/Windows 共用。
func isDeniedReadOnlyPath(p string) bool {
	norm := strings.ReplaceAll(p, "\\", "/")
	norm = path.Clean(norm)
	segs := strings.Split(norm, "/")
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		lowSeg := strings.ToLower(seg)
		switch lowSeg {
		case ".ssh", ".aws", ".kube", ".gnupg", ".docker":
			return true
		}
	}
	base := strings.ToLower(segs[len(segs)-1])
	if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".env") || base == ".envrc" || strings.HasPrefix(base, ".envrc.") {
		return true
	}
	switch base {
	case "credentials", "credentials.json", "credentials.yml", "credentials.yaml",
		".netrc", ".npmrc", ".pypirc", ".git-credentials",
		"authorized_keys", "known_hosts":
		return true
	}
	for _, prefix := range []string{"secret", "token", "password", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx", ".jks", ".keystore", ".kdbx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

func validateWindowsReadOnly(args []string) error {
	cmd := args[0]
	rest := args[1:]
	switch strings.ToLower(cmd) {
	case "get-service":
		return validateWindowsServiceReadOnly(rest)
	case "get-process":
		return validateWindowsProcessReadOnly(rest)
	case "get-content":
		return validateWindowsGetContentReadOnly(rest)
	case "get-item", "get-childitem":
		return validateWindowsGetItemReadOnly(cmd, rest)
	case "get-nettcpconnection":
		return validateWindowsNetTCPReadOnly(rest)
	case "get-eventlog":
		return validateWindowsEventLogReadOnly(rest)
	case "get-winevent":
		return validateWindowsWinEventReadOnly(rest)
	default:
		return fmt.Errorf("command %q not in windows read-only allowlist", cmd)
	}
}

func validateWindowsServiceReadOnly(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			switch strings.ToLower(a) {
			case "-name", "-displayname", "-status":
				if i+1 >= len(args) || !reWinSafeWord.MatchString(args[i+1]) {
					return fmt.Errorf("Get-Service flag %q requires a safe value", a)
				}
				i++
			default:
				return fmt.Errorf("Get-Service flag %q is not allowed", a)
			}
			continue
		}
		if !reWinSafeWord.MatchString(a) {
			return fmt.Errorf("Get-Service argument %q is not allowed", a)
		}
	}
	return nil
}

func validateWindowsProcessReadOnly(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			switch strings.ToLower(a) {
			case "-name":
				if i+1 >= len(args) || !reWinSafeWord.MatchString(args[i+1]) {
					return fmt.Errorf("Get-Process flag %q requires a safe value", a)
				}
				i++
			case "-id":
				if i+1 >= len(args) || !reWinNumber.MatchString(args[i+1]) {
					return fmt.Errorf("Get-Process flag %q requires a numeric value", a)
				}
				i++
			default:
				return fmt.Errorf("Get-Process flag %q is not allowed", a)
			}
			continue
		}
		if !reWinSafeWord.MatchString(a) {
			return fmt.Errorf("Get-Process argument %q is not allowed", a)
		}
	}
	return nil
}

func validateWindowsGetContentReadOnly(args []string) error {
	paths := 0
	expectNumber := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if expectNumber {
			if !reWinNumber.MatchString(a) {
				return fmt.Errorf("Get-Content count %q is invalid", a)
			}
			expectNumber = false
			continue
		}
		if strings.HasPrefix(a, "-") {
			switch strings.ToLower(a) {
			case "-path", "-literalpath":
				if i+1 >= len(args) || !isAllowedWindowsReadOnlyPath(args[i+1]) {
					return fmt.Errorf("Get-Content path is outside allowed read-only roots")
				}
				i++
				paths++
			case "-tail", "-head", "-totalcount":
				expectNumber = true
			case "-raw":
			default:
				return fmt.Errorf("Get-Content flag %q is not allowed", a)
			}
			continue
		}
		if !isAllowedWindowsReadOnlyPath(a) {
			return fmt.Errorf("Get-Content path %q is outside allowed read-only roots", a)
		}
		paths++
	}
	if expectNumber {
		return fmt.Errorf("Get-Content count flag requires a numeric value")
	}
	if paths == 0 {
		return fmt.Errorf("Get-Content requires a path under allowed read-only roots")
	}
	return nil
}

func validateWindowsGetItemReadOnly(cmd string, args []string) error {
	paths := 0
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			switch strings.ToLower(a) {
			case "-path", "-literalpath":
				if i+1 >= len(args) || !isAllowedWindowsReadOnlyPath(args[i+1]) {
					return fmt.Errorf("%s path is outside allowed read-only roots", cmd)
				}
				i++
				paths++
			case "-force", "-recurse", "-name", "-directory", "-file", "-hidden":
			default:
				return fmt.Errorf("%s flag %q is not allowed", cmd, a)
			}
			continue
		}
		if !isAllowedWindowsReadOnlyPath(a) {
			return fmt.Errorf("%s path %q is outside allowed read-only roots", cmd, a)
		}
		paths++
	}
	if paths == 0 {
		return fmt.Errorf("%s requires a path under allowed read-only roots", cmd)
	}
	return nil
}

func validateWindowsNetTCPReadOnly(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return fmt.Errorf("Get-NetTCPConnection unexpected argument %q", a)
		}
		if i+1 >= len(args) {
			return fmt.Errorf("Get-NetTCPConnection flag %q requires a value", a)
		}
		val := args[i+1]
		i++
		switch strings.ToLower(a) {
		case "-localport", "-remoteport":
			if !reWinNumber.MatchString(val) {
				return fmt.Errorf("Get-NetTCPConnection flag %q requires a numeric port", a)
			}
			n, _ := strconv.Atoi(val)
			if n < 1 || n > 65535 {
				return fmt.Errorf("Get-NetTCPConnection port %q out of range", val)
			}
		case "-state":
			switch strings.ToLower(val) {
			case "listen", "established", "closed", "bound", "timewait", "deletewait":
			default:
				return fmt.Errorf("Get-NetTCPConnection state %q is invalid", val)
			}
		case "-localaddress", "-remoteaddress":
			if !reWinAddress.MatchString(val) {
				return fmt.Errorf("Get-NetTCPConnection address %q is invalid", val)
			}
		default:
			return fmt.Errorf("Get-NetTCPConnection flag %q is not allowed", a)
		}
	}
	return nil
}

func validateWindowsEventLogReadOnly(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return fmt.Errorf("Get-EventLog unexpected argument %q", a)
		}
		if i+1 >= len(args) {
			return fmt.Errorf("Get-EventLog flag %q requires a value", a)
		}
		val := args[i+1]
		i++
		switch strings.ToLower(a) {
		case "-logname", "-entrytype":
			if !reWinSafeWord.MatchString(val) {
				return fmt.Errorf("Get-EventLog flag %q has invalid value %q", a, val)
			}
		case "-newest":
			if !reWinNumber.MatchString(val) {
				return fmt.Errorf("Get-EventLog flag %q requires a numeric value", a)
			}
		default:
			return fmt.Errorf("Get-EventLog flag %q is not allowed", a)
		}
	}
	return nil
}

func validateWindowsWinEventReadOnly(args []string) error {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.EqualFold(a, "-oldest") {
			continue
		}
		if !strings.HasPrefix(a, "-") {
			return fmt.Errorf("Get-WinEvent unexpected argument %q", a)
		}
		if i+1 >= len(args) {
			return fmt.Errorf("Get-WinEvent flag %q requires a value", a)
		}
		val := args[i+1]
		i++
		switch strings.ToLower(a) {
		case "-logname", "-providername":
			if !reWinSafeWord.MatchString(val) {
				return fmt.Errorf("Get-WinEvent flag %q has invalid value %q", a, val)
			}
		case "-maxevents":
			if !reWinNumber.MatchString(val) {
				return fmt.Errorf("Get-WinEvent flag %q requires a numeric value", a)
			}
		default:
			return fmt.Errorf("Get-WinEvent flag %q is not allowed", a)
		}
	}
	return nil
}

// isAllowedWindowsReadOnlyPath 限定可读面为 windowsReadOnlyTopDirs 顶层目录，并拒绝
// .env、私钥、凭据文件名；与 Linux 一样，词法校验无法阻止目标机已有 junction/符号链接
// 指向根外，残余风险见 isAllowedLinuxReadOnlyPath 注释，不通过放宽根目录规避。
func isAllowedWindowsReadOnlyPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "*?") {
		return false
	}
	if isDeniedReadOnlyPath(p) {
		return false
	}
	norm := strings.ReplaceAll(p, "/", "\\")
	if len(norm) < 4 {
		return false
	}
	drive := norm[0]
	if !((drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')) || norm[1] != ':' || norm[2] != '\\' {
		return false
	}
	rest := norm[3:]
	if strings.Contains(rest, ":") {
		return false
	}
	segs := strings.Split(rest, "\\")
	for _, seg := range segs {
		if seg == ".." || seg == "." {
			return false
		}
	}
	if len(segs) == 0 || segs[0] == "" {
		return false
	}
	return windowsReadOnlyTopDirs[strings.ToLower(segs[0])]
}

// AllowlistInvestigator 通过协调端硬校验的只读命令白名单进行现场排查。
type AllowlistInvestigator struct {
	ch       Channel
	osName   string
	scrubber *redact.Scrubber
	commands []string
}

// NewAllowlistInvestigator 创建一个只读白名单排查器。
func NewAllowlistInvestigator(ch Channel, osName string, scrubber *redact.Scrubber, commands []string) *AllowlistInvestigator {
	if scrubber == nil {
		scrubber = redact.NewScrubber()
	}
	if len(commands) == 0 {
		if osName == "windows" {
			// 默认命令必须通过自身白名单（不含管道）
			commands = []string{"Get-Service", "Get-NetTCPConnection"}
		} else {
			commands = []string{"uptime", "free -m", "df -h", "ss -tulpn"}
		}
	}
	return &AllowlistInvestigator{
		ch:       ch,
		osName:   osName,
		scrubber: scrubber,
		commands: commands,
	}
}

func (a *AllowlistInvestigator) Investigate(ctx context.Context, question string) (Report, error) {
	report := Report{
		Mode:    "allowlist",
		Summary: fmt.Sprintf("read-only allowlist investigation for: %s", a.scrubber.Scrub(question)),
	}
	for _, cmd := range a.commands {
		if err := ValidateReadOnlyCommand(cmd, a.osName); err != nil {
			report.Evidence = append(report.Evidence, fmt.Sprintf("[BLOCKED] %s: %v", cmd, err))
			continue
		}
		res, err := a.ch.Exec(ctx, cmd, 15*time.Second)
		if err != nil {
			report.Evidence = append(report.Evidence, fmt.Sprintf("[ERR] %s: %s", cmd, a.scrubber.Scrub(err.Error())))
			continue
		}
		out := redact.TailLines(a.scrubber.Scrub(res.Output), 40, 4096)
		report.Evidence = append(report.Evidence, fmt.Sprintf("$ %s (rc=%d)\n%s", cmd, res.ExitCode, out))
	}
	return report, nil
}
