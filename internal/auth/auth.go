package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
)

// ErrUnauthorized 表示调用方未通过写操作口令校验。
var ErrUnauthorized = errors.New("unauthorized: operator authentication required")

type contextKey struct{}

// Principal 描述一次请求的已认证操作者信息。
type Principal struct {
	Actor         string
	SourceIP      string
	Authenticated bool
}

// DisplayActor 返回用于持久化记录的展示名，例如「口令持有人 (10.0.0.2)」。
func (p Principal) DisplayActor() string {
	actor := p.Actor
	if actor == "" {
		actor = "口令持有人"
	}
	if p.SourceIP != "" {
		return fmt.Sprintf("%s (%s)", actor, p.SourceIP)
	}
	return actor
}

// WithPrincipal 将 Principal 注入 context。
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, p)
}

// FromContext 从 context 中读取 Principal。
func FromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(contextKey{}).(Principal)
	return p, ok
}

// RequireAuthenticated 校验 context 中存在已认证的 Principal。
func RequireAuthenticated(ctx context.Context) (Principal, error) {
	p, ok := FromContext(ctx)
	if !ok || !p.Authenticated {
		return Principal{}, ErrUnauthorized
	}
	return p, nil
}

// ConstantTimeMatch 使用恒定时间比较校验口令。expected 为空时始终返回 false。
func ConstantTimeMatch(provided, expected string) bool {
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}
