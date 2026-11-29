package application_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/testsupport"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
)

type fixture struct {
	service  *application.Service
	users    *testsupport.MemoryUsers
	families *testsupport.MemoryFamilies
	limiter  *testsupport.Limiter
	now      time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	users := testsupport.NewMemoryUsers()
	families := testsupport.NewMemoryFamilies()
	limiter := testsupport.NewLimiter(20, 15)
	counter := 0
	fx := &fixture{users: users, families: families, limiter: limiter, now: time.Unix(1_700_000_000, 0).UTC()}
	fx.service = application.NewService(application.Options{
		Users:           users,
		Families:        families,
		Hasher:          testsupport.Hasher{},
		Issuer:          testsupport.Issuer{},
		Limiter:         limiter,
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 7 * 24 * time.Hour,
		DummyHash:       "hash:dummy",
		Now:             func() time.Time { return fx.now },
		NewID: func() string {
			counter++
			return "id-" + string(rune('a'+counter))
		},
		NewToken: func() string {
			counter++
			return "token-" + string(rune('a'+counter))
		},
	})
	return fx
}

// advance moves the fixture clock forward.
func (f *fixture) advance(duration time.Duration) { f.now = f.now.Add(duration) }

func TestRegisterAndLogin(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)

	user, err := fx.service.Register(ctx, "127.0.0.1", " User@Example.com ", "password123", "Ada Lovelace")
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if user.Email != "user@example.com" || user.DisplayName != "Ada Lovelace" {
		t.Fatalf("unexpected user: %+v", user)
	}
	if len(user.Roles) != 1 || user.Roles[0] != domain.RoleUser {
		t.Fatalf("unexpected roles: %v", user.Roles)
	}

	tokens, err := fx.service.Login(ctx, "127.0.0.1", "USER@example.com", "password123")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if tokens.TokenType != "Bearer" || tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Fatalf("unexpected tokens: %+v", tokens)
	}

	_, err = fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada")
	var classified *apperr.Error
	if !errors.As(err, &classified) || classified.Kind != apperr.KindConflict {
		t.Fatalf("duplicate email error = %v, want conflict", err)
	}
}

func TestLoginRejectsBadCredentialsWithoutLeakingAccount(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}

	cases := []struct{ name, email, password string }{
		{"unknown email", "missing@example.com", "password123"},
		{"wrong password", "user@example.com", "wrongpassword"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := fx.service.Login(ctx, "127.0.0.1", testCase.email, testCase.password)
			var classified *apperr.Error
			if !errors.As(err, &classified) || classified.Kind != apperr.KindUnauthorized {
				t.Fatalf("error = %v, want unauthorized", err)
			}
			if strings.Contains(classified.Detail, "missing@example.com") {
				t.Fatalf("detail leaks the account: %q", classified.Detail)
			}
		})
	}
}

func TestRefreshRotationRevokesFamilyOnReuse(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}
	first, err := fx.service.Login(ctx, "127.0.0.1", "user@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	second, err := fx.service.Refresh(ctx, "127.0.0.1", first.RefreshToken)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if second.RefreshToken == first.RefreshToken {
		t.Fatal("refresh token was not rotated")
	}

	// Replaying the consumed token must fail and revoke the family.
	if _, err := fx.service.Refresh(ctx, "127.0.0.1", first.RefreshToken); err == nil {
		t.Fatal("reused refresh token was accepted")
	}
	if _, err := fx.service.Refresh(ctx, "127.0.0.1", second.RefreshToken); err == nil {
		t.Fatal("rotated token stayed valid after family revocation")
	}

	family, err := fx.families.FindByTokenHash(ctx, application.HashToken(second.RefreshToken))
	if err != nil {
		t.Fatal(err)
	}
	if !family.Revoked {
		t.Fatal("family was not revoked")
	}
}

func TestRefreshRejectsExpiredToken(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}
	tokens, err := fx.service.Login(ctx, "127.0.0.1", "user@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}

	fx.advance(8 * 24 * time.Hour)
	_, err = fx.service.Refresh(ctx, "127.0.0.1", tokens.RefreshToken)
	var classified *apperr.Error
	if !errors.As(err, &classified) || classified.Kind != apperr.KindUnauthorized {
		t.Fatalf("error = %v, want unauthorized", err)
	}
	// As in the reference, expiry revokes only that token, not the family.
	family, err := fx.families.FindByTokenHash(ctx, application.HashToken(tokens.RefreshToken))
	if err != nil {
		t.Fatal(err)
	}
	if family.Revoked || !family.Tokens[application.HashToken(tokens.RefreshToken)].Revoked {
		t.Fatalf("family revoked = %t, token revoked = %t; want false, true",
			family.Revoked, family.Tokens[application.HashToken(tokens.RefreshToken)].Revoked)
	}
}

func TestRegisterRejectsDuplicateBeforeHashing(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}
	_, err := fx.service.Register(ctx, "127.0.0.1", " USER@example.com ", "password123", "Ada")
	var classified *apperr.Error
	if !errors.As(err, &classified) || classified.Kind != apperr.KindConflict {
		t.Fatalf("error = %v, want conflict", err)
	}
	if classified.Detail != "User with email user@example.com is already registered" {
		t.Fatalf("detail = %q", classified.Detail)
	}
}

func TestLogoutIsIdempotent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}
	tokens, err := fx.service.Login(ctx, "127.0.0.1", "user@example.com", "password123")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.service.Logout(ctx, tokens.RefreshToken); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if err := fx.service.Logout(ctx, tokens.RefreshToken); err != nil {
		t.Fatalf("repeat logout: %v", err)
	}
	if err := fx.service.Logout(ctx, ""); err != nil {
		t.Fatalf("empty logout: %v", err)
	}
	if _, err := fx.service.Refresh(ctx, "127.0.0.1", tokens.RefreshToken); err == nil {
		t.Fatal("logged-out token was accepted")
	}
}

func TestLoginRateLimits(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	if _, err := fx.service.Register(ctx, "127.0.0.1", "user@example.com", "password123", "Ada"); err != nil {
		t.Fatal(err)
	}

	// The IP quota is shared by every auth call on the same address.
	var lastErr error
	for attempt := 0; attempt < 21; attempt++ {
		_, lastErr = fx.service.Login(ctx, "10.0.0.1", "user@example.com", "password123")
	}
	var classified *apperr.Error
	if !errors.As(lastErr, &classified) || classified.Kind != apperr.KindRateLimit {
		t.Fatalf("error = %v, want rate limit", lastErr)
	}
	if classified.RetryAfterSecs != 60 {
		t.Fatalf("retry after = %d, want 60", classified.RetryAfterSecs)
	}
}
