package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/testsupport"
)

var (
	alice    = application.Principal{UserID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Roles: []application.Role{application.RoleUser}}
	bob      = application.Principal{UserID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", Roles: []application.Role{application.RoleUser}}
	admin    = application.Principal{UserID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Roles: []application.Role{application.RoleAdmin}}
	reviewer = application.Principal{UserID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd", Roles: []application.Role{application.RoleFraudReviewer}}
	nobody   = application.Principal{UserID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}
)

var start = time.Date(2026, 11, 29, 12, 0, 0, 123456789, time.UTC)

type harness struct {
	clock     *testsupport.Clock
	payments  *testsupport.Payments
	idem      *testsupport.Idempotency
	screening *testsupport.Screening
	tx        *testsupport.Transactor

	create     *application.CreatePayment
	review     *application.ReviewPayment
	confirm    *application.ConfirmPayment
	cancel     *application.CancelPayment
	get        *application.GetPayment
	listMine   *application.ListMyPayments
	listReview *application.ListUnderReview
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		clock:     testsupport.NewClock(start),
		payments:  testsupport.NewPayments(),
		screening: testsupport.NewScreening(),
	}
	h.idem = testsupport.NewIdempotency(h.clock)
	h.tx = testsupport.NewTransactor(h.payments, h.idem)
	h.create = application.NewCreatePayment(application.CreatePaymentDeps{
		Payments: h.payments, Tx: h.tx, Screening: h.screening, Idempotency: h.idem,
		Clock: h.clock, IDs: &testsupport.IDs{},
	})
	lifecycle := application.LifecycleDeps{Payments: h.payments, Clock: h.clock}
	h.review = application.NewReviewPayment(lifecycle)
	h.confirm = application.NewConfirmPayment(lifecycle)
	h.cancel = application.NewCancelPayment(lifecycle)
	h.get = application.NewGetPayment(h.payments, nil)
	h.listMine = application.NewListMyPayments(h.payments)
	h.listReview = application.NewListUnderReview(h.payments)
	return h
}

func cmd(key, amount, currency, description string) application.CreatePaymentCommand {
	return application.CreatePaymentCommand{IdempotencyKey: key, Amount: amount, Currency: currency, Description: description}
}

// mustCreate creates a payment and advances the clock so createdAt differs.
func (h *harness) mustCreate(t *testing.T, principal application.Principal, key string) application.PaymentView {
	t.Helper()
	result, err := h.create.Execute(context.Background(), principal, cmd(key, "10.00", "BRL", "charge "+key))
	if err != nil {
		t.Fatalf("create %s: %v", key, err)
	}
	h.clock.Advance(time.Second)
	return result.Payment
}

func (h *harness) mustCreateHeld(t *testing.T, principal application.Principal, key string) application.PaymentView {
	t.Helper()
	h.screening.Set(domain.ScreeningNotAvailable("provider down"), nil)
	defer h.screening.Set(domain.ScreeningCleared(), nil)
	view := h.mustCreate(t, principal, key)
	if view.Status != domain.StatusUnderReview {
		t.Fatalf("held payment status = %s", view.Status)
	}
	return view
}

// sameView compares two views by their JSON body (Description is a pointer).
func sameView(a, b application.PaymentView) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}

func requireKind(t *testing.T, err, kind error, message string) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("error = %v (kind %v), want kind %v", err, domain.KindOf(err), kind)
	}
	if message != "" && err.Error() != message {
		t.Fatalf("error message = %q, want %q", err.Error(), message)
	}
}
