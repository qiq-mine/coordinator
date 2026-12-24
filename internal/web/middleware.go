package web

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qiq-mine/coordinator/internal/auth"
)

const (
	maxAuthFailures   = 5
	authLockoutWindow = 2 * time.Minute
)

type failEntry struct {
	count   int
	resetAt time.Time
}

// TokenGuard 实现写接口口令恒定时间校验、拒绝 URL query 口令与单 IP 失败限流。
type TokenGuard struct {
	expected string
	mu       sync.Mutex
	failures map[string]failEntry
}

// NewTokenGuard 创建写鉴权中间件。
func NewTokenGuard(expectedToken string) *TokenGuard {
	return &TokenGuard{
		expected: expectedToken,
		failures: make(map[string]failEntry),
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func extractHeaderToken(r *http.Request) string {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(authz), "bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Coordinator-Token")); tok != "" {
		return tok
	}
	return ""
}

// RequireToken 强制写接口从请求头携带有效口令（绝不接受 URL query 参数）。
func (g *TokenGuard) RequireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if g.isLocked(ip) {
			http.Error(w, `{"error":"too many failed auth attempts"}`, http.StatusTooManyRequests)
			return
		}

		// 明确拒绝 URL query 中传递口令
		q := r.URL.Query()
		if q.Has("token") || q.Has("access_token") || q.Has("operator_token") {
			g.recordFailure(ip)
			http.Error(w, `{"error":"token in URL query is forbidden"}`, http.StatusUnauthorized)
			return
		}

		provided := extractHeaderToken(r)
		if provided == "" || !auth.ConstantTimeMatch(provided, g.expected) {
			g.recordFailure(ip)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		g.clearFailure(ip)
		ctx := auth.WithPrincipal(r.Context(), auth.Principal{
			Actor:         "口令持有人",
			SourceIP:      ip,
			Authenticated: true,
		})
		next(w, r.WithContext(ctx))
	}
}

func (g *TokenGuard) isLocked(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	e, ok := g.failures[ip]
	if !ok {
		return false
	}
	if time.Now().After(e.resetAt) {
		delete(g.failures, ip)
		return false
	}
	return e.count >= maxAuthFailures
}

func (g *TokenGuard) recordFailure(ip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	e, ok := g.failures[ip]
	if !ok || now.After(e.resetAt) {
		g.failures[ip] = failEntry{count: 1, resetAt: now.Add(authLockoutWindow)}
		return
	}
	e.count++
	e.resetAt = now.Add(authLockoutWindow)
	g.failures[ip] = e
}

func (g *TokenGuard) clearFailure(ip string) {
	g.mu.Lock()
	delete(g.failures, ip)
	g.mu.Unlock()
}
