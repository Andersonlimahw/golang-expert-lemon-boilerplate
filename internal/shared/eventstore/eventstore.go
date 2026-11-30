// Package eventstore is the shared PostgreSQL adapter for append-only event
// streams: optimistic expected-version appends, stream reads with upcasting,
// snapshots, and a positional fence for asynchronous projections.
package eventstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
)

const (
	maxStreamTypeLength = 100
	maxEventTypeLength  = 150
	uniqueViolation     = "23505"
	// Constraint names PostgreSQL derives for the inline UNIQUE clauses of
	// migration 000001.
	streamVersionConstraint = "event_store_stream_type_stream_id_stream_version_key"
	eventIDConstraint       = "event_store_event_id_key"
)

var (
	// ErrConcurrencyConflict means the stream moved past the expected version,
	// either before the append or through a concurrent writer that committed
	// first. Reload the stream and retry the command.
	ErrConcurrencyConflict = errors.New("eventstore: concurrency conflict")
	// ErrDuplicateEvent means an event id was already stored.
	ErrDuplicateEvent = errors.New("eventstore: duplicate event id")
	// ErrUnknownEventType means the event type was not registered.
	ErrUnknownEventType = errors.New("eventstore: unknown event type")
	// ErrSchemaVersion means a schema version is not supported.
	ErrSchemaVersion = errors.New("eventstore: unsupported schema version")
	// ErrInvalidEvent reports malformed input.
	ErrInvalidEvent = errors.New("eventstore: invalid event")
)

// NewEvent is an event to append. Zero EventID, SchemaVersion and OccurredAt
// are filled with a UUIDv7, the registered current version and the current
// UTC time.
type NewEvent struct {
	EventID       uuid.UUID
	EventType     string
	SchemaVersion int
	Payload       json.RawMessage
	Metadata      json.RawMessage
	OccurredAt    time.Time
}

// RecordedEvent is a stored event. Payload is already upcast to SchemaVersion;
// StoredSchemaVersion keeps the version of the immutable stored bytes.
type RecordedEvent struct {
	GlobalPosition      int64
	StreamType          string
	StreamID            uuid.UUID
	StreamVersion       int64
	EventID             uuid.UUID
	EventType           string
	SchemaVersion       int
	StoredSchemaVersion int
	Payload             json.RawMessage
	Metadata            json.RawMessage
	OccurredAt          time.Time
	RecordedAt          time.Time
	TransactionID       uint64
}

// Store appends and reads events. It is stateless apart from the registry
// and safe for concurrent use.
type Store struct {
	registry  *Registry
	protector *privacy.Protector
}

// New returns a store that validates appends and upcasts reads with registry.
func New(registry *Registry, protectors ...*privacy.Protector) *Store {
	if registry == nil {
		panic("eventstore: nil registry")
	}
	if len(protectors) > 1 {
		panic("eventstore: at most one privacy protector is allowed")
	}
	var protector *privacy.Protector
	if len(protectors) == 1 {
		protector = protectors[0]
	}
	return &Store{registry: registry, protector: protector}
}

// Registry returns the registry the store was built with.
func (s *Store) Registry() *Registry { return s.registry }

// LockSubjectForWrite serializes a subject-scoped write with LGPD erasure.
// Stores created without a protector retain their original behavior for
// contexts that do not enable privacy protection.
func (s *Store) LockSubjectForWrite(ctx context.Context, tx pgx.Tx, subject uuid.UUID) (bool, error) {
	if s.protector == nil {
		return true, nil
	}
	return s.protector.LockSubjectForWrite(ctx, tx, subject)
}

