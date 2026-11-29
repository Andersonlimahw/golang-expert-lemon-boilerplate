package domain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
)

func TestUserCreateNormalizesAndValidates(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	user, err := domain.Create("user-1", "  Ada@Example.COM ", "Ada Lovelace", now)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if user.Email != "ada@example.com" {
		t.Fatalf("email = %q", user.Email)
	}
	if user.Version != 1 || len(user.Events()) != 1 || user.Events()[0].Name != domain.EventUserRegistered {
		t.Fatalf("unexpected aggregate state: %+v", user)
	}

	invalid := []struct{ name, email, displayName string }{
		{"bad email", "not-an-email", "Ada"},
		{"short display name", "ada@example.com", "A"},
		{"long display name", "ada@example.com", string(make([]byte, 200))},
	}
	for _, testCase := range invalid {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := domain.Create("user-1", testCase.email, testCase.displayName, now); err == nil {
				t.Fatal("expected a validation error")
			}
		})
	}
}

func TestRefreshFamilyRotation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	family := domain.StartFamily("family-1", "user-1", "token-1", "hash-1", now.Add(time.Hour), now)

	if err := family.Rotate("hash-1", "hash-2", "token-2", now.Add(time.Hour), now); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if family.Version != 3 {
		t.Fatalf("version = %d, want 3", family.Version)
	}
	if !family.Tokens["hash-1"].Revoked || family.Tokens["hash-2"].Revoked {
		t.Fatal("token revocation state is wrong")
	}

	// Reusing the consumed token is detected as reuse.
	if err := family.Rotate("hash-1", "hash-3", "token-3", now.Add(time.Hour), now); !errors.Is(err, domain.ErrTokenRevoked) {
		t.Fatalf("reuse error = %v", err)
	}
}

func TestRefreshFamilyExpiryAndRevocation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	family := domain.StartFamily("family-1", "user-1", "token-1", "hash-1", now.Add(time.Minute), now)

	if err := family.Rotate("hash-1", "hash-2", "token-2", now.Add(time.Hour), now.Add(2*time.Minute)); !errors.Is(err, domain.ErrTokenExpired) {
		t.Fatalf("expired error = %v", err)
	}

	family.RevokeFamily("test", now)
	if !family.Revoked || family.Version != 2 {
		t.Fatalf("unexpected family state: %+v", family)
	}
	// Revocation is idempotent and raises no extra event.
	events := len(family.Events())
	family.RevokeFamily("test again", now)
	if len(family.Events()) != events {
		t.Fatal("second revocation raised an event")
	}
	if err := family.Rotate("hash-1", "hash-9", "token-9", now.Add(time.Hour), now); !errors.Is(err, domain.ErrFamilyRevoked) {
		t.Fatalf("revoked family error = %v", err)
	}
}
