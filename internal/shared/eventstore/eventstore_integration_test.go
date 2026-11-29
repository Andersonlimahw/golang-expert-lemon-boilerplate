package eventstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
)

var env = testsupport.NewEnv(false)

func TestMain(m *testing.M) {
	code := m.Run()
	env.Close()
	os.Exit(code)
}

const eventType = "payments.payment-initiated"

func setup(t *testing.T) (context.Context, *pgxpool.Pool, *eventstore.Store) {
	t.Helper()
	pg, _ := env.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	registry := eventstore.NewRegistry()
	if err := registry.Register(eventType, 1); err != nil {
		t.Fatal(err)
	}
	return ctx, pg.Pool, eventstore.New(registry)
}

func newEvent(amount string) eventstore.NewEvent {
	return eventstore.NewEvent{EventType: eventType, Payload: json.RawMessage(`{"amount":"` + amount + `"}`)}
}

func uniqueStreamType(prefix string) string {
	return prefix + "-" + uuid.NewString()[:8]
}

func TestAppendReadStreamAndSnapshotsIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("Payment")
	streamID := uuid.New()

	var first []eventstore.RecordedEvent
	err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		first, err = store.Append(ctx, tx, streamType, streamID, 0, []eventstore.NewEvent{newEvent("1.00"), newEvent("2.00")})
		return err
	})
	if err != nil {
		t.Fatalf("append new stream: %v", err)
	}
	if len(first) != 2 || first[0].StreamVersion != 1 || first[1].StreamVersion != 2 || first[0].GlobalPosition >= first[1].GlobalPosition {
		t.Fatalf("recorded = %+v", first)
	}
	if first[0].TransactionID == 0 || first[0].TransactionID != first[1].TransactionID {
		t.Fatalf("events of one append must share a transaction id: %d %d", first[0].TransactionID, first[1].TransactionID)
	}

	err = postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.Append(ctx, tx, streamType, streamID, 2, []eventstore.NewEvent{newEvent("3.00")})
		return err
	})
	if err != nil {
		t.Fatalf("append at expected version 2: %v", err)
	}

	events, err := store.ReadStream(ctx, pool, streamType, streamID, 1)
	if err != nil || len(events) != 3 {
		t.Fatalf("ReadStream = %d events, %v", len(events), err)
	}
	for i, event := range events {
		if event.StreamVersion != int64(i+1) || event.EventType != eventType || event.SchemaVersion != 1 {
			t.Fatalf("event %d = %+v", i, event)
		}
	}
	if string(events[0].Metadata) != `{}` {
		t.Fatalf("default metadata = %s", events[0].Metadata)
	}

	snapshot := eventstore.Snapshot{StreamType: streamType, StreamID: streamID, StreamVersion: 2, SchemaVersion: 1, State: json.RawMessage(`{"total":"3.00"}`)}
	if err := store.SaveSnapshot(ctx, pool, snapshot); err != nil {
		t.Fatal(err)
	}
	older := snapshot
	older.StreamVersion, older.State = 1, json.RawMessage(`{"total":"1.00"}`)
	if err := store.SaveSnapshot(ctx, pool, older); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := store.LoadSnapshot(ctx, pool, streamType, streamID)
	if err != nil || !ok || loaded.StreamVersion != 2 || string(loaded.State) != `{"total": "3.00"}` {
		t.Fatalf("LoadSnapshot = %+v %t %v (snapshots must not move backwards)", loaded, ok, err)
	}
	tail, err := store.ReadStream(ctx, pool, streamType, streamID, loaded.StreamVersion+1)
	if err != nil || len(tail) != 1 || tail[0].StreamVersion != 3 {
		t.Fatalf("ReadStream after snapshot = %+v %v", tail, err)
	}
	if _, ok, err := store.LoadSnapshot(ctx, pool, streamType, uuid.New()); ok || err != nil {
		t.Fatalf("missing snapshot = %t %v", ok, err)
	}
}

func TestAppendRejectsStaleExpectedVersionIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("Payment")
	streamID := uuid.New()
	appendAt := func(expected int64) error {
		return postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.Append(ctx, tx, streamType, streamID, expected, []eventstore.NewEvent{newEvent("1.00")})
			return err
		})
	}
	if err := appendAt(0); err != nil {
		t.Fatal(err)
	}
	for _, stale := range []int64{0, 2} {
		if err := appendAt(stale); !errors.Is(err, eventstore.ErrConcurrencyConflict) {
			t.Fatalf("expected version %d: error = %v, want ErrConcurrencyConflict", stale, err)
		}
	}
	events, err := store.ReadStream(ctx, pool, streamType, streamID, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("conflicting appends must not write: %d events, %v", len(events), err)
	}

	duplicateID := events[0].EventID
	err = postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		event := newEvent("9.00")
		event.EventID = duplicateID
		_, err := store.Append(ctx, tx, uniqueStreamType("Other"), uuid.New(), 0, []eventstore.NewEvent{event})
		return err
	})
	if !errors.Is(err, eventstore.ErrDuplicateEvent) {
		t.Fatalf("duplicate event id error = %v", err)
	}
	err = postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.Append(ctx, tx, streamType, streamID, 1, []eventstore.NewEvent{{EventType: "unregistered", Payload: json.RawMessage(`{}`)}})
		return err
	})
	if !errors.Is(err, eventstore.ErrUnknownEventType) {
		t.Fatalf("unregistered type error = %v", err)
	}
}

func TestConcurrentAppendersHaveOneWinnerIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("Payment")
	streamID := uuid.New()
	const writers = 8
	start := make(chan struct{})
	results := make(chan error, writers)
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
				_, err := store.Append(ctx, tx, streamType, streamID, 0, []eventstore.NewEvent{newEvent("1.00")})
				return err
			})
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, eventstore.ErrConcurrencyConflict):
			conflicts++
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if winners != 1 || conflicts != writers-1 {
		t.Fatalf("winners=%d conflicts=%d, want 1 and %d", winners, conflicts, writers-1)
	}
	events, err := store.ReadStream(ctx, pool, streamType, streamID, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("stream has %d events, %v; want exactly 1", len(events), err)
	}
}

func TestEventStoreRowsAreImmutableIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("Payment")
	streamID := uuid.New()
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.Append(ctx, tx, streamType, streamID, 0, []eventstore.NewEvent{newEvent("1.00")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`UPDATE event_store SET payload = '{"amount":"0"}' WHERE stream_type = $1`,
		`DELETE FROM event_store WHERE stream_type = $1`,
	} {
		_, err := pool.Exec(ctx, statement, streamType)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
			t.Fatalf("%s: error = %v, want SQLSTATE 55000", statement, err)
		}
	}
	events, err := store.ReadStream(ctx, pool, streamType, streamID, 1)
	if err != nil || len(events) != 1 || string(events[0].Payload) != `{"amount": "1.00"}` {
		t.Fatalf("event changed: %+v %v", events, err)
	}
}

func TestUpcasterAppliesOnReadIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("Payment")
	streamID := uuid.New()
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		_, err := store.Append(ctx, tx, streamType, streamID, 0, []eventstore.NewEvent{newEvent("5.00")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	v2 := eventstore.NewRegistry()
	if err := v2.Register(eventType, 2); err != nil {
		t.Fatal(err)
	}
	if err := v2.RegisterUpcaster(eventType, 1, func(in json.RawMessage) (json.RawMessage, error) {
		var body map[string]any
		if err := json.Unmarshal(in, &body); err != nil {
			return nil, err
		}
		body["currency"] = "BRL"
		return json.Marshal(body)
	}); err != nil {
		t.Fatal(err)
	}
	events, err := eventstore.New(v2).ReadStream(ctx, pool, streamType, streamID, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("ReadStream = %v", err)
	}
	if events[0].SchemaVersion != 2 || events[0].StoredSchemaVersion != 1 || string(events[0].Payload) != `{"amount":"5.00","currency":"BRL"}` {
		t.Fatalf("upcast event = %+v payload %s", events[0], events[0].Payload)
	}
}

// TestReadAllAfterFenceIntegration proves a projection cannot skip a lower
// position that commits after a higher one.
func TestReadAllAfterFenceIntegration(t *testing.T) {
	ctx, pool, store := setup(t)
	streamType := uniqueStreamType("FenceTest")

	older, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = older.Rollback(context.Background()) }()
	lower, err := store.Append(ctx, older, streamType, uuid.New(), 0, []eventstore.NewEvent{newEvent("1.00")})
	if err != nil {
		t.Fatal(err)
	}
	var higher []eventstore.RecordedEvent
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		var err error
		higher, err = store.Append(ctx, tx, streamType, uuid.New(), 0, []eventstore.NewEvent{newEvent("2.00")})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if lower[0].GlobalPosition >= higher[0].GlobalPosition {
		t.Fatalf("test setup: lower %d must precede higher %d", lower[0].GlobalPosition, higher[0].GlobalPosition)
	}

	// The hazard: a plain position scan already sees only the higher event.
	var visible []int64
	rows, err := pool.Query(ctx, `SELECT global_position FROM event_store WHERE stream_type = $1 ORDER BY global_position`, streamType)
	if err != nil {
		t.Fatal(err)
	}
	visible, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(visible) != 1 || visible[0] != higher[0].GlobalPosition {
		t.Fatalf("naive scan = %v %v, want only the committed higher position", visible, err)
	}

	fence, err := eventstore.CaptureFence(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadAllAfter(ctx, pool, 0, fence, 100, streamType); !errors.Is(err, eventstore.ErrFenceNotSettled) {
		t.Fatalf("ReadAllAfter with open older transaction: %v, want ErrFenceNotSettled", err)
	}
	tailer := store.NewTailer(pool, streamType)
	if events, err := tailer.Next(ctx, 0, 100); err != nil || len(events) != 0 {
		t.Fatalf("tailer must wait for the open transaction, got %d events, %v", len(events), err)
	}

	if err := older.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	events, err := tailer.Next(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].GlobalPosition != lower[0].GlobalPosition || events[1].GlobalPosition != higher[0].GlobalPosition {
		t.Fatalf("tailer after commit = %+v, want lower then higher", events)
	}

	// A rolled-back append leaves a permanent gap that settles without events.
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := store.Append(ctx, tx, streamType, uuid.New(), 0, []eventstore.NewEvent{newEvent("3.00")}); err != nil {
			return err
		}
		return errors.New("roll back on purpose")
	}); err == nil {
		t.Fatal("expected rollback")
	}
	after := events[1].GlobalPosition
	if more, err := tailer.Next(ctx, after, 100); err != nil || len(more) != 0 {
		t.Fatalf("rolled-back append surfaced: %+v %v", more, err)
	}

	// Checkpoints advance with projected rows and never move backwards.
	projection := uniqueStreamType("projection")
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		position, err := eventstore.LoadCheckpoint(ctx, tx, projection)
		if err != nil || position != 0 {
			t.Fatalf("new checkpoint = %d %v", position, err)
		}
		if err := eventstore.SaveCheckpoint(ctx, tx, projection, after, events[1].TransactionID); err != nil {
			return err
		}
		return eventstore.SaveCheckpoint(ctx, tx, projection, 1, events[0].TransactionID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
		position, err := eventstore.LoadCheckpoint(ctx, tx, projection)
		if err != nil || position != after {
			t.Fatalf("checkpoint = %d %v, want %d", position, err, after)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