// Append writes events to one stream inside the caller's transaction, so the
// caller can add projection and outbox rows atomically. expectedVersion is the
// stream version the command was decided on (0 for a new stream). A stale
// expectation, or a concurrent writer that commits the same versions first,
// returns ErrConcurrencyConflict; the transaction must then be rolled back.
func (s *Store) Append(ctx context.Context, tx pgx.Tx, streamType string, streamID uuid.UUID, expectedVersion int64, events []NewEvent) ([]RecordedEvent, error) {
	if streamType == "" || len(streamType) > maxStreamTypeLength {
		return nil, fmt.Errorf("%w: stream type must have 1..%d characters", ErrInvalidEvent, maxStreamTypeLength)
	}
	if streamID == uuid.Nil {
		return nil, fmt.Errorf("%w: stream id is required", ErrInvalidEvent)
	}
	if expectedVersion < 0 {
		return nil, fmt.Errorf("%w: expected version must be >= 0", ErrInvalidEvent)
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("%w: no events to append", ErrInvalidEvent)
	}
	prepared := make([]NewEvent, len(events))
	for i, event := range events {
		normalized, err := s.normalize(event)
		if err != nil {
			return nil, err
		}
		if s.protector != nil {
			normalized.Payload, err = s.protector.Protect(ctx, tx, normalized.EventType, normalized.Payload)
			if err != nil {
				return nil, fmt.Errorf("eventstore: protect %s payload: %w", normalized.EventType, err)
			}
		}
		prepared[i] = normalized
	}

	// Assign this transaction's XID before any global_position is drawn from
	// the sequence. The projection fence relies on it: every position at or
	// below a captured fence belongs to a transaction whose XID is older than
	// the fence boundary.
	if _, err := tx.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
		return nil, fmt.Errorf("eventstore: assign transaction id: %w", err)
	}

	var current int64
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(stream_version), 0) FROM event_store WHERE stream_type = $1 AND stream_id = $2`,
		streamType, streamID,
	).Scan(&current); err != nil {
		return nil, fmt.Errorf("eventstore: read stream version: %w", err)
	}
	if current != expectedVersion {
		return nil, fmt.Errorf("%w: %s/%s expected version %d, current %d", ErrConcurrencyConflict, streamType, streamID, expectedVersion, current)
	}

	recorded := make([]RecordedEvent, len(prepared))
	for i, event := range prepared {
		version := expectedVersion + int64(i) + 1
		var txid string
		row := tx.QueryRow(ctx, `
			INSERT INTO event_store (stream_type, stream_id, stream_version, event_id, event_type, schema_version, payload, metadata, occurred_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING global_position, recorded_at, transaction_id::text`,
			streamType, streamID, version, event.EventID, event.EventType, event.SchemaVersion,
			string(event.Payload), string(event.Metadata), event.OccurredAt,
		)
		out := RecordedEvent{
			StreamType:          streamType,
			StreamID:            streamID,
			StreamVersion:       version,
			EventID:             event.EventID,
			EventType:           event.EventType,
			SchemaVersion:       event.SchemaVersion,
			StoredSchemaVersion: event.SchemaVersion,
			Payload:             event.Payload,
			Metadata:            event.Metadata,
			OccurredAt:          event.OccurredAt,
		}
		if err := row.Scan(&out.GlobalPosition, &out.RecordedAt, &txid); err != nil {
			return nil, translateInsertError(err, streamType, streamID, expectedVersion)
		}
		parsed, err := strconv.ParseUint(txid, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("eventstore: parse transaction id: %w", err)
		}
		out.TransactionID = parsed
		recorded[i] = out
	}
	return recorded, nil
}

func (s *Store) normalize(event NewEvent) (NewEvent, error) {
	current, ok := s.registry.CurrentVersion(event.EventType)
	if !ok {
		return NewEvent{}, fmt.Errorf("%w: %q", ErrUnknownEventType, event.EventType)
	}
	if event.SchemaVersion == 0 {
		event.SchemaVersion = current
	}
	if event.SchemaVersion != current {
		return NewEvent{}, fmt.Errorf("%w: %s must be written at v%d, got v%d", ErrSchemaVersion, event.EventType, current, event.SchemaVersion)
	}
	if !json.Valid(event.Payload) {
		return NewEvent{}, fmt.Errorf("%w: payload of %s is not valid JSON", ErrInvalidEvent, event.EventType)
	}
	if len(event.Metadata) == 0 {
		event.Metadata = json.RawMessage(`{}`)
	}
	if !isJSONObject(event.Metadata) {
		return NewEvent{}, fmt.Errorf("%w: metadata of %s must be a JSON object", ErrInvalidEvent, event.EventType)
	}
	if event.EventID == uuid.Nil {
		id, err := uuid.NewV7()
		if err != nil {
			return NewEvent{}, fmt.Errorf("eventstore: generate event id: %w", err)
		}
		event.EventID = id
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	return event, nil
}

func translateInsertError(err error, streamType string, streamID uuid.UUID, expectedVersion int64) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
		switch pgErr.ConstraintName {
		case streamVersionConstraint:
			return fmt.Errorf("%w: %s/%s was appended concurrently after version %d", ErrConcurrencyConflict, streamType, streamID, expectedVersion)
		case eventIDConstraint:
			return fmt.Errorf("%w: %s/%s", ErrDuplicateEvent, streamType, streamID)
		}
	}
	return fmt.Errorf("eventstore: insert event: %w", err)
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return strings.HasPrefix(trimmed, "{") && json.Valid(raw)
}

const selectColumns = `global_position, stream_type, stream_id, stream_version, event_id, event_type,
	schema_version, payload::text, metadata::text, occurred_at, recorded_at, transaction_id::text`

// ReadStream returns the events of one stream with stream_version >=
// fromVersion in version order. Pass 1 for the whole stream, or the snapshot
// version + 1 after loading a snapshot.
func (s *Store) ReadStream(ctx context.Context, db postgres.DBTX, streamType string, streamID uuid.UUID, fromVersion int64) ([]RecordedEvent, error) {
	rows, err := db.Query(ctx, `SELECT `+selectColumns+`
		FROM event_store
		WHERE stream_type = $1 AND stream_id = $2 AND stream_version >= $3
		ORDER BY stream_version`, streamType, streamID, fromVersion)
	if err != nil {
		return nil, fmt.Errorf("eventstore: read stream: %w", err)
	}
	return s.collect(ctx, db, rows)
}

func (s *Store) collect(ctx context.Context, db postgres.DBTX, rows pgx.Rows) ([]RecordedEvent, error) {
	defer rows.Close()
	var events []RecordedEvent
	for rows.Next() {
		var (
			event             RecordedEvent
			payload, metadata string
			txid              string
		)
		if err := rows.Scan(&event.GlobalPosition, &event.StreamType, &event.StreamID, &event.StreamVersion,
			&event.EventID, &event.EventType, &event.StoredSchemaVersion, &payload, &metadata,
			&event.OccurredAt, &event.RecordedAt, &txid); err != nil {
			return nil, fmt.Errorf("eventstore: scan event: %w", err)
		}
		parsed, err := strconv.ParseUint(txid, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("eventstore: parse transaction id: %w", err)
		}
		event.TransactionID = parsed
		event.Metadata = json.RawMessage(metadata)
		upcast, version, err := s.registry.Upcast(event.EventType, event.StoredSchemaVersion, json.RawMessage(payload))
		if err != nil {
			return nil, err
		}
		event.Payload = upcast
		event.SchemaVersion = version
		events = append(events, event)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("eventstore: read events: %w", err)
	}
	// Reveal only after closing the result set. When db is a pgx.Tx, loading
	// each subject's DEK while these rows are open reuses the same connection
	// and fails with "conn busy".
	if s.protector != nil {
		for i := range events {
			event := &events[i]
			revealed, err := s.protector.Reveal(ctx, db, event.EventType, event.Payload)
			if err != nil {
				return nil, fmt.Errorf("eventstore: reveal %s payload: %w", event.EventType, err)
			}
			event.Payload = revealed
		}
	}
	return events, nil
}
