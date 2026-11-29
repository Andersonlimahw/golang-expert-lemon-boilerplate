package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// Idempotency TTLs of the reference: a processing lease long enough for
// screening plus persistence, and 24 h of replay after completion.
const (
	DefaultProcessingTTL = 2 * time.Minute
	DefaultCompletedTTL  = 24 * time.Hour

	statusProcessing = "PROCESSING"
	statusCompleted  = "COMPLETED"
)

// IdempotencyStore keeps create-payment idempotency records in
// idempotency_keys. Time comes from PostgreSQL so replicas agree on expiry.
type IdempotencyStore struct {
	db            postgres.DBTX
	processingTTL time.Duration
	completedTTL  time.Duration
}

var _ application.IdempotencyStore = (*IdempotencyStore)(nil)

// NewIdempotencyStore builds the store; zero TTLs take the defaults.
func NewIdempotencyStore(db postgres.DBTX, processingTTL, completedTTL time.Duration) *IdempotencyStore {
	if db == nil {
		panic("payments/postgres: NewIdempotencyStore needs a database")
	}
	if processingTTL <= 0 {
		processingTTL = DefaultProcessingTTL
	}
	if completedTTL <= 0 {
		completedTTL = DefaultCompletedTTL
	}
	return &IdempotencyStore{db: db, processingTTL: processingTTL, completedTTL: completedTTL}
}

func (s *IdempotencyStore) conn(ctx context.Context) postgres.DBTX {
	if tx, ok := postgres.TxFrom(ctx); ok {
		return tx
	}
	return s.db
}

// Claim atomically inserts a processing lease, or takes over an expired
// record. Otherwise it reports the live record.
func (s *IdempotencyStore) Claim(ctx context.Context, scope application.IdempotencyScope, fingerprint string) (application.IdempotencyClaim, error) {
	actor, err := uuid.Parse(string(scope.Actor))
	if err != nil {
		return application.IdempotencyClaim{}, fmt.Errorf("payments: idempotency actor is not a UUID: %w", err)
	}
	leaseID := uuid.New()
	var acquiredAt time.Time
	err = s.conn(ctx).QueryRow(ctx, `
		INSERT INTO idempotency_keys (actor_id, operation, key, request_hash, status, created_at, expires_at, lease_id, lease_until)
		VALUES ($1, $2, $3, $4, $5, NOW(), NOW() + $6 * INTERVAL '1 millisecond', $7, NOW() + $6 * INTERVAL '1 millisecond')
		ON CONFLICT (actor_id, operation, key) DO UPDATE SET
			request_hash = EXCLUDED.request_hash,
			status = EXCLUDED.status,
			response_code = NULL,
			response_body = NULL,
			created_at = EXCLUDED.created_at,
			expires_at = EXCLUDED.expires_at,
			lease_id = EXCLUDED.lease_id,
			lease_until = EXCLUDED.lease_until
		WHERE idempotency_keys.expires_at <= EXCLUDED.created_at
		RETURNING created_at`,
		actor, scope.Operation, scope.Key, fingerprint, statusProcessing, s.processingTTL.Milliseconds(), leaseID,
	).Scan(&acquiredAt)
	if err == nil {
		return application.IdempotencyClaim{State: application.ClaimAcquired, LeaseID: leaseID.String(), AcquiredAt: acquiredAt.UTC()}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return application.IdempotencyClaim{}, fmt.Errorf("payments: claim idempotency key: %w", err)
	}

	// A live record exists. Read it; if it expired between the two
	// statements, report in-progress and let the client retry.
	var (
		status, hash string
		code         *int
		body         []byte
	)
	err = s.conn(ctx).QueryRow(ctx, `
		SELECT status, request_hash, response_code, response_body::text
		FROM idempotency_keys
		WHERE actor_id = $1 AND operation = $2 AND key = $3 AND expires_at > NOW()`,
		actor, scope.Operation, scope.Key,
	).Scan(&status, &hash, &code, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return application.IdempotencyClaim{State: application.ClaimInProgress}, nil
	}
	if err != nil {
		return application.IdempotencyClaim{}, fmt.Errorf("payments: read idempotency key: %w", err)
	}
	if status == statusCompleted && code != nil {
		return application.IdempotencyClaim{
			State:       application.ClaimCompleted,
			Fingerprint: hash,
			Response:    application.StoredResponse{StatusCode: *code, Body: body},
		}, nil
	}
	return application.IdempotencyClaim{State: application.ClaimInProgress, Fingerprint: hash}, nil
}

// Complete stores the response for the live lease, joining a ctx
// transaction so it commits together with the payment.
func (s *IdempotencyStore) Complete(ctx context.Context, scope application.IdempotencyScope, leaseID, fingerprint string, response application.StoredResponse) error {
	actor, lease, err := parseScope(scope, leaseID)
	if err != nil {
		return err
	}
	tag, err := s.conn(ctx).Exec(ctx, `
		UPDATE idempotency_keys
		SET status = $1, response_code = $2, response_body = $3::jsonb,
		    expires_at = NOW() + $4 * INTERVAL '1 millisecond', lease_until = NULL
		WHERE actor_id = $5 AND operation = $6 AND key = $7
		  AND status = $8 AND request_hash = $9 AND lease_id = $10 AND expires_at > NOW()`,
		statusCompleted, response.StatusCode, string(response.Body), s.completedTTL.Milliseconds(),
		actor, scope.Operation, scope.Key, statusProcessing, fingerprint, lease)
	if err != nil {
		return fmt.Errorf("payments: complete idempotency key: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewError(domain.ErrTransient, "Idempotency lease was lost for key: "+scope.Key)
	}
	return nil
}

// Release deletes the processing record if this lease still owns it.
func (s *IdempotencyStore) Release(ctx context.Context, scope application.IdempotencyScope, leaseID, fingerprint string) error {
	actor, lease, err := parseScope(scope, leaseID)
	if err != nil {
		return err
	}
	if _, err := s.conn(ctx).Exec(ctx, `
		DELETE FROM idempotency_keys
		WHERE actor_id = $1 AND operation = $2 AND key = $3 AND status = $4 AND request_hash = $5 AND lease_id = $6`,
		actor, scope.Operation, scope.Key, statusProcessing, fingerprint, lease); err != nil {
		return fmt.Errorf("payments: release idempotency key: %w", err)
	}
	return nil
}

// DeleteExpired removes up to limit expired records. SKIP LOCKED lets
// replicas clean different batches; the delete repeats the predicate so a row
// reclaimed after selection is kept.
func (s *IdempotencyStore) DeleteExpired(ctx context.Context, limit int) (int64, error) {
	tag, err := s.db.Exec(ctx, `
		WITH expired AS MATERIALIZED (
			SELECT actor_id, operation, key FROM idempotency_keys
			WHERE expires_at <= NOW() ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		DELETE FROM idempotency_keys AS target USING expired
		WHERE target.actor_id = expired.actor_id AND target.operation = expired.operation
		  AND target.key = expired.key AND target.expires_at <= NOW()`, limit)
	if err != nil {
		return 0, fmt.Errorf("payments: delete expired idempotency keys: %w", err)
	}
	return tag.RowsAffected(), nil
}

func parseScope(scope application.IdempotencyScope, leaseID string) (uuid.UUID, uuid.UUID, error) {
	actor, err := uuid.Parse(string(scope.Actor))
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("payments: idempotency actor is not a UUID: %w", err)
	}
	lease, err := uuid.Parse(leaseID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("payments: idempotency lease is not a UUID: %w", err)
	}
	return actor, lease, nil
}
