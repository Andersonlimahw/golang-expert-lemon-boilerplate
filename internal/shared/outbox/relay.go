package outbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// DB is what the relay needs from PostgreSQL; *pgxpool.Pool satisfies it.
type DB interface {
	postgres.DBTX
	postgres.TxBeginner
}

// MaxLastErrorLength bounds outbox_events.last_error.
const MaxLastErrorLength = 1000

// RelayConfig tunes the relay. Zero values take the defaults noted per field.
type RelayConfig struct {
	// Owner identifies this relay in lease_owner. Default: host-pid-random.
	Owner string
	// BatchSize is the number of rows claimed per batch. Default 50.
	BatchSize int
	// MaxBatchesPerPoll bounds one RunOnce while a backlog drains. Default 20.
	MaxBatchesPerPoll int
	// PublishTimeout bounds publishing and confirm waiting. Default 30s.
	PublishTimeout time.Duration
	// LeaseMargin is added to PublishTimeout for lease_until. Default 10s.
	LeaseMargin time.Duration
	// MaxAttempts parks a row once attempts reaches it. Default 25.
	MaxAttempts int
	// Backoff schedules retries. Default DefaultBackoff().
	Backoff Backoff
	// Logger receives operational logs without payloads. Default slog.Default().
	Logger *slog.Logger
}

func (c RelayConfig) withDefaults() RelayConfig {
	if c.Owner == "" {
		c.Owner = defaultOwner()
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 50
	}
	if c.MaxBatchesPerPoll <= 0 {
		c.MaxBatchesPerPoll = 20
	}
	if c.PublishTimeout <= 0 {
		c.PublishTimeout = 30 * time.Second
	}
	if c.LeaseMargin <= 0 {
		c.LeaseMargin = 10 * time.Second
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 25
	}
	if c.Backoff.Base <= 0 || c.Backoff.Max <= 0 {
		c.Backoff = DefaultBackoff()
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return c
}

func defaultOwner() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "relay"
	}
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	owner := fmt.Sprintf("%s-%d-%s", host, os.Getpid(), hex.EncodeToString(suffix))
	if len(owner) > 120 {
		owner = owner[len(owner)-120:]
	}
	return owner
}

// PollResult counts what one RunOnce did.
type PollResult struct {
	Claimed   int
	Published int
	Failed    int
}

// Relay publishes due outbox rows. Several relays may run concurrently; the
// lease and SKIP LOCKED keep them from publishing the same row at once.
// Delivery is at least once: a crash between broker ack and the published
// mark republishes the row after its lease expires.
type Relay struct {
	db        DB
	publisher Publisher
	cfg       RelayConfig
}

// NewRelay validates its dependencies and applies config defaults.
func NewRelay(db DB, publisher Publisher, cfg RelayConfig) (*Relay, error) {
	if db == nil || publisher == nil {
		return nil, errors.New("outbox: relay needs a database and a publisher")
	}
	return &Relay{db: db, publisher: publisher, cfg: cfg.withDefaults()}, nil
}

// Owner returns the lease owner id of this relay.
func (r *Relay) Owner() string { return r.cfg.Owner }

