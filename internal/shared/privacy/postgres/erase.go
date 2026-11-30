package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
)

// EraseUserData sanitizes mutable projections, replayable outbox messages and
// cached idempotency responses within the caller's erasure transaction. The
// immutable event_store is deliberately never updated.
func EraseUserData(ctx context.Context, tx privacy.Transaction, userID uuid.UUID) error {
	statements := []struct {
		name string
		sql  string
	}{
		{"payments", `UPDATE payments SET description = $2 WHERE user_id = $1 AND description IS NOT NULL`},
		{"payment history", `UPDATE payment_history SET reason = $2
			WHERE reason IS NOT NULL
			  AND event_type IN ('payments.payment-cancelled', 'payments.payment-rejected-in-review')
			  AND payment_id IN (SELECT id FROM payments WHERE user_id = $1)`},
		{"notifications", `UPDATE notifications SET message = $2
			WHERE user_id = $1 AND message <> $2`},
		{"outbox", `UPDATE outbox_events o SET payload = (
			SELECT COALESCE(jsonb_object_agg(e.key,
				CASE WHEN e.key IN ('email', 'displayName', 'description', 'reason') AND jsonb_typeof(e.value) = 'string'
					THEN to_jsonb($2::text) ELSE e.value END), '{}'::jsonb)
			FROM jsonb_each(o.payload) e)
			WHERE o.payload ->> 'userId' = $1::text
			AND jsonb_exists_any(o.payload, ARRAY['email', 'displayName', 'description', 'reason'])`},
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.sql, userID, privacy.Redacted); err != nil {
			return fmt.Errorf("privacy/postgres: sanitize %s: %w", statement.name, err)
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE actor_id = $1`, userID); err != nil {
		return fmt.Errorf("privacy/postgres: delete idempotency responses: %w", err)
	}
	return nil
}
