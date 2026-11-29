package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
)

// Reasons recorded on durable revocations. They are stored, never returned.
const (
	reasonReuse   = "Refresh token reuse detected"
	reasonExpired = "Refresh token expired"
)

// Users implements application.UserRepository on the shared users and
// user_credentials tables.
type Users struct {
	pool *pgxpool.Pool
}

// NewUsers builds the user repository on the shared pool.
func NewUsers(pool *pgxpool.Pool) *Users { return &Users{pool: pool} }

// Create persists the user projection, its credentials and the registration
// event in one transaction. The password hash is computed by the caller
// before the transaction starts.
func (u *Users) Create(ctx context.Context, user *domain.User, passwordHash string) error {
	tx, err := u.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The stream version is checked before the projection insert so the
	// expected-version contract holds even for the first event.
	if err := appendEvents(ctx, tx, domain.StreamUser, user.ID, 0, user.Events()); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO users
		(id, email, email_normalized, display_name, roles, enabled, version, created_at, updated_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)`,
		user.ID, user.Email, user.Email, user.DisplayName, strings.Join(user.Roles, ","),
		user.Enabled, user.Version, user.CreatedAt, user.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) && strings.Contains(uniqueConstraint(err), "email") {
			return application.ErrEmailTaken
		}
		return fmt.Errorf("postgres: insert user: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_credentials (user_id, password_hash, updated_at)
		VALUES ($1::uuid, $2, $3)`, user.ID, passwordHash, user.UpdatedAt); err != nil {
		return fmt.Errorf("postgres: insert credentials: %w", err)
	}
	return tx.Commit(ctx)
}

// ExistsByEmail reports whether the normalized email is registered.
func (u *Users) ExistsByEmail(ctx context.Context, normalizedEmail string) (bool, error) {
	var exists bool
	if err := u.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM users WHERE email_normalized = $1)`, normalizedEmail,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("postgres: check email: %w", err)
	}
	return exists, nil
}

// FindByEmail returns the user and password hash for login.
func (u *Users) FindByEmail(ctx context.Context, normalizedEmail string) (*domain.User, string, error) {
	var (
		user         domain.User
		roles        string
		passwordHash string
	)
	err := u.pool.QueryRow(ctx, `SELECT u.id::text, u.email, u.display_name, u.roles,
		u.enabled, u.version, u.created_at, u.updated_at, COALESCE(c.password_hash, '')
		FROM users u LEFT JOIN user_credentials c ON c.user_id = u.id
		WHERE u.email_normalized = $1`, normalizedEmail,
	).Scan(&user.ID, &user.Email, &user.DisplayName, &roles,
		&user.Enabled, &user.Version, &user.CreatedAt, &user.UpdatedAt, &passwordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", application.ErrUserNotFound
	}
	if err != nil {
		return nil, "", fmt.Errorf("postgres: find user by email: %w", err)
	}
	user.Roles = splitRoles(roles)
	return &user, passwordHash, nil
}

// FindByID returns the user projection.
func (u *Users) FindByID(ctx context.Context, userID string) (*domain.User, error) {
	var (
		user  domain.User
		roles string
	)
	err := u.pool.QueryRow(ctx, `SELECT id::text, email, display_name, roles,
		enabled, version, created_at, updated_at
		FROM users WHERE id = $1::uuid`, userID,
	).Scan(&user.ID, &user.Email, &user.DisplayName, &roles,
		&user.Enabled, &user.Version, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, application.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: find user by id: %w", err)
	}
	user.Roles = splitRoles(roles)
	return &user, nil
}

func splitRoles(roles string) []string {
	if strings.TrimSpace(roles) == "" {
		return []string{}
	}
	parts := strings.Split(roles, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// Families implements application.FamilyRepository on the shared
// refresh_token_families and refresh_tokens projections.
type Families struct {
	pool *pgxpool.Pool
}

// NewFamilies builds the refresh-family repository on the shared pool.
func NewFamilies(pool *pgxpool.Pool) *Families { return &Families{pool: pool} }

// Create persists a new family, its first token and the start event.
func (f *Families) Create(ctx context.Context, family *domain.Family) error {
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := appendEvents(ctx, tx, domain.StreamRefreshTokenFamily, family.ID, 0, family.Events()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO refresh_token_families
		(id, user_id, revoked, revoked_reason, version, created_at, updated_at)
		VALUES ($1::uuid, $2::uuid, $3, NULL, $4, $5, $5)`,
		family.ID, family.UserID, family.Revoked, family.Version, family.CreatedAt); err != nil {
		return fmt.Errorf("postgres: insert family: %w", err)
	}
	for _, token := range family.Tokens {
		if err := insertToken(ctx, tx, family.ID, family.UserID, token, family.CreatedAt); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	family.ClearEvents()
	return nil
}

// FindByTokenHash loads the family owning the token hash.
func (f *Families) FindByTokenHash(ctx context.Context, tokenHash string) (*domain.Family, error) {
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	family, err := loadFamily(ctx, tx, tokenHash, false)
	if err != nil {
		return nil, err
	}
	return family, tx.Commit(ctx)
}