// Run polls every interval until ctx is cancelled.
func (r *Relay) Run(ctx context.Context, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if _, err := r.RunOnce(ctx); err != nil && ctx.Err() == nil {
			r.cfg.Logger.Warn("outbox relay poll failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// RunOnce claims, publishes and marks up to MaxBatchesPerPoll batches.
func (r *Relay) RunOnce(ctx context.Context) (PollResult, error) {
	var total PollResult
	for range r.cfg.MaxBatchesPerPoll {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		batch, moreDue, err := r.claim(ctx)
		if err != nil {
			return total, err
		}
		if len(batch) == 0 {
			return total, nil
		}
		published, failed, err := r.publish(ctx, batch)
		total.Claimed += len(batch)
		total.Published += published
		total.Failed += failed
		if err != nil {
			return total, err
		}
		if !moreDue || published == 0 {
			// Nothing left, or the broker is failing: do not hammer it.
			return total, nil
		}
	}
	return total, nil
}

// claim locks due rows with SKIP LOCKED, leases at most one row per
// aggregate, and commits before any broker call.
func (r *Relay) claim(ctx context.Context) ([]Envelope, bool, error) {
	var (
		batch   []Envelope
		moreDue bool
	)
	err := postgres.WithTx(ctx, r.db, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, aggregate_type, aggregate_id, event_type, payload::text, headers::text, occurred_at, attempts
			FROM outbox_events
			WHERE published_at IS NULL
			  AND next_attempt_at <= NOW()
			  AND (lease_until IS NULL OR lease_until <= NOW())
			  AND attempts < $1
			ORDER BY occurred_at, id
			LIMIT $2
			FOR UPDATE SKIP LOCKED`, r.cfg.MaxAttempts, r.cfg.BatchSize)
		if err != nil {
			return fmt.Errorf("outbox: select due rows: %w", err)
		}
		var pending []Envelope
		for rows.Next() {
			var (
				env              Envelope
				payload, headers string
			)
			if err := rows.Scan(&env.ID, &env.AggregateType, &env.AggregateID, &env.EventType,
				&payload, &headers, &env.OccurredAt, &env.Attempts); err != nil {
				rows.Close()
				return fmt.Errorf("outbox: scan due row: %w", err)
			}
			env.Payload = []byte(payload)
			env.Headers = decodeHeaders(headers)
			env.RoutingKey = env.Headers[HeaderRoutingKey]
			env.Headers[HeaderEventID] = env.ID.String()
			env.Headers[HeaderEventType] = env.EventType
			env.Headers[HeaderAggregateType] = env.AggregateType
			env.Headers[HeaderAggregateID] = env.AggregateID.String()
			pending = append(pending, env)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("outbox: read due rows: %w", err)
		}

		// One row per aggregate per batch keeps per-aggregate order within a
		// relay; later rows of the same aggregate wait for a following batch.
		seen := make(map[string]struct{}, len(pending))
		ids := make([]uuid.UUID, 0, len(pending))
		for _, env := range pending {
			key := env.AggregateType + "/" + env.AggregateID.String()
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			batch = append(batch, env)
			ids = append(ids, env.ID)
		}
		moreDue = len(pending) == r.cfg.BatchSize || len(batch) < len(pending)
		if len(ids) == 0 {
			return nil
		}
		lease := (r.cfg.PublishTimeout + r.cfg.LeaseMargin).Milliseconds()
		if _, err := tx.Exec(ctx, `
			UPDATE outbox_events
			SET lease_owner = $1, lease_until = NOW() + $2 * INTERVAL '1 millisecond'
			WHERE id = ANY($3)`, r.cfg.Owner, lease, ids); err != nil {
			return fmt.Errorf("outbox: lease rows: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return batch, moreDue, nil
}

func decodeHeaders(raw string) map[string]string {
	var decoded map[string]any
	headers := map[string]string{}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return headers
	}
	for key, value := range decoded {
		if text, ok := value.(string); ok {
			headers[key] = text
		} else {
			headers[key] = fmt.Sprint(value)
		}
	}
	return headers
}

// publish sends the claimed batch outside any transaction, then records the
// outcome per row.
func (r *Relay) publish(ctx context.Context, batch []Envelope) (int, int, error) {
	errs := make([]error, len(batch))
	sendable := make([]Envelope, 0, len(batch))
	index := make([]int, 0, len(batch))
	for i, env := range batch {
		if env.RoutingKey == "" {
			errs[i] = errors.New("outbox row has no routing key")
			continue
		}
		sendable = append(sendable, env)
		index = append(index, i)
	}
	if len(sendable) > 0 {
		publishCtx, cancel := context.WithTimeout(ctx, r.cfg.PublishTimeout)
		results := r.publisher.PublishBatch(publishCtx, sendable)
		cancel()
		for j, i := range index {
			switch {
			case len(results) != len(sendable):
				errs[i] = fmt.Errorf("publisher returned %d results for %d messages", len(results), len(sendable))
			default:
				errs[i] = results[j]
			}
		}
	}

	var (
		published []uuid.UUID
		failedIDs []uuid.UUID
		messages  []string
		delays    []int64
	)
	for i, env := range batch {
		if errs[i] == nil {
			published = append(published, env.ID)
			continue
		}
		attempts := env.Attempts + 1
		failedIDs = append(failedIDs, env.ID)
		messages = append(messages, truncate(errs[i].Error(), MaxLastErrorLength))
		delays = append(delays, r.cfg.Backoff.Delay(attempts).Milliseconds())
		level := slog.LevelWarn
		if attempts >= r.cfg.MaxAttempts {
			level = slog.LevelError
		}
		r.cfg.Logger.Log(ctx, level, "outbox publish failed",
			"outbox_id", env.ID, "event_type", env.EventType, "attempts", attempts,
			"parked", attempts >= r.cfg.MaxAttempts, "error", errs[i])
	}

	// Record outcomes even if the poll context ends: the broker already
	// decided, and losing the mark only causes a duplicate later.
	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if len(published) > 0 {
		if _, err := r.db.Exec(markCtx, `
			UPDATE outbox_events
			SET published_at = NOW(), lease_owner = NULL, lease_until = NULL
			WHERE id = ANY($1) AND published_at IS NULL`, published); err != nil {
			return 0, len(failedIDs), fmt.Errorf("outbox: mark published: %w", err)
		}
	}
	if len(failedIDs) > 0 {
		if _, err := r.db.Exec(markCtx, `
			UPDATE outbox_events o
			SET attempts = o.attempts + 1,
			    last_error = f.message,
			    next_attempt_at = NOW() + f.delay_ms * INTERVAL '1 millisecond',
			    lease_owner = NULL,
			    lease_until = NULL
			FROM unnest($1::uuid[], $2::text[], $3::bigint[]) AS f(id, message, delay_ms)
			WHERE o.id = f.id AND o.published_at IS NULL AND o.lease_owner = $4`,
			failedIDs, messages, delays, r.cfg.Owner); err != nil {
			return len(published), len(failedIDs), fmt.Errorf("outbox: record failures: %w", err)
		}
	}
	return len(published), len(failedIDs), nil
}

func truncate(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut]
}
