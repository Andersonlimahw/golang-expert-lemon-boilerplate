package postgres

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testsupport"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var projectionEnv = testsupport.NewEnv(false)

func TestMain(m *testing.M) {
	code := m.Run()
	projectionEnv.Close()
	os.Exit(code)
}

func TestNotificationProjectionIsUserScopedAndRebuildableIntegration(t *testing.T) {
	pg, _ := projectionEnv.Get(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	registry := eventstore.NewRegistry()
	if err := RegisterEvents(registry); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(registry)
	userA, userB := uuid.New(), uuid.New()
	paymentA, paymentB := uuid.New(), uuid.New()
	notificationA, notificationB := uuid.New(), uuid.New()
	createdAt := time.Date(2026, 11, 29, 17, 0, 0, 0, time.UTC)
	for _, item := range []domain.NotificationRecorded{
		{NotificationID: notificationA.String(), UserID: userA.String(), PaymentID: paymentA.String(), SourceEventID: uuid.NewString(), Type: "PAYMENT_CREATED", Title: "Payment Received", Message: "synthetic A", CreatedAt: createdAt},
		{NotificationID: notificationB.String(), UserID: userB.String(), PaymentID: paymentB.String(), SourceEventID: uuid.NewString(), Type: "PAYMENT_COMPLETED", Title: "Payment Completed", Message: "synthetic B", CreatedAt: createdAt.Add(time.Second)},
	} {
		payload, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		streamID, _ := uuid.Parse(item.NotificationID)
		if err := postgres.WithTx(ctx, pg.Pool, func(tx pgx.Tx) error {
			_, err := store.Append(ctx, tx, domain.StreamTypeNotification, streamID, 0, []eventstore.NewEvent{{
				EventType: domain.EventNotificationRecorded, Payload: payload,
			}})
			return err
		}); err != nil {
			t.Fatalf("append notification %s: %v", streamID, err)
		}
	}
	runner, err := projection.NewRunner(pg.Pool, store, []projection.Projector{Projector{}}, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := runner.Poll(ctx, ProjectionName); err != nil || count != 2 {
		t.Fatalf("project notifications = %d, %v; want 2", count, err)
	}
	queries := NewQueries(pg.Pool)
	itemsA, err := queries.ListByUser(ctx, userA.String())
	if err != nil || len(itemsA) != 1 {
		t.Fatalf("user A notifications = %#v, %v; want 1", itemsA, err)
	}
	if itemsA[0].ID != notificationA.String() || itemsA[0].UserID != userA.String() || itemsA[0].PaymentID != paymentA.String() || itemsA[0].Message != "synthetic A" {
		t.Fatalf("user A notification = %+v", itemsA[0])
	}
	itemsB, err := queries.ListByUser(ctx, userB.String())
	if err != nil || len(itemsB) != 1 || itemsB[0].ID != notificationB.String() {
		t.Fatalf("user B notifications = %#v, %v; want only B", itemsB, err)
	}
	if _, err := pg.Pool.Exec(ctx, `INSERT INTO notifications (id, user_id, payment_id, type, title, message, created_at) VALUES ($1, $2, $3, 'STALE', 'stale', 'stale', $4)`, uuid.New(), userA, paymentA, createdAt.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := projection.Rebuild(ctx, pg.Pool, store, Projector{}, 1); err != nil {
		t.Fatalf("rebuild notifications: %v", err)
	}
	itemsA, err = queries.ListByUser(ctx, userA.String())
	if err != nil || len(itemsA) != 1 || itemsA[0].ID != notificationA.String() {
		t.Fatalf("user A notifications after rebuild = %#v, %v; stale data remained or valid data was lost", itemsA, err)
	}
	var notifications int
	if err := pg.Pool.QueryRow(ctx, `SELECT count(*) FROM notifications`).Scan(&notifications); err != nil {
		t.Fatal(err)
	}
	if notifications != 2 {
		t.Fatalf("notification rows after rebuild = %d, want 2", notifications)
	}
}