// Rotate locks the family row, applies the domain rotation and persists the
// outcome in one transaction. Reuse of a consumed token and a lost concurrent
// rotation revoke the whole family; an expired token is revoked on its own.
// Those side effects are committed before the domain error is returned, so
// they survive the 401 response.
func (f *Families) Rotate(ctx context.Context, oldHash, newHash, newTokenID string, newExpiresAt, now time.Time) (*domain.Family, error) {
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	family, err := loadFamily(ctx, tx, oldHash, true)
	if err != nil {
		return nil, err
	}
	state := snapshotOf(family)

	rotateErr := family.Rotate(oldHash, newHash, newTokenID, newExpiresAt, now)
	switch {
	case rotateErr == nil:
	case errors.Is(rotateErr, domain.ErrTokenRevoked), errors.Is(rotateErr, domain.ErrConcurrentRotate):
		family.RevokeFamily(reasonReuse, now)
	case errors.Is(rotateErr, domain.ErrTokenExpired):
		if err := family.RevokeToken(oldHash, reasonExpired, now); err != nil {
			return nil, err
		}
	default:
		// Already-revoked family or unknown token: nothing new to persist.
		return nil, rotateErr
	}

	if err := persist(ctx, tx, family, state, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	family.ClearEvents()
	if rotateErr != nil {
		return nil, rotateErr
	}
	return family, nil
}

// RevokeByTokenHash revokes the family owning the hash. Unknown tokens are a
// no-op so logout stays idempotent and never reveals token existence.
func (f *Families) RevokeByTokenHash(ctx context.Context, tokenHash, reason string, now time.Time) error {
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	family, err := loadFamily(ctx, tx, tokenHash, true)
	if errors.Is(err, application.ErrTokenNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state := snapshotOf(family)
	family.RevokeFamily(reason, now)
	if err := persist(ctx, tx, family, state, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// loadedState remembers what was read so persist writes only the delta.
type loadedState struct {
	version int64
	revoked map[string]bool
}

func snapshotOf(family *domain.Family) loadedState {
	state := loadedState{version: family.Version, revoked: make(map[string]bool, len(family.Tokens))}
	for hash, token := range family.Tokens {
		state.revoked[hash] = token.Revoked
	}
	return state
}

// persist appends the pending events at the loaded version and applies the
// same change to the synchronous projections in the caller's transaction.
func persist(ctx context.Context, tx pgx.Tx, family *domain.Family, state loadedState, now time.Time) error {
	events := family.Events()
	if len(events) == 0 {
		return nil
	}
	if err := appendEvents(ctx, tx, domain.StreamRefreshTokenFamily, family.ID, state.version, events); err != nil {
		return err
	}
	var revokedReason *string
	for _, event := range events {
		if event.Name == domain.EventFamilyRevoked {
			if data, ok := event.Data.(map[string]any); ok {
				if reason, ok := data["reason"].(string); ok {
					revokedReason = &reason
				}
			}
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE refresh_token_families
		SET version = $1, revoked = $2, revoked_reason = COALESCE($3, revoked_reason), updated_at = $4
		WHERE id = $5::uuid AND version = $6`,
		family.Version, family.Revoked, revokedReason, now.UTC(), family.ID, state.version)
	if err != nil {
		return fmt.Errorf("postgres: update family: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStreamVersionConflict
	}

	var revokedHashes []string
	for hash, token := range family.Tokens {
		wasRevoked, existed := state.revoked[hash]
		if !existed {
			if err := insertToken(ctx, tx, family.ID, family.UserID, token, now); err != nil {
				return err
			}
			continue
		}
		if token.Revoked && !wasRevoked {
			revokedHashes = append(revokedHashes, hash)
		}
	}
	if len(revokedHashes) > 0 {
		if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET is_revoked = TRUE
			WHERE family_id = $1::uuid AND token_hash = ANY($2)`, family.ID, revokedHashes); err != nil {
			return fmt.Errorf("postgres: revoke tokens: %w", err)
		}
	}
	return nil
}

// loadFamily finds the family owning tokenHash and, when lock is set, takes
// the family row lock first so concurrent rotations serialize on it. Tokens
// are read after the lock, so a waiter observes the winner's committed state.
func loadFamily(ctx context.Context, tx pgx.Tx, tokenHash string, lock bool) (*domain.Family, error) {
	var familyID string
	err := tx.QueryRow(ctx, `SELECT family_id::text FROM refresh_tokens WHERE token_hash = $1`, tokenHash).Scan(&familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, application.ErrTokenNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("postgres: locate family: %w", err)
	}
	query := `SELECT id::text, user_id::text, revoked, version, created_at
		FROM refresh_token_families WHERE id = $1::uuid`
	if lock {
		query += ` FOR UPDATE`
	}
	var (
		id        string
		userID    string
		revoked   bool
		version   int64
		createdAt time.Time
	)
	if err := tx.QueryRow(ctx, query, familyID).Scan(&id, &userID, &revoked, &version, &createdAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, application.ErrTokenNotFound
		}
		return nil, fmt.Errorf("postgres: load family: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT id::text, token_hash, is_revoked, expires_at
		FROM refresh_tokens WHERE family_id = $1::uuid ORDER BY created_at, id`, familyID)
	if err != nil {
		return nil, fmt.Errorf("postgres: load tokens: %w", err)
	}
	defer rows.Close()
	var tokens []domain.Token
	for rows.Next() {
		var token domain.Token
		if err := rows.Scan(&token.ID, &token.Hash, &token.Revoked, &token.ExpiresAt); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return domain.Rehydrate(id, userID, revoked, version, createdAt, tokens), nil
}

func insertToken(ctx context.Context, tx pgx.Tx, familyID, userID string, token *domain.Token, createdAt time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO refresh_tokens
		(id, family_id, user_id, token_hash, is_revoked, expires_at, created_at)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7)`,
		token.ID, familyID, userID, token.Hash, token.Revoked, token.ExpiresAt, createdAt.UTC()); err != nil {
		return fmt.Errorf("postgres: insert refresh token: %w", err)
	}
	return nil
}
