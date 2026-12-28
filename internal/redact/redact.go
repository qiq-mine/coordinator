package redact

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const placeholder = "[REDACTED]"
const minSecretLen = 6

var (
	reBearer = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{6,}`)
	reGitLab = regexp.MustCompile(`glpat-[A-Za-z0-9_-]{6,}`)
	reSK     = regexp.MustCompile(`sk-[A-Za-z0-9_-]{8,}`)
	rePEM    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
)

// Scrubber 是并发安全的全局脱敏器，先替换注册的密钥原值，再应用常见凭据正则。
type Scrubber struct {
	mu      sync.RWMutex
	secrets []string
	seen    map[string]struct{}
}

// NewScrubber 创建一个新的 Scrubber。
func NewScrubber() *Scrubber {
	return &Scrubber{
		seen: make(map[string]struct{}),
	}
}

// Register 注册一个需要脱敏的敏感字符串。空值或短于 6 字节的值会被忽略，避免误伤正常文本。
func (s *Scrubber) Register(secret string) {
	if s == nil {
		return
	}
	secret = strings.TrimSpace(secret)
	if len(secret) < minSecretLen {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[secret]; ok {
		return
	}
	s.seen[secret] = struct{}{}
	s.secrets = append(s.secrets, secret)
	// 长串优先替换，避免短串提前破坏长串匹配。
	sort.Slice(s.secrets, func(i, j int) bool {
		return len(s.secrets[i]) > len(s.secrets[j])
	})
}

// Scrub 对输入文本进行脱敏。
func (s *Scrubber) Scrub(input string) string {
	if input == "" {
		return ""
	}
	out := input
	if s != nil {
		s.mu.RLock()
		secrets := make([]string, len(s.secrets))
		copy(secrets, s.secrets)
		s.mu.RUnlock()
		for _, sec := range secrets {
			out = strings.ReplaceAll(out, sec, placeholder)
			// 兼容直接对已序列化 JSON 文本调用 Scrub 的场景：密钥中的引号/反斜杠/换行/HTML 字符
			// 在 JSON 字符串里会变成转义形态，必须同样匹配替换。
			if escaped, err := json.Marshal(sec); err == nil {
				variant := string(escaped[1 : len(escaped)-1])
				if variant != sec {
					out = strings.ReplaceAll(out, variant, placeholder)
				}
			}
		}
	}
	out = rePEM.ReplaceAllString(out, placeholder)
	out = reBearer.ReplaceAllString(out, "${1}"+placeholder)
	out = reGitLab.ReplaceAllString(out, placeholder)
	out = reSK.ReplaceAllString(out, placeholder)
	return out
}

// TailLines 返回文本末尾最多 maxLines 行且总字节数不超过 maxBytes 的内容。
func TailLines(input string, maxLines, maxBytes int) string {
	if input == "" {
		return ""
	}
	out := input
	if maxLines > 0 {
		lines := strings.Split(out, "\n")
		if len(lines) > maxLines {
			lines = lines[len(lines)-maxLines:]
		}
		out = strings.Join(lines, "\n")
	}
	if maxBytes > 0 && len(out) > maxBytes {
		out = out[len(out)-maxBytes:]
	}
	return out
}
