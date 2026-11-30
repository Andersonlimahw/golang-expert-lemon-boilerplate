package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	notificationpostgres "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/adapters/postgres"
	notificationdomain "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/maintenance"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestAsyncPaymentHistoryAndNotificationsHTTPIntegration(t *testing.T) {
	fraud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"outcome":"CLEAR"}`))
	}))
	t.Cleanup(fraud.Close)
	api, pool, _, _ := newPaymentsTestAPIWithFraudURL(t, fraud.URL)
	ownerIP, otherIP := uniqueIP(), uniqueIP()
	ownerToken, _ := api.mustLogin(ownerIP, uniqueEmail("ProjectionOwner"))
	otherEmail := uniqueEmail("ProjectionOther")
	otherToken, _ := api.mustLogin(otherIP, otherEmail)
	created := api.call(http.MethodPost, "/api/v1/payments", ownerIP,
		`{"amount":10.25,"currency":"BRL","description":"projection test"}`,
		"Authorization", "Bearer "+ownerToken, "Idempotency-Key", "projection-http-test")
	if created.code != http.StatusCreated {
		t.Fatalf("create payment = %d %v", created.code, created.body)
	}
	paymentID := created.body["id"].(string)
	ownerID := created.body["userId"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var otherID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users WHERE email_normalized = lower($1)`, otherEmail).Scan(&otherID); err != nil {
		t.Fatalf("read other test user id: %v", err)
	}
	store, err := newEventStore()
	if err != nil {
		t.Fatal(err)
	}
	notifications := []notificationdomain.NotificationRecorded{
		{NotificationID: uuid.NewString(), UserID: ownerID, PaymentID: paymentID, SourceEventID: uuid.NewString(), Type: "PAYMENT_CREATED", Title: "Owner notification", Message: "synthetic owner", CreatedAt: time.Now().UTC()},
		{NotificationID: uuid.NewString(), UserID: otherID, PaymentID: paymentID, SourceEventID: uuid.NewString(), Type: "PAYMENT_CREATED", Title: "Other notification", Message: "synthetic other", CreatedAt: time.Now().UTC().Add(time.Second)},
	}
	for _, event := range notifications {
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		streamID, err := uuid.Parse(event.NotificationID)
		if err != nil {
			t.Fatal(err)
		}
		if err := postgres.WithTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.Append(ctx, tx, notificationdomain.StreamTypeNotification, streamID, 0, []eventstore.NewEvent{{
				EventType: notificationdomain.EventNotificationRecorded, Payload: payload,
			}})
			return err
		}); err != nil {
			t.Fatalf("append notification for %s: %v", event.UserID, err)
		}
	}
	runner, err := projection.NewRunner(pool, store, []projection.Projector{paypg.HistoryProjector{}, notificationpostgres.Projector{}}, 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := runner.Poll(ctx, paypg.ProjectionHistory); err != nil || count != 2 {
		t.Fatalf("project payment history = %d, %v; want initiated and provider-intent events", count, err)
	}
	if count, err := runner.Poll(ctx, "notifications"); err != nil || count != 2 {
		t.Fatalf("project notifications = %d, %v; want 2", count, err)
	}

	history := api.call(http.MethodGet, "/api/v1/payments/"+paymentID+"/history?page=0&size=1", ownerIP, "", "Authorization", "Bearer "+ownerToken)
	if history.code != http.StatusOK || history.body["totalElements"] != float64(2) || history.body["totalPages"] != float64(2) || history.body["sort"] != "streamVersion,asc" {
		t.Fatalf("payment history page = %d %v", history.code, history.body)
	}
	if items, ok := history.body["items"].([]any); !ok || len(items) != 1 {
		t.Fatalf("payment history items = %#v, want one paged event", history.body["items"])
	}
	hidden := api.call(http.MethodGet, "/api/v1/payments/"+paymentID+"/history", otherIP, "", "Authorization", "Bearer "+otherToken)
	if hidden.code != http.StatusNotFound {
		t.Fatalf("other owner's history = %d %v, want 404", hidden.code, hidden.body)
	}
	ownerItems := notificationArray(t, api, ownerIP, ownerToken)
	otherItems := notificationArray(t, api, otherIP, otherToken)
	if len(ownerItems) != 1 || ownerItems[0]["userId"] != ownerID || ownerItems[0]["title"] != "Owner notification" {
		t.Fatalf("owner notifications = %#v", ownerItems)
	}
	if len(otherItems) != 1 || otherItems[0]["userId"] != otherID || otherItems[0]["title"] != "Other notification" {
		t.Fatalf("other notifications = %#v", otherItems)
	}

	t.Setenv("DATABASE_URL", pool.Config().ConnConfig.ConnString())
	serving, err := maintenance.AcquireServing(ctx, pool)
	if err != nil {
		t.Fatalf("acquire serving guard for rebuild exclusion: %v", err)
	}
	if err := rebuildProjection("notifications"); !errors.Is(err, maintenance.ErrServingInstances) {
		t.Fatalf("rebuild while serving = %v, want ErrServingInstances", err)
	}
	if err := serving.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rebuildProjection("notifications"); err != nil {
		t.Fatalf("rebuild notification projection from CLI path: %v", err)
	}
	ownerItems = notificationArray(t, api, ownerIP, ownerToken)
	if len(ownerItems) != 1 || ownerItems[0]["userId"] != ownerID || ownerItems[0]["title"] != "Owner notification" {
		t.Fatalf("owner notifications after CLI rebuild = %#v", ownerItems)
	}
}

func notificationArray(t *testing.T, api *api, clientIP, token string) []map[string]any {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/notifications", nil)
	request.RemoteAddr = clientIP + ":40000"
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	api.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/notifications = %d %s", recorder.Code, recorder.Body.String())
	}
	var items []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode notifications response %q: %v", recorder.Body.String(), err)
	}
	return items
}
