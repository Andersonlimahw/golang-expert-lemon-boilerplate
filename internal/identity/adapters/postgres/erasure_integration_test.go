package postgres_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	identitypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
	privacydb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestUserErasureShredsEventsAndSanitizesDerivedDataIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	ctx := context.Background()
	keyBytes := make([]byte, 32)
	keyBytes[0] = 0x73
	keks, err := privacy.LoadKEKs(func(name string) string {
		if name == "LGPD_KEK_BASE64" {
			return base64.StdEncoding.EncodeToString(keyBytes)
		}
		return ""
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	protector, err := privacy.NewProtector(privacydb.NewKeys(keks), privacy.PlatformRegistrations()...)
	if err != nil {
		t.Fatal(err)
	}
	users := identitypg.NewUsers(pool, protector)
	families := identitypg.NewFamilies(pool, protector)
	user := createUser(t, users, "erase-"+id.NewUUID()+"@example.com")

	var beforeRaw []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM event_store WHERE stream_type = $1 AND stream_id = $2::uuid AND stream_version = 1`, domain.StreamUser, user.ID).
		Scan(&beforeRaw); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(beforeRaw, []byte(user.Email)) || bytes.Contains(beforeRaw, []byte(user.DisplayName)) {
		t.Fatalf("plaintext identity fields remain in immutable event payload: %s", beforeRaw)
	}
	openedBefore, err := protector.Reveal(ctx, pool, domain.EventUserRegistered, beforeRaw)
	if err != nil || !bytes.Contains(openedBefore, []byte(user.Email)) {
		t.Fatalf("protected event cannot be read before erasure: %s, %v", openedBefore, err)
	}

	now := time.Now().UTC()
	familyToken := "refresh-" + user.ID
	family := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), familyToken, now.Add(time.Hour), now)
	if err := families.Create(ctx, family); err != nil {
		t.Fatalf("create refresh family: %v", err)
	}
	paymentID := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO payments
		(id, user_id, amount, currency, description, status, created_at, updated_at, version, screening_reason, held_reason)
		VALUES ($1, $2, 19.90, 'BRL', 'private description', 'PENDING', $3, $3, 1, 'Fraud threshold exceeded', 'Provider unavailable')`, paymentID, uuid.MustParse(user.ID), now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO payment_history
		(payment_id, stream_version, event_type, status_after, actor_id, reason, occurred_at)
		VALUES ($1, 1, 'payments.payment-cancelled', 'CANCELLED', $2, 'private cancellation reason', $3)`, paymentID, user.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO notifications (id, user_id, payment_id, type, title, message, created_at)
		VALUES ($1, $2, $3, 'PAYMENT', 'Payment updated', 'private notification', $4)`, uuid.New(), uuid.MustParse(user.ID), paymentID, now); err != nil {
		t.Fatal(err)
	}
	outboxID := uuid.New()
	outboxPayload := json.RawMessage(`{"userId":"` + user.ID + `","email":"` + user.Email + `","displayName":"` + user.DisplayName + `","description":"private outbox description","reason":"private outbox reason"}`)
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, payload, occurred_at)
		VALUES ($1, 'Payment', $2, 'payments.payment-initiated', $3, $4)`, outboxID, paymentID, string(outboxPayload), now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO idempotency_keys (actor_id, operation, key, request_hash, status, response_body, expires_at)
		VALUES ($1, 'create-payment', 'erase-key', 'hash', 'completed', '{"email":"private response"}', $2)`, uuid.MustParse(user.ID), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	eventsBefore := eventStoreSnapshot(t, pool)

	if err := users.Anonymize(ctx, user.ID, user.ID, now); err != nil {
		t.Fatalf("anonymize: %v", err)
	}
	if err := users.Anonymize(ctx, user.ID, user.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("repeat anonymize: %v", err)
	}
	var afterRaw []byte
	if err := pool.QueryRow(ctx, `SELECT payload FROM event_store WHERE stream_type = $1 AND stream_id = $2::uuid AND stream_version = 1`, domain.StreamUser, user.ID).
		Scan(&afterRaw); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeRaw, afterRaw) {
		t.Fatalf("immutable event bytes changed during erasure\nbefore: %s\nafter:  %s", beforeRaw, afterRaw)
	}
	eventsAfter := eventStoreSnapshot(t, pool)
	if len(eventsAfter) != len(eventsBefore)+1 {
		t.Fatalf("event_store rows after erasure=%d, before=%d; want exactly one new event", len(eventsAfter), len(eventsBefore))
	}
	for i := range eventsBefore {
		if eventsBefore[i] != eventsAfter[i] {
			t.Fatalf("pre-existing event_store row %d changed: before=%+v after=%+v", i, eventsBefore[i], eventsAfter[i])
		}
	}
	var erasureEventPayload string
	if err := pool.QueryRow(ctx, `SELECT payload::text FROM event_store WHERE stream_type = $1 AND stream_id = $2::uuid AND event_type = $3`,
		domain.StreamUser, user.ID, domain.EventAnonymizationAsked).Scan(&erasureEventPayload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(erasureEventPayload, user.Email) || strings.Contains(erasureEventPayload, user.DisplayName) {
		t.Fatalf("erasure event contains personal data: %s", erasureEventPayload)
	}
	openedAfter, err := protector.Reveal(ctx, pool, domain.EventUserRegistered, afterRaw)
	if err != nil || bytes.Contains(openedAfter, []byte(user.Email)) || !bytes.Contains(openedAfter, []byte(privacy.Redacted)) {
		t.Fatalf("event after crypto-shredding = %s, %v", openedAfter, err)
	}

	var email, displayName string
	var enabled bool
	if err := pool.QueryRow(ctx, `SELECT email, display_name, enabled FROM users WHERE id = $1::uuid`, user.ID).
		Scan(&email, &displayName, &enabled); err != nil {
		t.Fatal(err)
	}
	if enabled || email == user.Email || displayName != privacy.Redacted {
		t.Fatalf("user projection after erasure email=%q display=%q enabled=%t", email, displayName, enabled)
	}
	var keySize, credentials, tombstones, idempotency int
	var destroyedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT octet_length(encrypted_data_key), destroyed_at FROM user_crypto_keys WHERE user_id = $1::uuid`, user.ID).
		Scan(&keySize, &destroyedAt); err != nil {
		t.Fatal(err)
	}
	for query, dest := range map[string]*int{
		`SELECT COUNT(*) FROM user_credentials WHERE user_id = $1::uuid`:  &credentials,
		`SELECT COUNT(*) FROM lgpd_tombstones WHERE user_id = $1::uuid`:   &tombstones,
		`SELECT COUNT(*) FROM idempotency_keys WHERE actor_id = $1::uuid`: &idempotency,
	} {
		if err := pool.QueryRow(ctx, query, user.ID).Scan(dest); err != nil {
			t.Fatal(err)
		}
	}
	if keySize != 0 || destroyedAt == nil || credentials != 0 || tombstones != 1 || idempotency != 0 {
		t.Fatalf("key size=%d destroyed=%t credentials=%d tombstones=%d idempotency=%d", keySize, destroyedAt != nil, credentials, tombstones, idempotency)
	}

	var description string
	var screening, held *string
	if err := pool.QueryRow(ctx, `SELECT description, screening_reason, held_reason FROM payments WHERE id = $1`, paymentID).
		Scan(&description, &screening, &held); err != nil {
		t.Fatal(err)
	}
	if description != privacy.Redacted || screening == nil || *screening != "Fraud threshold exceeded" || held == nil || *held != "Provider unavailable" {
		t.Fatalf("payment fields description=%q screening=%v held=%v", description, screening, held)
	}
	var actor, reason *string
	if err := pool.QueryRow(ctx, `SELECT actor_id, reason FROM payment_history WHERE payment_id = $1`, paymentID).
		Scan(&actor, &reason); err != nil {
		t.Fatal(err)
	}
	if actor == nil || *actor != user.ID || reason == nil || *reason != privacy.Redacted {
		t.Fatalf("payment history actor=%v reason=%v", actor, reason)
	}
	var notification string
	if err := pool.QueryRow(ctx, `SELECT message FROM notifications WHERE user_id = $1::uuid`, user.ID).Scan(&notification); err != nil {
		t.Fatal(err)
	}
	if notification != privacy.Redacted {
		t.Fatalf("notification message=%q", notification)
	}
	var outboxAfter string
	if err := pool.QueryRow(ctx, `SELECT payload::text FROM outbox_events WHERE id = $1`, outboxID).Scan(&outboxAfter); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{user.Email, user.DisplayName, "private outbox description", "private outbox reason"} {
		if strings.Contains(outboxAfter, private) {
			t.Fatalf("outbox still contains %q: %s", private, outboxAfter)
		}
	}

	newFamily := domain.StartFamily(id.NewUUID(), user.ID, id.NewUUID(), "new-token", now.Add(time.Hour), now)
	if err := families.Create(ctx, newFamily); !errors.Is(err, application.ErrUserNotFound) {
		t.Fatalf("family creation after erasure error=%v, want ErrUserNotFound", err)
	}
	if _, err := families.Rotate(ctx, familyToken, "rotated-token", id.NewUUID(), now.Add(2*time.Hour), now); !errors.Is(err, application.ErrUserNotFound) {
		t.Fatalf("token rotation after erasure error=%v, want ErrUserNotFound", err)
	}
}

type storedEventSnapshot struct {
	position      int64
	eventID       uuid.UUID
	payloadHash   string
	metadataHash  string
	eventType     string
	streamVersion int64
}

func eventStoreSnapshot(t *testing.T, pool *pgxpool.Pool) []storedEventSnapshot {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT global_position, event_id, md5(payload::text), md5(metadata::text), event_type, stream_version
		FROM event_store ORDER BY global_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []storedEventSnapshot
	for rows.Next() {
		var row storedEventSnapshot
		if err := rows.Scan(&row.position, &row.eventID, &row.payloadHash, &row.metadataHash, &row.eventType, &row.streamVersion); err != nil {
			t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
