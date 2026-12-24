package auth

import (
	"context"
	"errors"
	"testing"
)

func TestConstantTimeMatch(t *testing.T) {
	if !ConstantTimeMatch("secret-token", "secret-token") {
		t.Error("expected matching tokens to return true")
	}
	if ConstantTimeMatch("secret-token", "secret-tokeN") {
		t.Error("expected mismatched tokens to return false")
	}
	if ConstantTimeMatch("", "") {
		t.Error("expected empty expected token to return false")
	}
	if ConstantTimeMatch("short", "much-longer-token") {
		t.Error("expected different length tokens to return false")
	}
}

func TestRequireAuthenticated(t *testing.T) {
	if _, err := RequireAuthenticated(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for empty ctx, got %v", err)
	}

	unauthCtx := WithPrincipal(context.Background(), Principal{
		Actor:         "viewer",
		SourceIP:      "10.0.0.1",
		Authenticated: false,
	})
	if _, err := RequireAuthenticated(unauthCtx); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unauthenticated principal, got %v", err)
	}

	authCtx := WithPrincipal(context.Background(), Principal{
		Actor:         "口令持有人",
		SourceIP:      "10.0.0.2",
		Authenticated: true,
	})
	p, err := RequireAuthenticated(authCtx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.DisplayActor() != "口令持有人 (10.0.0.2)" {
		t.Errorf("DisplayActor() = %q, want %q", p.DisplayActor(), "口令持有人 (10.0.0.2)")
	}
}
