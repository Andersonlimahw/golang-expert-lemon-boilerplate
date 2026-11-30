package eventstore_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
	privacydb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestPaymentSnapshotProtectsAndShredsPersonalFieldsIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	keyBytes := make([]byte, 32)
	keyBytes[0] = 0x19
	keks, err := privacy.LoadKEKs(func(name string) string {
		if name == "LGPD_KEK_BASE64" {
			return base64.StdEncoding.EncodeToString(keyBytes)
		}
		return ""
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	keyStore := privacydb.NewKeys(keks)
	protector, err := privacy.NewProtector(keyStore, privacy.PlatformRegistrations()...)
	if err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(eventstore.NewRegistry(), protector)
	ctx := context.Background()
	userID, paymentID := uuid.New(), uuid.New()
	state := json.RawMessage(`{"id":"` + paymentID.String() + `","userId":"` + userID.String() + `","description":"private snapshot description","screeningReason":"private screening reason","heldReason":"private hold reason"}`)
	snapshot := eventstore.Snapshot{
		StreamType: "Payment", StreamID: paymentID, StreamVersion: 1, SchemaVersion: 1, State: state,
	}
	if err := store.SaveSnapshot(ctx, pool, snapshot); err != nil {
		t.Fatal(err)
	}
	var before []byte
	if err := pool.QueryRow(ctx, `SELECT state FROM snapshots WHERE stream_type = 'Payment' AND stream_id = $1`, paymentID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(before, []byte("private snapshot")) || bytes.Contains(before, []byte("private screening")) || bytes.Contains(before, []byte("private hold")) {
		t.Fatalf("snapshot contains plaintext: %s", before)
	}
	loaded, found, err := store.LoadSnapshot(ctx, pool, "Payment", paymentID)
	if err != nil || !found || !bytes.Contains(loaded.State, []byte("private snapshot description")) {
		t.Fatalf("snapshot before erasure found=%t state=%s err=%v", found, loaded.State, err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyStore.Destroy(ctx, tx, userID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	loaded, found, err = store.LoadSnapshot(ctx, pool, "Payment", paymentID)
	if err != nil || !found || strings.Contains(string(loaded.State), "private ") || bytes.Count(loaded.State, []byte(privacy.Redacted)) != 3 {
		t.Fatalf("snapshot after erasure found=%t state=%s err=%v", found, loaded.State, err)
	}
	var after []byte
	if err := pool.QueryRow(ctx, `SELECT state FROM snapshots WHERE stream_type = 'Payment' AND stream_id = $1`, paymentID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("snapshot bytes changed after erasure\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestReadStreamRevealsProtectedFieldsInsideTransactionIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	keyBytes := make([]byte, 32)
	keyBytes[0] = 0x2a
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
	registry := eventstore.NewRegistry()
	const eventType = "payments.payment-initiated"
	if err := registry.Register(eventType, 1); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(registry, protector)
	ctx := context.Background()
	userID, paymentID := uuid.New(), uuid.New()
	payload := json.RawMessage(`{"userId":"` + userID.String() + `","description":"private tx read"}`)
	writeTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ctx, writeTx, "Payment", paymentID, 0, []eventstore.NewEvent{{EventType: eventType, Payload: payload}}); err != nil {
		_ = writeTx.Rollback(ctx)
		t.Fatalf("append protected event: %v", err)
	}
	if err := writeTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	readTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readTx.Rollback(ctx) }()
	events, err := store.ReadStream(ctx, readTx, "Payment", paymentID, 0)
	if err != nil || len(events) != 1 || !strings.Contains(string(events[0].Payload), "private tx read") {
		t.Fatalf("ReadStream in transaction events=%d payload=%s err=%v", len(events), payload, err)
	}
}
