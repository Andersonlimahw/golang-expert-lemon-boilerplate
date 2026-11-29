package domain

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

const (
	owner    UserID    = "11111111-1111-4111-8111-111111111111"
	reviewer UserID    = "22222222-2222-4222-8222-222222222222"
	pid      PaymentID = "33333333-3333-4333-8333-333333333333"
)

var t0 = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func mustMoney(t *testing.T) Money {
	t.Helper()
	money, err := NewMoney("18.00", "BRL")
	if err != nil {
		t.Fatal(err)
	}
	return money
}

// paymentIn builds a committed payment in the requested status.
func paymentIn(t *testing.T, status Status) *Payment {
	t.Helper()
	var (
		payment *Payment
		err     error
	)
	switch status {
	case StatusPending, StatusCompleted:
		payment, err = Initiate(pid, owner, mustMoney(t), "desc", t0)
	default:
		payment, err = HoldForReview(pid, owner, mustMoney(t), "desc", "provider down", t0)
	}
	if err != nil {
		t.Fatal(err)
	}
	switch status {
	case StatusCompleted:
		err = payment.Complete(t0.Add(time.Minute))
	case StatusCancelled:
		err = payment.Cancel("bye", t0.Add(time.Minute))
	}
	if err != nil {
		t.Fatal(err)
	}
	payment.MarkCommitted()
	if payment.Status() != status {
		t.Fatalf("setup status = %s, want %s", payment.Status(), status)
	}
	return payment
}

func TestCreation(t *testing.T) {
	pending, err := Initiate(pid, owner, mustMoney(t), "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Status() != StatusPending || pending.Version() != 1 || pending.ExpectedVersion() != 0 ||
		pending.ProjectionVersion() != 0 || !pending.CreatedAt().Equal(t0) || !pending.UpdatedAt().Equal(t0) {
		t.Fatalf("unexpected pending payment state: %+v", pending)
	}
	assertEvents(t, pending, EventPaymentInitiated)

	held, err := HoldForReview(pid, owner, mustMoney(t), "", "", t0)
	if err != nil {
		t.Fatal(err)
	}
	if held.Status() != StatusUnderReview || held.HeldReason() != DefaultScreeningUnavailableReason ||
		held.ScreeningReason() != DefaultScreeningUnavailableReason {
		t.Fatalf("unexpected held payment: status=%s reason=%q", held.Status(), held.HeldReason())
	}
	assertEvents(t, held, EventPaymentHeldForReview)

	invalid := []struct {
		name string
		run  func() error
	}{
		{"missing id", func() error { _, err := Initiate("", owner, mustMoney(t), "", t0); return err }},
		{"missing user", func() error { _, err := Initiate(pid, "", mustMoney(t), "", t0); return err }},
		{"zero money", func() error { _, err := Initiate(pid, owner, Money{}, "", t0); return err }},
		{"zero time", func() error {
			_, err := HoldForReview(pid, owner, mustMoney(t), "", "r", time.Time{})
			return err
		}},
		{"long description", func() error {
			_, err := Initiate(pid, owner, mustMoney(t), string(make([]byte, 256)), t0)
			return err
		}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); !errors.Is(err, ErrValidation) {
				t.Fatalf("error = %v, want validation", err)
			}
		})
	}
}

func assertEvents(t *testing.T, payment *Payment, names ...string) {
	t.Helper()
	events := payment.Uncommitted()
	if len(events) != len(names) {
		t.Fatalf("uncommitted events = %d, want %d", len(events), len(names))
	}
	for i, event := range events {
		if event.EventName() != names[i] || event.SchemaVersion() != 1 || event.AggregateID() != payment.ID() {
			t.Fatalf("event %d = %s v%d for %s, want %s v1", i, event.EventName(), event.SchemaVersion(), event.AggregateID(), names[i])
		}
	}
}

