// Package postgres persists the identity aggregates, their synchronous
// projections and their events on the shared schema owned by
// internal/shared/postgres. It never opens its own pool or migrates.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
)

// ErrStreamVersionConflict reports that another writer appended to the stream
// after the aggregate was loaded. The caller's transaction is rolled back.
var ErrStreamVersionConflict = errors.New("postgres: event stream version conflict")

// appendEvents writes the aggregate events in the caller's transaction after
// checking the stream's current version against expectedVersion. The unique
// (stream_type, stream_id, stream_version) constraint is the final guard for
// writers that pass the check concurrently.
func appendEvents(ctx context.Context, tx pgx.Tx, streamType, streamID string, expectedVersion int64, events []domain.Event) error {
	return appendEventsProtected(ctx, tx, streamType, streamID, expectedVersion, events, nil)
}

func appendEventsProtected(ctx context.Context, tx pgx.Tx, streamType, streamID string, expectedVersion int64, events []domain.Event, protector *privacy.Protector) error {
	if len(events) == 0 {
		return nil
	}
	// Projection fences require assigning the transaction id before this
	// writer can reserve a global event-store position.
	if _, err := tx.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
		return fmt.Errorf("postgres: assign transaction id: %w", err)
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(stream_version), 0)
		FROM event_store WHERE stream_type = $1 AND stream_id = $2::uuid`,
		streamType, streamID,
	).Scan(&current); err != nil {
		return fmt.Errorf("postgres: read stream version: %w", err)
	}
	if current != expectedVersion {
		return ErrStreamVersionConflict
	}
	metadata, err := json.Marshal(map[string]any{"source": "go-payments", "streamType": streamType})
	if err != nil {
		return err
	}
	for index, event := range events {
		payload, err := json.Marshal(event.Data)
		if err != nil {
			return fmt.Errorf("postgres: encode event %s: %w", event.Name, err)
		}
		if protector != nil {
			payload, err = protector.Protect(ctx, tx, event.Name, payload)
			if err != nil {
				return fmt.Errorf("postgres: protect event %s: %w", event.Name, err)
			}
		}
		occurredAt := event.OccurredAt
		if occurredAt.IsZero() {
			occurredAt = time.Now().UTC()
		}
		if _, err := tx.Exec(ctx, `INSERT INTO event_store
			(stream_type, stream_id, stream_version, event_id, event_type, schema_version, payload, metadata, occurred_at)
			VALUES ($1, $2::uuid, $3, $4::uuid, $5, $6, $7, $8, $9)`,
			streamType, streamID, expectedVersion+int64(index)+1, id.NewUUID(), event.Name,
			event.SchemaVersion, payload, metadata, occurredAt,
		); err != nil {
			if isUniqueViolation(err) {
				return ErrStreamVersionConflict
			}
			return fmt.Errorf("postgres: append event %s: %w", event.Name, err)
		}
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func uniqueConstraint(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}
	return ""
}
