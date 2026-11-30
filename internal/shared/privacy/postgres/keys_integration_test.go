package postgres_test

import (
	"context"
	"encoding/base64"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
	privacydb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestKeysAreWrappedAndDestroyIsATombstoneIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	ctx := context.Background()
	keyBytes := make([]byte, 32)
	keyBytes[0] = 0x42
	keks, err := privacy.LoadKEKs(func(name string) string {
		if name == "LGPD_KEK_BASE64" {
			return base64.StdEncoding.EncodeToString(keyBytes)
		}
		return ""
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	keys := privacydb.NewKeys(keks)
	userID := uuid.New()

	create, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dek, exists, err := keys.KeyForWrite(ctx, create, userID)
	if err != nil || !exists || len(dek) != 32 {
		t.Fatalf("KeyForWrite() exists=%t key length=%d err=%v", exists, len(dek), err)
	}
	if err := create.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var wrapped []byte
	var kekID, algorithm string
	if err := pool.QueryRow(ctx, `SELECT encrypted_data_key, kek_id, algorithm FROM user_crypto_keys WHERE user_id = $1`, userID).
		Scan(&wrapped, &kekID, &algorithm); err != nil {
		t.Fatal(err)
	}
	if len(wrapped) <= 32 || kekID != privacy.DefaultKEKID || algorithm != privacy.Algorithm {
		t.Fatalf("stored wrapper length=%d kekID=%q algorithm=%q", len(wrapped), kekID, algorithm)
	}
	readKey, exists, err := keys.KeyForRead(ctx, pool, userID)
	if err != nil || !exists || string(readKey) != string(dek) {
		t.Fatalf("KeyForRead() exists=%t key matched=%t err=%v", exists, string(readKey) == string(dek), err)
	}

	erasure, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Destroy(ctx, erasure, userID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := erasure.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := keys.KeyForRead(ctx, pool, userID); err != nil || exists {
		t.Fatalf("destroyed key read exists=%t err=%v", exists, err)
	}
	write, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if key, exists, err := keys.KeyForWrite(ctx, write, userID); err != nil || exists || key != nil {
		t.Fatalf("write after destroy key=%t exists=%t err=%v", key != nil, exists, err)
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var sealedSize int
	var destroyedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT octet_length(encrypted_data_key), destroyed_at FROM user_crypto_keys WHERE user_id = $1`, userID).
		Scan(&sealedSize, &destroyedAt); err != nil {
		t.Fatal(err)
	}
	if sealedSize != 0 || destroyedAt == nil {
		t.Fatalf("destroyed key row size=%d destroyed_at=%v", sealedSize, destroyedAt)
	}
}
