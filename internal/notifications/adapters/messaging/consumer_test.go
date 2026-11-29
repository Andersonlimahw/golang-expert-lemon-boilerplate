package messagingadapter

import (
	"testing"
	"time"

	"github.com/google/uuid"

	sharedmessaging "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/messaging"
)

func TestNotificationForPaymentMessages(t *testing.T) {
	now := time.Date(2026, time.November, 29, 17, 0, 0, 0, time.UTC)
	sourceID := uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	cases := []struct {
		name      string
		eventType string
		body      string
		wantType  string
		wantTitle string
		wantText  string
	}{
		{
			name: "created", eventType: "PaymentCreated",
			body:     `{"paymentId":"11111111-1111-4111-8111-111111111111","userId":"22222222-2222-4222-8222-222222222222","amount":12.50,"currency":"BRL"}`,
			wantType: "PAYMENT_CREATED", wantTitle: "Payment Received",
			wantText: "A new payment of 12.50 BRL was successfully created.",
		},
		{
			name: "held", eventType: "PaymentHeldForReview",
			body:     `{"paymentId":"11111111-1111-4111-8111-111111111111","userId":"22222222-2222-4222-8222-222222222222","amount":12.50,"currency":"BRL"}`,
			wantType: "PAYMENT_HELD_FOR_REVIEW", wantTitle: "Payment under review",
			wantText: "A payment of 12.50 BRL is under review and was not approved.",
		},
		{
			name: "completed", eventType: "PaymentCompleted",
			body:     `{"paymentId":"11111111-1111-4111-8111-111111111111","userId":"22222222-2222-4222-8222-222222222222"}`,
			wantType: "PAYMENT_COMPLETED", wantTitle: "Payment Completed",
			wantText: "Payment 11111111-1111-4111-8111-111111111111 was completed.",
		},
		{
			name: "cancelled default reason", eventType: "PaymentCancelled",
			body:     `{"paymentId":"11111111-1111-4111-8111-111111111111","userId":"22222222-2222-4222-8222-222222222222"}`,
			wantType: "PAYMENT_CANCELLED", wantTitle: "Payment Cancelled",
			wantText: "Payment 11111111-1111-4111-8111-111111111111 was cancelled: no reason provided",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := notificationFor(sharedmessaging.Delivery{
				EventID: sourceID, EventType: tc.eventType, Body: []byte(tc.body),
			}, now)
			if err != nil {
				t.Fatalf("notificationFor() error = %v", err)
			}
			if got.Type != tc.wantType || got.Title != tc.wantTitle || got.Message != tc.wantText {
				t.Fatalf("notification = %#v", got)
			}
			if got.SourceEventID != sourceID.String() || !got.CreatedAt.Equal(now) {
				t.Fatalf("source/time = %q, %s", got.SourceEventID, got.CreatedAt)
			}
			if _, err := uuid.Parse(got.NotificationID); err != nil {
				t.Fatalf("notification id is invalid: %v", err)
			}
		})
	}
}

func TestNotificationForRejectsInvalidPaymentData(t *testing.T) {
	sourceID := uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	for _, body := range []string{
		`{"paymentId":"bad","userId":"22222222-2222-4222-8222-222222222222"}`,
		`{"paymentId":"11111111-1111-4111-8111-111111111111","userId":"22222222-2222-4222-8222-222222222222","amount":"oops","currency":"BRL"}`,
	} {
		if _, err := notificationFor(sharedmessaging.Delivery{
			EventID: sourceID, EventType: "PaymentCreated", Body: []byte(body),
		}, time.Now()); err == nil {
			t.Fatalf("notificationFor(%s) unexpectedly succeeded", body)
		}
	}
}
