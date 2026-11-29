package postgres_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

// TestIdentityPostgresIntegration runs against a disposable PostgreSQL 16
// container migrated with the shared schema. It fails without Docker.
func TestIdentityPostgresIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	users := postgres.NewUsers(pool)
	families := postgres.NewFamilies(pool)

	t.Run("users persist with credentials and reject duplicates", func(t *testing.T) {
		ctx := context.Background()
		email := "user-" + id.NewUUID() + "@example.com"
		user := createUser(t, users, email)

		found, passwordHash, err := users.FindByEmail(ctx, email)
		if err != nil {
			t.Fatalf("find: %v", err)
		}
		if found.ID != user.ID || passwordHash != "hash" || len(found.Roles) != 1 || found.Roles[0] != domain.RoleUser {
			t.Fatalf("unexpected user: %+v", found)
		}
		exists, err := users.ExistsByEmail(ctx, email)
		if err != nil || !exists {
			t.Fatalf("exists = %t, %v", exists, err)
		}
		var normalized string
		var legacyHash *string
		if err := pool.QueryRow(ctx, `SELECT email_normalized, password_hash FROM users WHERE id = $1::uuid`, user.ID).
			Scan(&normalized, &legacyHash); err != nil {
			t.Fatal(err)
		}
		if normalized != email || legacyHash != nil {
			t.Fatalf("users row: email_normalized = %q, password_hash set = %t", normalized, legacyHash != nil)
		}
		assertEvents(t, pool, domain.StreamUser, user.ID, domain.EventUserRegistered)

		duplicate, err := domain.Create(id.NewUUID(), email, "Ada", time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		if err := users.Create(ctx, duplicate, "hash"); !errors.Is(err, application.ErrEmailTaken) {
			t.Fatalf("duplicate error = %v", err)
		}
		// The failed registration left neither projection rows nor events.
		assertEvents(t, pool, domain.StreamUser, duplicate.ID)
		if _, _, err := users.FindByEmail(ctx, "missing-"+email); !errors.Is(err, application.ErrUserNotFound) {
			t.Fatalf("missing error = %v", err)
		}
	})

	t.Run("rotation is durable and reuse revokes the family", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now().UTC()
		user := createUser(t, users, "family-"+id.NewUUID()+"@example.com")
		h1, h2, h3 := "h1-"+user.ID, "h2-"+user.ID, "h3-"+user.ID
		family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), h1, now.Add(time.Hour), now)
		if err := families.Create(ctx, family); err != nil {
			t.Fatalf("create family: %v", err)
		}
		rotated, err := families.Rotate(ctx, h1, h2, id.NewUUID(), now.Add(time.Hour), now)
		if err != nil {
			t.Fatalf("rotate: %v", err)
		}
		if rotated.Version != 3 {
			t.Fatalf("version = %d, want 3", rotated.Version)
		}

		if _, err := families.Rotate(ctx, h1, h3, id.NewUUID(), now.Add(time.Hour), now); !errors.Is(err, domain.ErrTokenRevoked) {
			t.Fatalf("reuse error = %v", err)
		}
		// The revocation was committed even though Rotate returned an error.
		loaded, err := families.FindByTokenHash(ctx, h2)
		if err != nil {
			t.Fatalf("find family: %v", err)
		}
		if !loaded.Revoked || !loaded.Tokens[h2].Revoked {
			t.Fatal("family or its live token was not revoked after reuse")
		}
		var reason string
		if err := pool.QueryRow(ctx, `SELECT revoked_reason FROM refresh_token_families WHERE id = $1::uuid`, family.ID).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if reason != "Refresh token reuse detected" {
			t.Fatalf("revoked_reason = %q", reason)
		}
		if _, err := families.Rotate(ctx, h2, h3, id.NewUUID(), now.Add(time.Hour), now); !errors.Is(err, domain.ErrFamilyRevoked) {
			t.Fatalf("rotated token after revocation error = %v", err)
		}
		assertEvents(t, pool, domain.StreamRefreshTokenFamily, family.ID,
			domain.EventFamilyStarted, domain.EventTokenRotated, domain.EventTokenRevoked, domain.EventFamilyRevoked)
	})

	t.Run("expired token is revoked alone", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now().UTC()
		user := createUser(t, users, "expired-"+id.NewUUID()+"@example.com")
		hash := "expired-" + user.ID
		family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), hash, now.Add(time.Minute), now)
		if err := families.Create(ctx, family); err != nil {
			t.Fatal(err)
		}
		later := now.Add(2 * time.Minute)
		if _, err := families.Rotate(ctx, hash, "next-"+user.ID, id.NewUUID(), later.Add(time.Hour), later); !errors.Is(err, domain.ErrTokenExpired) {
			t.Fatalf("expired error = %v", err)
		}
		loaded, err := families.FindByTokenHash(ctx, hash)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Revoked || !loaded.Tokens[hash].Revoked {
			t.Fatalf("family revoked = %t, token revoked = %t", loaded.Revoked, loaded.Tokens[hash].Revoked)
		}
		assertEvents(t, pool, domain.StreamRefreshTokenFamily, family.ID, domain.EventFamilyStarted, domain.EventTokenRevoked)
	})

	t.Run("concurrent rotation has exactly one winner", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now().UTC()
		user := createUser(t, users, "concurrent-"+id.NewUUID()+"@example.com")
		start := "concurrent-start-" + user.ID
		family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), start, now.Add(time.Hour), now)
		if err := families.Create(ctx, family); err != nil {
			t.Fatal(err)
		}

		const attempts = 3
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			success int
			denied  int
		)
		gate := make(chan struct{})
		for attempt := 0; attempt < attempts; attempt++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				_, err := families.Rotate(ctx, start, "concurrent-new-"+id.NewUUID(), id.NewUUID(), now.Add(time.Hour), now)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					success++
				case errors.Is(err, domain.ErrTokenRevoked), errors.Is(err, domain.ErrFamilyRevoked):
					denied++
				default:
					t.Errorf("unexpected rotation error: %v", err)
				}
			}()
		}
		close(gate)
		wg.Wait()
		if success != 1 || denied != attempts-1 {
			t.Fatalf("success = %d denied = %d, want exactly one winner", success, denied)
		}
		var familyRevoked int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM event_store
			WHERE stream_type = $1 AND stream_id = $2::uuid AND event_type = $3`,
			domain.StreamRefreshTokenFamily, family.ID, domain.EventFamilyRevoked).Scan(&familyRevoked); err != nil {
			t.Fatal(err)
		}
		if familyRevoked != 1 {
			t.Fatalf("family-revoked events = %d, want 1", familyRevoked)
		}
	})

	t.Run("logout revokes the family and is idempotent", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now().UTC()
		user := createUser(t, users, "logout-"+id.NewUUID()+"@example.com")
		hash := "logout-" + user.ID
		family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), hash, now.Add(time.Hour), now)
		if err := families.Create(ctx, family); err != nil {
			t.Fatal(err)
		}
		for attempt := 0; attempt < 2; attempt++ {
			if err := families.RevokeByTokenHash(ctx, hash, "User logout", now); err != nil {
				t.Fatalf("logout %d: %v", attempt, err)
			}
		}
		if err := families.RevokeByTokenHash(ctx, "unknown-hash", "User logout", now); err != nil {
			t.Fatalf("unknown token must be a no-op: %v", err)
		}
		assertEvents(t, pool, domain.StreamRefreshTokenFamily, family.ID, domain.EventFamilyStarted, domain.EventFamilyRevoked)
	})

	t.Run("event store rejects a stale expected version", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now().UTC()
		user := createUser(t, users, "stale-"+id.NewUUID()+"@example.com")
		family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), "stale-"+user.ID, now.Add(time.Hour), now)
		if err := families.Create(ctx, family); err != nil {
			t.Fatal(err)
		}
		// Re-creating the same stream expects version 0 but finds 1.
		again := domain.StartFamily(family.ID, user.ID, id.NewUUID(), "stale-2-"+user.ID, now.Add(time.Hour), now)
		if err := families.Create(ctx, again); !errors.Is(err, postgres.ErrStreamVersionConflict) {
			t.Fatalf("stale append error = %v", err)
		}
	})
}

func createUser(t *testing.T, users *postgres.Users, email string) *domain.User {
	t.Helper()
	user, err := domain.Create(id.NewUUID(), email, "Ada Lovelace", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := users.Create(context.Background(), user, "hash"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

// assertEvents checks the stream's event types in version order and that
// versions are contiguous from 1.
func assertEvents(t *testing.T, pool *pgxpool.Pool, streamType, streamID string, want ...string) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT stream_version, event_type FROM event_store
		WHERE stream_type = $1 AND stream_id = $2::uuid ORDER BY stream_version`, streamType, streamID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var version int64
		var eventType string
		if err := rows.Scan(&version, &eventType); err != nil {
			t.Fatal(err)
		}
		if version != int64(len(got)+1) {
			t.Fatalf("stream %s version %d is not contiguous", streamID, version)
		}
		got = append(got, eventType)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
}
