package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	pgxdriver "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Migrate applies every pending embedded migration. It is safe to run on an
// already-current schema and never includes DATABASE_URL in its errors.
func Migrate(ctx context.Context, databaseURL string) (result error) {
	if strings.TrimSpace(databaseURL) == "" {
		return errors.New("DATABASE_URL is required")
	}
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return errors.New("could not open PostgreSQL migration connection")
	}
	defer func() {
		if err := db.Close(); err != nil && result == nil {
			result = errors.New("could not close PostgreSQL migration connection")
		}
	}()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		return errors.New("PostgreSQL is unavailable for migration")
	}
	return migrateFS(databaseURL, migrationFiles)
}

func migrateFS(databaseURL string, files fs.FS) error {
	return migrateFSInSchema(databaseURL, files, "public")
}

func migrateFSInSchema(databaseURL string, files fs.FS, schema string) error {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return errors.New("could not open PostgreSQL migration connection")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	driver, err := pgxdriver.WithInstance(db, &pgxdriver.Config{
		MigrationsTable: "schema_migrations",
		SchemaName:      schema,
		// Each file runs as one simple-protocol Exec. The multi-statement
		// splitter cuts on every ';' and would break plpgsql $$ bodies.
		StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		_ = db.Close()
		return errors.New("could not configure PostgreSQL migration driver")
	}
	source, err := iofs.New(files, "migrations")
	if err != nil {
		_ = driver.Close()
		return errors.New("could not load embedded database migrations")
	}
	instance, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		_ = source.Close()
		_ = driver.Close()
		return errors.New("could not initialize database migrations")
	}
	defer func() {
		_, _ = instance.Close()
	}()

	if err := instance.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("database migration failed: %s", redact(err.Error(), databaseURL))
	}
	return nil
}

// redact removes the DSN and its password from driver error text so migration
// failures stay diagnosable without leaking credentials.
func redact(message, databaseURL string) string {
	if databaseURL != "" {
		message = strings.ReplaceAll(message, databaseURL, "[DATABASE_URL]")
		if parsed, err := url.Parse(databaseURL); err == nil && parsed.User != nil {
			if password, ok := parsed.User.Password(); ok && password != "" {
				message = strings.ReplaceAll(message, password, "[REDACTED]")
			}
		}
	}
	return message
}
