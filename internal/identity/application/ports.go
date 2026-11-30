// Package application orchestrates the identity use cases through
// consumer-owned ports. Adapters are injected by the composition root.
package application

import (
	"context"
	"errors"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
)

// Repository sentinels. Adapters translate driver errors into them.
var (
	ErrUserNotFound  = errors.New("user not found")
	ErrEmailTaken    = errors.New("email already registered")
	ErrTokenNotFound = errors.New("refresh token not found")
)

// UserRepository stores the user projection and its credentials.
type UserRepository interface {
	// Create persists the user and password hash in one transaction.
	Create(ctx context.Context, user *domain.User, passwordHash string) error
	// ExistsByEmail reports whether a normalized email is registered.
	ExistsByEmail(ctx context.Context, normalizedEmail string) (bool, error)
	// FindByEmail returns the user and password hash, or ErrUserNotFound.
	FindByEmail(ctx context.Context, normalizedEmail string) (*domain.User, string, error)
	// FindByID returns the user, or ErrUserNotFound.
	FindByID(ctx context.Context, id string) (*domain.User, error)
	// Anonymize erases personal data in one transaction and is idempotent.
	Anonymize(ctx context.Context, id, requestedBy string, now time.Time) error
}

// FamilyRepository stores refresh families with durable reuse detection.
type FamilyRepository interface {
	Create(ctx context.Context, family *domain.Family) error
	// FindByTokenHash loads the family owning the token hash.
	FindByTokenHash(ctx context.Context, tokenHash string) (*domain.Family, error)
	// Rotate atomically consumes oldHash and issues the new token. Concurrent
	// callers serialize on the family; exactly one wins. Reusing a consumed
	// token (including losing a concurrent rotation) revokes the whole family
	// and an expired token is revoked; both are committed before the domain
	// error (domain.ErrTokenRevoked, ErrConcurrentRotate, ErrTokenExpired,
	// ErrFamilyRevoked) or ErrTokenNotFound is returned.
	Rotate(ctx context.Context, oldHash, newHash, newTokenID string, newExpiresAt, now time.Time) (*domain.Family, error)
	// RevokeByTokenHash revokes the family owning the hash. Missing tokens are
	// a no-op so logout stays idempotent.
	RevokeByTokenHash(ctx context.Context, tokenHash, reason string, now time.Time) error
}

// PasswordHasher keeps the hashing algorithm in an outer adapter.
type PasswordHasher interface {
	Hash(password string) (string, error)
	Compare(hash, password string) bool
}

// TokenIssuer signs access tokens.
type TokenIssuer interface {
	IssueAccessToken(userID string, roles []string) (token string, expiresIn int64, err error)
}

// RateLimiter applies the auth quotas. Implementations must be atomic.
type RateLimiter interface {
	AllowIP(ctx context.Context, clientIP string) bool
	AllowAccount(ctx context.Context, email string) bool
	ForgetAccount(ctx context.Context, email string)
}

// UserErasureEffects evicts user-scoped caches and quotas after the durable
// erasure transaction commits. Implementations must be safe to retry.
type UserErasureEffects interface {
	AfterUserErasure(ctx context.Context, userID string) error
}

// Tokens is the login/refresh response body.
type Tokens struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int64  `json:"expiresIn"`
}

// Service holds the identity use cases.
type Service struct {
	users           UserRepository
	families        FamilyRepository
	hasher          PasswordHasher
	issuer          TokenIssuer
	limiter         RateLimiter
	erasureEffects  UserErasureEffects
	accessTokenTTL  time.Duration
	refreshTokenTTL time.Duration
	dummyHash       string
	now             func() time.Time
	newID           func() string
	newToken        func() string
}

// Options configures the service.
type Options struct {
	Users           UserRepository
	Families        FamilyRepository
	Hasher          PasswordHasher
	Issuer          TokenIssuer
	Limiter         RateLimiter
	ErasureEffects  UserErasureEffects
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	// DummyHash is a valid hash of a random secret. Login verifies it when the
	// email is unknown so response time does not reveal account existence.
	DummyHash string
	Now       func() time.Time
	NewID     func() string
	NewToken  func() string
}

// NewService wires the use cases. Missing dependencies are a programming
// error and panic at startup, never at request time.
func NewService(options Options) *Service {
	if options.Users == nil || options.Families == nil || options.Hasher == nil ||
		options.Issuer == nil || options.Limiter == nil {
		panic("identity: all ports are required")
	}
	if options.AccessTokenTTL <= 0 || options.RefreshTokenTTL <= 0 {
		panic("identity: token TTLs must be positive")
	}
	service := &Service{
		users:           options.Users,
		families:        options.Families,
		hasher:          options.Hasher,
		issuer:          options.Issuer,
		limiter:         options.Limiter,
		erasureEffects:  options.ErasureEffects,
		accessTokenTTL:  options.AccessTokenTTL,
		refreshTokenTTL: options.RefreshTokenTTL,
		dummyHash:       options.DummyHash,
		now:             options.Now,
		newID:           options.NewID,
		newToken:        options.NewToken,
	}
	if service.now == nil {
		service.now = time.Now
	}
	if service.newID == nil {
		panic("identity: NewID is required")
	}
	if service.newToken == nil {
		panic("identity: NewToken is required")
	}
	return service
}
