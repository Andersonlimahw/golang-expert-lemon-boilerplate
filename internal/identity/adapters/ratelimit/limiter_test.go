package ratelimit

import (
	"context"
	"testing"
)

func TestInMemoryQuotas(t *testing.T) {
	limiter := New(nil, 2, 1)
	ctx := context.Background()

	first := limiter.AllowIP(ctx, "10.0.0.1")
	second := limiter.AllowIP(ctx, "10.0.0.1")
	if !first || !second {
		t.Fatal("first two IP requests must pass")
	}
	if limiter.AllowIP(ctx, "10.0.0.1") {
		t.Fatal("third IP request must be blocked")
	}
	if !limiter.AllowIP(ctx, "10.0.0.2") {
		t.Fatal("a different IP has its own quota")
	}
	if !limiter.AllowIP(ctx, "  ") {
		t.Fatal("blank IP maps to the anonymous bucket and must pass once")
	}
	if !limiter.AllowIP(ctx, "") {
		t.Fatal("anonymous bucket must share the quota")
	}
	if limiter.AllowIP(ctx, "anonymous") {
		t.Fatal("anonymous bucket must be blocked after its quota")
	}

	if !limiter.AllowAccount(ctx, "User@Example.com") {
		t.Fatal("first account request must pass")
	}
	if limiter.AllowAccount(ctx, " user@example.com ") {
		t.Fatal("account key must be normalized before hashing")
	}
	if !limiter.AllowAccount(ctx, "other@example.com") {
		t.Fatal("a different account has its own quota")
	}
	if !limiter.AllowAccount(ctx, "") {
		t.Fatal("blank accounts are not rate limited")
	}
}