func TestTransitions(t *testing.T) {
	at := t0.Add(time.Hour)
	type op struct {
		name string
		run  func(p *Payment) error
	}
	approve := op{"approve", func(p *Payment) error { return p.Review(reviewer, ReviewApprove, at) }}
	reject := op{"reject", func(p *Payment) error { return p.Review(reviewer, ReviewReject, at) }}
	complete := op{"complete", func(p *Payment) error { return p.Complete(at) }}
	cancel := op{"cancel", func(p *Payment) error { return p.Cancel(DefaultCancellationReason, at) }}
	intent := op{"intent", func(p *Payment) error { return p.RecordProviderIntent("stripe", "pi_1", at) }}

	tests := []struct {
		from       Status
		op         op
		wantStatus Status
		wantEvent  string
		wantKind   error
		wantMsg    string
	}{
		{StatusUnderReview, approve, StatusPending, EventPaymentReleasedFromReview, nil, ""},
		{StatusUnderReview, reject, StatusCancelled, EventPaymentRejectedInReview, nil, ""},
		{StatusUnderReview, cancel, StatusCancelled, EventPaymentCancelled, nil, ""},
		{StatusUnderReview, complete, "", "", ErrInvalidState, "Cannot complete payment in status: UNDER_REVIEW"},
		{StatusUnderReview, intent, "", "", ErrInvalidState, "Cannot open a provider intent for a payment in status: UNDER_REVIEW"},
		{StatusPending, complete, StatusCompleted, EventPaymentCompleted, nil, ""},
		{StatusPending, cancel, StatusCancelled, EventPaymentCancelled, nil, ""},
		{StatusPending, intent, StatusPending, EventPaymentProviderIntentCreated, nil, ""},
		{StatusPending, approve, "", "", ErrInvalidState, "Cannot review payment in status: PENDING"},
		{StatusPending, reject, "", "", ErrInvalidState, "Cannot review payment in status: PENDING"},
		{StatusCompleted, complete, "", "", ErrInvalidState, "Cannot complete payment in status: COMPLETED"},
		{StatusCompleted, cancel, "", "", ErrInvalidState, "Cannot cancel payment in status: COMPLETED"},
		{StatusCompleted, approve, "", "", ErrInvalidState, "Cannot review payment in status: COMPLETED"},
		{StatusCompleted, intent, "", "", ErrInvalidState, "Cannot open a provider intent for a payment in status: COMPLETED"},
		{StatusCancelled, complete, "", "", ErrInvalidState, "Cannot complete payment in status: CANCELLED"},
		{StatusCancelled, cancel, "", "", ErrInvalidState, "Cannot cancel payment in status: CANCELLED"},
		{StatusCancelled, reject, "", "", ErrInvalidState, "Cannot review payment in status: CANCELLED"},
	}
	for _, tc := range tests {
		t.Run(string(tc.from)+"/"+tc.op.name, func(t *testing.T) {
			payment := paymentIn(t, tc.from)
			before := payment.Version()
			err := tc.op.run(payment)
			if tc.wantKind != nil {
				if !errors.Is(err, tc.wantKind) || err.Error() != tc.wantMsg {
					t.Fatalf("error = %v, want %v %q", err, tc.wantKind, tc.wantMsg)
				}
				if payment.Status() != tc.from || payment.Version() != before || len(payment.Uncommitted()) != 0 {
					t.Fatal("a rejected command must not change state or raise events")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if payment.Status() != tc.wantStatus || payment.Version() != before+1 || payment.ExpectedVersion() != before {
				t.Fatalf("status=%s version=%d expected=%d", payment.Status(), payment.Version(), payment.ExpectedVersion())
			}
			if !payment.UpdatedAt().Equal(at) {
				t.Fatalf("updatedAt = %s, want %s", payment.UpdatedAt(), at)
			}
			assertEvents(t, payment, tc.wantEvent)
		})
	}
}

func TestReviewDetails(t *testing.T) {
	at := t0.Add(time.Hour)
	t.Run("owner cannot review own payment", func(t *testing.T) {
		for _, decision := range []ReviewDecision{ReviewApprove, ReviewReject} {
			payment := paymentIn(t, StatusUnderReview)
			err := payment.Review(owner, decision, at)
			if !errors.Is(err, ErrForbidden) || err.Error() != "The payment owner cannot review their own payment" {
				t.Fatalf("%s by owner: %v", decision, err)
			}
		}
	})
	t.Run("status is checked before ownership", func(t *testing.T) {
		err := paymentIn(t, StatusPending).Review(owner, ReviewApprove, at)
		if !errors.Is(err, ErrInvalidState) {
			t.Fatalf("error = %v, want invalid state", err)
		}
	})
	t.Run("reviewer required", func(t *testing.T) {
		err := paymentIn(t, StatusUnderReview).Review("", ReviewApprove, at)
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("unknown decision", func(t *testing.T) {
		err := paymentIn(t, StatusUnderReview).Review(reviewer, "MAYBE", at)
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("release clears screening reason but keeps held reason", func(t *testing.T) {
		payment := paymentIn(t, StatusUnderReview)
		if err := payment.ReleaseFromReview(reviewer, at); err != nil {
			t.Fatal(err)
		}
		if payment.ScreeningReason() != "" || payment.HeldReason() != "provider down" ||
			payment.ReviewerID() != reviewer || !payment.ReviewedAt().Equal(at) {
			t.Fatalf("release audit fields wrong: %q %q %s %s", payment.ScreeningReason(), payment.HeldReason(), payment.ReviewerID(), payment.ReviewedAt())
		}
		if err := payment.Complete(at.Add(time.Second)); err != nil {
			t.Fatalf("released payment must be confirmable: %v", err)
		}
	})
	t.Run("reject records reviewer reason", func(t *testing.T) {
		payment := paymentIn(t, StatusUnderReview)
		if err := payment.Review(reviewer, ReviewReject, at); err != nil {
			t.Fatal(err)
		}
		event := payment.Uncommitted()[0].(PaymentRejectedInReview)
		if event.Reason != ReviewRejectionReason || event.ReviewerID != reviewer {
			t.Fatalf("reject event = %+v", event)
		}
	})
	t.Run("zero time rejected", func(t *testing.T) {
		if err := paymentIn(t, StatusPending).Complete(time.Time{}); !errors.Is(err, ErrValidation) {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestParseReviewDecision(t *testing.T) {
	for raw, ok := range map[string]bool{"APPROVE": true, "REJECT": true, "approve": false, "Approve": false, "": false, " APPROVE": false} {
		_, err := ParseReviewDecision(raw)
		if ok != (err == nil) {
			t.Fatalf("ParseReviewDecision(%q) error = %v", raw, err)
		}
	}
}

func TestProviderIntentOnlyOnce(t *testing.T) {
	payment := paymentIn(t, StatusPending)
	if err := payment.RecordProviderIntent(" ", "ref", t0); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("blank provider error = %v", err)
	}
	if err := payment.RecordProviderIntent("stripe", "pi_1", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if payment.Provider() != "stripe" || payment.ProviderReference() != "pi_1" {
		t.Fatal("intent not recorded")
	}
	err := payment.RecordProviderIntent("stripe", "pi_2", t0.Add(2*time.Second))
	if !errors.Is(err, ErrInvalidState) || err.Error() != "Payment already has a provider intent" {
		t.Fatalf("second intent error = %v", err)
	}
}

func TestRehydrateMatchesLiveAggregate(t *testing.T) {
	live, err := HoldForReview(pid, owner, mustMoney(t), "desc", "provider down", t0)
	if err != nil {
		t.Fatal(err)
	}
	steps := []func() error{
		func() error { return live.ReleaseFromReview(reviewer, t0.Add(time.Minute)) },
		func() error { return live.RecordProviderIntent("stripe", "pi_1", t0.Add(2*time.Minute)) },
		func() error { return live.Complete(t0.Add(3 * time.Minute)) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	history := live.Uncommitted()
	live.MarkCommitted()

	rebuilt, err := Rehydrate(history)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(live, rebuilt) {
		t.Fatalf("rehydrated payment differs:\nlive:    %+v\nrebuilt: %+v", live, rebuilt)
	}
	if rebuilt.Version() != 4 || rebuilt.ExpectedVersion() != 4 || len(rebuilt.Uncommitted()) != 0 {
		t.Fatalf("rebuilt version=%d expected=%d", rebuilt.Version(), rebuilt.ExpectedVersion())
	}
}

func TestRehydrateRejectsBrokenHistory(t *testing.T) {
	initiated := PaymentInitiated{PaymentID: pid, UserID: owner, Amount: "1.00", Currency: "BRL", At: t0}
	completed := PaymentCompleted{PaymentID: pid, UserID: owner, At: t0}
	tests := map[string][]Event{
		"empty":               nil,
		"nil event":           {initiated, nil},
		"starts mid-stream":   {completed},
		"double creation":     {initiated, initiated},
		"other aggregate":     {initiated, PaymentCompleted{PaymentID: "other", UserID: owner, At: t0}},
		"corrupt money":       {PaymentInitiated{PaymentID: pid, UserID: owner, Amount: "-1", Currency: "BRL", At: t0}},
		"corrupt held money":  {PaymentHeldForReview{PaymentID: pid, UserID: owner, Amount: "1.00", Currency: "B", At: t0}},
		"held after creation": {initiated, PaymentHeldForReview{PaymentID: pid, UserID: owner, Amount: "1.00", Currency: "BRL", At: t0}},
	}
	for name, history := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Rehydrate(history); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	payment := paymentIn(t, StatusUnderReview)
	if err := payment.ReleaseFromReview(reviewer, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := payment.TakeSnapshot(); err == nil {
		t.Fatal("snapshot with uncommitted events must fail")
	}
	payment.MarkCommitted()
	snapshot, err := payment.TakeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.SchemaVersion != SnapshotSchemaVersion || snapshot.StreamVersion != 2 {
		t.Fatalf("snapshot header = %+v", snapshot)
	}

	tail := []Event{PaymentCompleted{PaymentID: pid, UserID: owner, At: t0.Add(2 * time.Minute)}}
	restored, err := RestoreFromSnapshot(snapshot, tail)
	if err != nil {
		t.Fatal(err)
	}
	if err := payment.Complete(t0.Add(2 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	payment.MarkCommitted()
	if !reflect.DeepEqual(payment, restored) {
		t.Fatalf("restored differs:\nlive:     %+v\nrestored: %+v", payment, restored)
	}

	incompatible := snapshot
	incompatible.SchemaVersion = 2
	if _, err := RestoreFromSnapshot(incompatible, nil); !errors.Is(err, ErrIncompatibleSnapshot) {
		t.Fatalf("schema mismatch error = %v", err)
	}
	corrupt := snapshot
	corrupt.State.Amount = "0"
	if _, err := RestoreFromSnapshot(corrupt, nil); !errors.Is(err, ErrIncompatibleSnapshot) {
		t.Fatalf("corrupt state error = %v", err)
	}
	if _, err := (&Payment{}).TakeSnapshot(); err == nil {
		t.Fatal("empty payment snapshot must fail")
	}
}
