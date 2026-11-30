// Package testsupport provides in-memory ports for identity tests.
package testsupport

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
)

// MemoryUsers is an in-memory UserRepository.
type MemoryUsers struct {
	mu        sync.Mutex
	byEmail   map[string]*domain.User
	passwords map[string]string
}

// NewMemoryUsers builds an empty repository.
func NewMemoryUsers() *MemoryUsers {
	return &MemoryUsers{byEmail: map[string]*domain.User{}, passwords: map[string]string{}}
}

// ExistsByEmail reports whether the email is stored.
func (m *MemoryUsers) ExistsByEmail(_ context.Context, normalizedEmail string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, exists := m.byEmail[normalizedEmail]
	return exists, nil
}

// Create stores the user unless the email is taken.
func (m *MemoryUsers) Create(_ context.Context, user *domain.User, passwordHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.byEmail[user.Email]; exists {
		return application.ErrEmailTaken
	}
	copied := *user
	m.byEmail[user.Email] = &copied
	m.passwords[user.ID] = passwordHash
	return nil
}

// FindByEmail returns the stored user and hash.
func (m *MemoryUsers) FindByEmail(_ context.Context, email string) (*domain.User, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.byEmail[email]
	if !ok {
		return nil, "", application.ErrUserNotFound
	}
	copied := *user
	return &copied, m.passwords[user.ID], nil
}

// FindByID returns the stored user.
func (m *MemoryUsers) FindByID(_ context.Context, userID string) (*domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, user := range m.byEmail {
		if user.ID == userID {
			copied := *user
			return &copied, nil
		}
	}
	return nil, application.ErrUserNotFound
}

func (m *MemoryUsers) Anonymize(_ context.Context, userID, _ string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for email, user := range m.byEmail {
		if user.ID != userID {
			continue
		}
		delete(m.byEmail, email)
		user.Email = "redacted-" + userID + "@deleted.lgpd"
		user.DisplayName = "[REDACTED]"
		user.Enabled = false
		user.UpdatedAt = now.UTC()
		m.byEmail[user.Email] = user
		delete(m.passwords, userID)
		return nil
	}
	return application.ErrUserNotFound
}

// MemoryFamilies is an in-memory FamilyRepository with the same rotation
// semantics as the durable adapter.
type MemoryFamilies struct {
	mu       sync.Mutex
	families map[string]*domain.Family
	byToken  map[string]string
}

// NewMemoryFamilies builds an empty repository.
func NewMemoryFamilies() *MemoryFamilies {
	return &MemoryFamilies{families: map[string]*domain.Family{}, byToken: map[string]string{}}
}

// Create stores a family.
func (m *MemoryFamilies) Create(_ context.Context, family *domain.Family) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.families[family.ID] = family
	for hash := range family.Tokens {
		m.byToken[hash] = family.ID
	}
	return nil
}

// FindByTokenHash returns the family owning the token.
func (m *MemoryFamilies) FindByTokenHash(_ context.Context, tokenHash string) (*domain.Family, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	familyID, ok := m.byToken[tokenHash]
	if !ok {
		return nil, application.ErrTokenNotFound
	}
	return m.families[familyID], nil
}

// Rotate applies the domain rotation atomically.
func (m *MemoryFamilies) Rotate(_ context.Context, oldHash, newHash, newTokenID string, newExpiresAt, now time.Time) (*domain.Family, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	familyID, ok := m.byToken[oldHash]
	if !ok {
		return nil, application.ErrTokenNotFound
	}
	family := m.families[familyID]
	err := family.Rotate(oldHash, newHash, newTokenID, newExpiresAt, now)
	switch {
	case err == nil:
		m.byToken[newHash] = familyID
		return family, nil
	case errors.Is(err, domain.ErrTokenRevoked), errors.Is(err, domain.ErrConcurrentRotate):
		family.RevokeFamily("Refresh token reuse detected", now)
	case errors.Is(err, domain.ErrTokenExpired):
		_ = family.RevokeToken(oldHash, "Refresh token expired", now)
	}
	return nil, err
}

// RevokeByTokenHash revokes the owning family. Unknown tokens are a no-op.
func (m *MemoryFamilies) RevokeByTokenHash(_ context.Context, tokenHash, reason string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	familyID, ok := m.byToken[tokenHash]
	if !ok {
		return nil
	}
	m.families[familyID].RevokeFamily(reason, now)
	return nil
}

// Hasher is a deterministic PasswordHasher for tests.
type Hasher struct{}

// Hash prefixes the password.
func (Hasher) Hash(password string) (string, error) { return "hash:" + password, nil }

// Compare checks the prefix.
func (Hasher) Compare(hash, password string) bool { return hash == "hash:"+password }

// Issuer is a deterministic TokenIssuer for tests.
type Issuer struct{ ExpiresIn int64 }

// IssueAccessToken encodes the subject and roles in the token.
func (i Issuer) IssueAccessToken(userID string, roles []string) (string, int64, error) {
	expiresIn := i.ExpiresIn
	if expiresIn == 0 {
		expiresIn = 900
	}
	return "access:" + userID + ":" + strings.Join(roles, ","), expiresIn, nil
}

// Limiter is a deterministic RateLimiter for tests.
type Limiter struct {
	mu        sync.Mutex
	ipLimit   int
	acctLimit int
	ips       map[string]int
	accounts  map[string]int
}

// NewLimiter builds a limiter with the given quotas.
func NewLimiter(ipLimit, accountLimit int) *Limiter {
	return &Limiter{ipLimit: ipLimit, acctLimit: accountLimit, ips: map[string]int{}, accounts: map[string]int{}}
}

// AllowIP consumes the IP quota.
func (l *Limiter) AllowIP(_ context.Context, clientIP string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ips[clientIP]++
	return l.ips[clientIP] <= l.ipLimit
}

// AllowAccount consumes the account quota.
func (l *Limiter) AllowAccount(_ context.Context, email string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.accounts[email]++
	return l.accounts[email] <= l.acctLimit
}

func (l *Limiter) ForgetAccount(_ context.Context, _ string) {}
