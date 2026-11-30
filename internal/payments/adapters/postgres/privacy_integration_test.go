package postgres_test

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
	privacydb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

func TestPaymentWriteRejectsDestroyedUserKeyIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	ctx := context.Background()
	keyBytes := make([]byte, 32)
	keyBytes[0] = 0x39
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
	userID := uuid.New()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := protector.Destroy(ctx, tx, userID, time.Now().UTC()); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("destroy user key: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	registry := eventstore.NewRegistry()
	if err := postgres.RegisterEvents(registry); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(registry, protector)
	money, err := domain.NewMoney("1.00", "BRL")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	payment, err := domain.Initiate(domain.PaymentID(uuid.NewString()), domain.UserID(userID.String()), money, "late private description", now)
	if err != nil {
		t.Fatal(err)
	}
	repository := postgres.NewRepository(pool, store)
	if err := repository.Save(ctx, payment); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("payment write after erasure error=%v, want ErrNotFound", err)
	}
}
