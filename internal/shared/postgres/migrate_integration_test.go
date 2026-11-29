package postgres

import (
	"context"
	"encoding/json"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

const testPostgresImage = "postgres:16.16-alpine"

func TestMigrationsPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	container, err := postgres.Run(ctx, testPostgresImage,
		postgres.WithDatabase("payments"),
		postgres.WithUsername("payments"),
		postgres.WithPassword("payments-test-only"),
		postgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("start disposable PostgreSQL: %v", err)
	}
	databaseURL, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("get disposable PostgreSQL URL: %v", err)
	}

	if err := Migrate(ctx, databaseURL); err != nil {
		t.Fatalf("first migration run: %v", err)
	}
	if err := Migrate(ctx, databaseURL); err != nil {
		t.Fatalf("second migration run: %v", err)
	}

	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("create verification pool: %v", err)
	}
	defer pool.Close()

	var version int64
	var dirty bool
	if err := pool.QueryRow(ctx, `SELECT version, dirty FROM public.schema_migrations`).Scan(&version, &dirty); err != nil {
		t.Fatalf("read migration version: %v", err)
	}
	if version != 1 || dirty {
		t.Fatalf("migration state = (%d, %t), want (1, false)", version, dirty)
	}

	for _, table := range []string{
		"outbox_events", "processed_events", "idempotency_keys", "event_store",
		"projection_checkpoints", "users", "user_credentials", "refresh_tokens",
		"refresh_token_families", "user_crypto_keys", "payments", "payment_history", "notifications",
		"payment_provider_events", "lgpd_tombstones",
	} {
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, "public."+table).Scan(&exists); err != nil {
			t.Fatalf("check table %s: %v", table, err)
		}
		if !exists {
			t.Errorf("migration did not create table %s", table)
		}
	}

	var crossModuleForeignKeys int
	if err := pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_constraint c
		JOIN pg_class child ON child.oid = c.conrelid
		JOIN pg_class parent ON parent.oid = c.confrelid
		WHERE c.contype = 'f'
		  AND child.relnamespace = 'public'::regnamespace
		  AND parent.relnamespace = 'public'::regnamespace
		  AND child.relname IN ('users', 'user_credentials', 'refresh_tokens', 'payments', 'payment_history', 'notifications')
	`).Scan(&crossModuleForeignKeys); err != nil {
		t.Fatalf("check module foreign keys: %v", err)
	}
	if crossModuleForeignKeys != 0 {
		t.Fatalf("found %d module foreign keys, want none", crossModuleForeignKeys)
	}

	payload, err := json.Marshal(map[string]string{"userId": "00000000-0000-4000-8000-000000000001"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = pool.Exec(ctx, `
		INSERT INTO event_store (stream_type, stream_id, stream_version, event_id, event_type, schema_version, payload, occurred_at)
		VALUES ('User', '00000000-0000-4000-8000-000000000001', 1, '00000000-0000-4000-8000-000000000002', 'identity.user-registered', 1, $1, NOW())
	`, payload)
	if err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE event_store SET event_type = 'changed'`); err == nil {
		t.Fatal("event_store update unexpectedly succeeded")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM event_store`); err == nil {
		t.Fatal("event_store delete unexpectedly succeeded")
	}

	badMigration := fstest.MapFS{
		"migrations/000001_invalid.up.sql": {Data: []byte("CREATE TABL broken;")},
	}
	if err := migrateFSInSchema(databaseURL, badMigration, "migration_failure_test"); err == nil {
		t.Fatal("invalid migration unexpectedly succeeded")
	}
}
