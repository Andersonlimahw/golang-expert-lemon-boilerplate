package projection_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/maintenance"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
)

var integrationEnv = testsupport.NewEnv(false)

func TestMain(m *testing.M) {
	code := m.Run()
	integrationEnv.Close()
	os.Exit(code)
}

const harnessEventType = "projection.test-event"

type harnessProjector struct {
	name       string
	streamType string
}

func (p harnessProjector) Name() string       { return p.name }
func (p harnessProjector) StreamType() string { return p.streamType }

func (p harnessProjector) Apply(ctx context.Context, tx pgx.Tx, recorded eventstore.RecordedEvent) error {
	var payload struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(recorded.Payload, &payload); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO projection_test_rows (projection, stream_id, stream_version, value)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (projection, stream_id, stream_version) DO NOTHING`,
		p.name, recorded.StreamID, recorded.StreamVersion, payload.Value)
	return err
}

func (p harnessProjector) Truncate(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `DELETE FROM projection_test_rows WHERE projection = $1`, p.name)
	return err
}

func setupProjectionTest(t *testing.T) (context.Context, *pgxpool.Pool, *eventstore.Store, string) {
	t.Helper()
	pg, _ := integrationEnv.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	if _, err := pg.Pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS projection_test_rows (
			projection TEXT NOT NULL,
			stream_id UUID NOT NULL,
			stream_version BIGINT NOT NULL,
			value TEXT NOT NULL,
			PRIMARY KEY (projection, stream_id, stream_version)
		)`); err != nil {
		t.Fatal(err)
	}
	registry := eventstore.NewRegistry()
	if err := registry.Register(harnessEventType, 1); err != nil {
		t.Fatal(err)
	}
	return ctx, pg.Pool, eventstore.New(registry), "ProjectionTest-" + uuid.NewString()
}

func appendHarnessEvents(ctx context.Context, t *testing.T, db *pgxpool.Pool, store *eventstore.Store, streamType string, streamID uuid.UUID, values ...string) []eventstore.RecordedEvent {
	t.Helper()
	events := make([]eventstore.NewEvent, len(values))
	for i, value := range values {
		payload, err := json.Marshal(struct {
			Value string `json:"value"`
		}{Value: value})
		if err != nil {
			t.Fatal(err)
		}
		events[i] = eventstore.NewEvent{EventType: harnessEventType, Payload: payload}
	}
	var recorded []eventstore.RecordedEvent
	if err := postgres.WithTx(ctx, db, func(tx pgx.Tx) error {
		var err error
		recorded, err = store.Append(ctx, tx, streamType, streamID, 0, events)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return recorded
}

func TestRunnerProjectsAndRebuildsOnlyOneReadModelIntegration(t *testing.T) {
	ctx, db, store, streamType := setupProjectionTest(t)
	streamID := uuid.New()
	recorded := appendHarnessEvents(ctx, t, db, store, streamType, streamID, "first", "second")
	primary := harnessProjector{name: "projection-primary-" + uuid.NewString(), streamType: streamType}
	sibling := harnessProjector{name: "projection-sibling-" + uuid.NewString(), streamType: streamType}
	runner, err := projection.NewRunner(db, store, []projection.Projector{primary, sibling}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, projector := range []harnessProjector{primary, sibling} {
		count, err := runner.Poll(ctx, projector.name)
		if err != nil || count != len(recorded) {
			t.Fatalf("Poll(%q) = %d, %v; want %d", projector.name, count, err, len(recorded))
		}
	}
	if got := countProjectionRows(t, ctx, db, primary.name); got != 2 {
		t.Fatalf("primary rows after poll = %d, want 2", got)
	}
	if got := countProjectionRows(t, ctx, db, sibling.name); got != 2 {
		t.Fatalf("sibling rows after poll = %d, want 2", got)
	}
	if _, err := db.Exec(ctx, `INSERT INTO projection_test_rows (projection, stream_id, stream_version, value) VALUES ($1, $2, 99, 'stale')`, primary.name, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if err := projection.Rebuild(ctx, db, store, primary, 1); err != nil {
		t.Fatalf("rebuild primary projection: %v", err)
	}
	if got := countProjectionRows(t, ctx, db, primary.name); got != 2 {
		t.Fatalf("primary rows after rebuild = %d, want 2 replayed rows", got)
	}
	if got := countProjectionRows(t, ctx, db, sibling.name); got != 2 {
		t.Fatalf("sibling rows after primary rebuild = %d, want 2 preserved rows", got)
	}
	var checkpoint int64
	if err := db.QueryRow(ctx, `SELECT last_position FROM projection_checkpoints WHERE projection = $1`, primary.name).Scan(&checkpoint); err != nil {
		t.Fatal(err)
	}
	if checkpoint != recorded[len(recorded)-1].GlobalPosition {
		t.Fatalf("rebuilt checkpoint = %d, want %d", checkpoint, recorded[len(recorded)-1].GlobalPosition)
	}
}

func countProjectionRows(t *testing.T, ctx context.Context, db *pgxpool.Pool, name string) int {
	t.Helper()
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM projection_test_rows WHERE projection = $1`, name).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestMaintenanceGuardBlocksRebuildWhileServingAndViceVersaIntegration(t *testing.T) {
	ctx, db, _, _ := setupProjectionTest(t)
	serving, err := maintenance.AcquireServing(ctx, db)
	if err != nil {
		t.Fatalf("acquire serving lock: %v", err)
	}
	if _, err := maintenance.AcquireRebuild(ctx, db); !errors.Is(err, maintenance.ErrServingInstances) {
		t.Fatalf("rebuild lock while serving = %v, want ErrServingInstances", err)
	}
	if err := serving.Close(); err != nil {
		t.Fatal(err)
	}
	rebuild, err := maintenance.AcquireRebuild(ctx, db)
	if err != nil {
		t.Fatalf("acquire rebuild lock without serving instances: %v", err)
	}
	if _, err := maintenance.AcquireServing(ctx, db); err == nil {
		t.Fatal("serving lock acquired during exclusive rebuild")
	}
	if err := rebuild.Close(); err != nil {
		t.Fatal(err)
	}
	serving, err = maintenance.AcquireServing(ctx, db)
	if err != nil {
		t.Fatalf("serving lock after rebuild release: %v", err)
	}
	if err := serving.Close(); err != nil {
		t.Fatal(err)
	}
}

func ExampleDefaultBatchSize() {
	fmt.Println(projection.DefaultBatchSize)
	// Output: 200
}
