package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
)

const (
	retryAfterSeconds = 60
	quotaDetail       = "Too many authentication attempts. Please retry later."
	// invalidCredentials is the only 401 detail the web adapter returns; the
	// specific reasons below stay server-side, as in the reference.
	invalidCredentials = "Invalid email or password"
	reasonLogout       = "User logout"
)

// Register creates an account. The caller's IP quota is checked first; the
// transport layer has already validated the request shape.
func (s *Service) Register(ctx context.Context, clientIP, email, password, displayName string) (*domain.User, error) {
	if !s.limiter.AllowIP(ctx, clientIP) {
		return nil, apperr.RateLimit(quotaDetail, retryAfterSeconds)
	}
	if err := domain.ValidatePassword(password); err != nil {
		return nil, err
	}
	user, err := domain.Create(s.newID(), email, displayName, s.now())
	if err != nil {
		return nil, err
	}
	// Cheap duplicate check before spending BCrypt time; the unique index
	// still decides a concurrent duplicate.
	exists, err := s.users.ExistsByEmail(ctx, user.Email)
	if err != nil {
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not register the account.")
	}
	if exists {
		return nil, duplicateEmail(user.Email)
	}
	// Hashing stays outside any database transaction.
	passwordHash, err := s.hasher.Hash(password)
	if err != nil {
		return nil, apperr.Wrapf(apperr.KindInternal, err, "Could not register the account.")
	}
	if err := s.users.Create(ctx, user, passwordHash); err != nil {
		if errors.Is(err, ErrEmailTaken) {
			return nil, duplicateEmail(user.Email)
		}
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not register the account.")
	}
	return user, nil
}

func duplicateEmail(normalizedEmail string) error {
	// Same detail as the reference ConflictException.
	return apperr.Conflict("User with email " + normalizedEmail + " is already registered")
}

// Login verifies credentials and opens a new refresh family. The IP quota is
// consumed before the normalized-account quota, as in the reference.
func (s *Service) Login(ctx context.Context, clientIP, email, password string) (*Tokens, error) {
	if !s.limiter.AllowIP(ctx, clientIP) {
		return nil, apperr.RateLimit(quotaDetail, retryAfterSeconds)
	}
	if !s.limiter.AllowAccount(ctx, email) {
		return nil, apperr.RateLimit(quotaDetail, retryAfterSeconds)
	}

	normalizedEmail := strings.ToLower(strings.TrimSpace(email))
	user, passwordHash, err := s.users.FindByEmail(ctx, normalizedEmail)
	if err != nil && !errors.Is(err, ErrUserNotFound) {
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not authenticate.")
	}
	if user == nil || passwordHash == "" {
		// Spend the same hashing time so timing does not reveal the email.
		s.hasher.Compare(s.dummyHash, password)
		return nil, apperr.Unauthorized(invalidCredentials)
	}
	if !s.hasher.Compare(passwordHash, password) {
		return nil, apperr.Unauthorized(invalidCredentials)
	}
	if !user.Enabled {
		return nil, apperr.Unauthorized("User account is disabled")
	}

	rawRefresh := s.newToken()
	now := s.now()
	family := domain.StartFamily(s.newID(), user.ID, s.newID(), HashToken(rawRefresh),
		now.Add(s.refreshTokenTTL), now)
	if err := s.families.Create(ctx, family); err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil, apperr.Unauthorized("User account is disabled")
		}
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not authenticate.")
	}
	return s.tokens(user, rawRefresh)
}

// Refresh rotates a single-use refresh token. Reuse revokes the family
// durably inside the rotation transaction; the response is still 401.
func (s *Service) Refresh(ctx context.Context, clientIP, rawRefreshToken string) (*Tokens, error) {
	if !s.limiter.AllowIP(ctx, clientIP) {
		return nil, apperr.RateLimit(quotaDetail, retryAfterSeconds)
	}
	oldHash := HashToken(rawRefreshToken)
	newRaw := s.newToken()
	now := s.now()

	family, err := s.families.Rotate(ctx, oldHash, HashToken(newRaw), s.newID(), now.Add(s.refreshTokenTTL), now)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrTokenRevoked),
		errors.Is(err, domain.ErrFamilyRevoked),
		errors.Is(err, domain.ErrConcurrentRotate):
		// Security signal only; the token and its hash are never logged.
		slog.Warn("refresh token reuse detected; family revoked")
		return nil, apperr.Unauthorized("Refresh token was previously revoked. Entire token family invalidated.")
	case errors.Is(err, domain.ErrTokenExpired):
		return nil, apperr.Unauthorized("Refresh token is expired")
	case errors.Is(err, ErrTokenNotFound), errors.Is(err, domain.ErrTokenNotFound):
		return nil, apperr.Unauthorized("Invalid refresh token")
	case errors.Is(err, ErrUserNotFound):
		return nil, apperr.Unauthorized("User account is disabled")
	default:
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not refresh the session.")
	}

	user, err := s.users.FindByID(ctx, family.UserID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil, apperr.Unauthorized("User associated with token not found")
		}
		return nil, apperr.Wrapf(apperr.KindUnavailable, err, "Could not refresh the session.")
	}
	if !user.Enabled {
		return nil, apperr.Unauthorized("User account is disabled")
	}
	return s.tokens(user, newRaw)
}

// Logout revokes the family owning the token. It is idempotent and never
// reveals whether the token existed.
func (s *Service) Logout(ctx context.Context, rawRefreshToken string) error {
	if strings.TrimSpace(rawRefreshToken) == "" {
		return nil
	}
	if err := s.families.RevokeByTokenHash(ctx, HashToken(rawRefreshToken), reasonLogout, s.now()); err != nil {
		return apperr.Wrapf(apperr.KindUnavailable, err, "Could not complete logout.")
	}
	return nil
}

// EraseUser implements the authenticated owner-or-admin right to erasure.
// The durable transaction commits before account-limit cache invalidation.
func (s *Service) EraseUser(ctx context.Context, userID, actorID string, admin bool) error {
	user, err := s.users.FindByID(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return apperr.NotFound("User not found")
		}
		return apperr.Wrapf(apperr.KindUnavailable, err, "Could not erase the account.")
	}
	if !admin && actorID != userID {
		return apperr.Forbidden("Only the user or an administrator can erase this account")
	}
	if err := s.users.Anonymize(ctx, userID, actorID, s.now()); err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return apperr.NotFound("User not found")
		}
		return apperr.Wrapf(apperr.KindUnavailable, err, "Could not erase the account.")
	}
	s.limiter.ForgetAccount(ctx, user.Email)
	if s.erasureEffects != nil {
		if err := s.erasureEffects.AfterUserErasure(ctx, userID); err != nil {
			return apperr.Wrapf(apperr.KindUnavailable, err, "Could not invalidate erased account data.")
		}
	}
	return nil
}

// HashToken returns the lowercase SHA-256 hex of a raw refresh token.
func HashToken(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

func (s *Service) tokens(user *domain.User, rawRefreshToken string) (*Tokens, error) {
	accessToken, expiresIn, err := s.issuer.IssueAccessToken(user.ID, user.Roles)
	if err != nil {
		return nil, apperr.Wrapf(apperr.KindInternal, err, "Could not issue the access token.")
	}
	return &Tokens{
		AccessToken:  accessToken,
		RefreshToken: rawRefreshToken,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
	}, nil
}
