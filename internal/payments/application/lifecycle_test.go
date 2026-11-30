package application_test

import (
	"context"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/testsupport"
)

func TestReview(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name       string
		principal  application.Principal
		held       bool
		decision   string
		missing    bool
		wantStatus domain.Status
		wantKind   error
		wantMsg    string
	}{
		{name: "admin approves", principal: admin, held: true, decision: "APPROVE", wantStatus: domain.StatusPending},
		{name: "reviewer rejects", principal: reviewer, held: true, decision: "REJECT", wantStatus: domain.StatusCancelled},
		{name: "user cannot review", principal: bob, held: true, decision: "APPROVE", wantKind: domain.ErrForbidden},
		{name: "owner with USER role cannot review", principal: alice, held: true, decision: "APPROVE", wantKind: domain.ErrForbidden},
		{name: "no role cannot review", principal: nobody, held: true, decision: "APPROVE", wantKind: domain.ErrForbidden},
		{name: "decision is case-sensitive", principal: admin, held: true, decision: "approve", wantKind: domain.ErrValidation},
		{name: "pending is not reviewable", principal: admin, decision: "APPROVE", wantKind: domain.ErrInvalidState, wantMsg: "Cannot review payment in status: PENDING"},
		{name: "unknown payment", principal: admin, decision: "APPROVE", missing: true, wantKind: domain.ErrNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var view application.PaymentView
			if tc.held {
				view = h.mustCreateHeld(t, alice, "k")
			} else {
				view = h.mustCreate(t, alice, "k")
			}
			id := view.ID
			if tc.missing {
				id = "99999999-9999-4999-8999-999999999999"
			}
			got, err := h.review.Execute(ctx, tc.principal, id, tc.decision)
			if tc.wantKind != nil {
				requireKind(t, err, tc.wantKind, tc.wantMsg)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != tc.wantStatus || got.Version != 1 {
				t.Fatalf("view = %+v", got)
			}
			stored, _ := h.get.Execute(ctx, alice, id)
			if !sameView(stored, got) {
				t.Fatalf("projection %+v != result %+v", stored, got)
			}
		})
	}
}

func TestReviewerCannotReviewOwnPayment(t *testing.T) {
	ctx := context.Background()
	for _, principal := range []application.Principal{admin, {UserID: "ffffffff-ffff-4fff-8fff-ffffffffffff",
		Roles: []application.Role{application.RoleUser, application.RoleFraudReviewer}}} {
		h := newHarness(t)
		creator := principal
		if !creator.HasAnyRole(application.RoleUser, application.RoleAdmin) {
			t.Fatal("test principal must be able to create")
		}
		view := h.mustCreateHeld(t, creator, "own")
		for _, decision := range []string{"APPROVE", "REJECT"} {
			_, err := h.review.Execute(ctx, principal, view.ID, decision)
			requireKind(t, err, domain.ErrForbidden, "The payment owner cannot review their own payment")
		}
	}
}

func TestConfirm(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	pending := h.mustCreate(t, alice, "pending")
	held := h.mustCreateHeld(t, alice, "held")

	for _, principal := range []application.Principal{bob, admin} {
		_, err := h.confirm.Execute(ctx, principal, pending.ID)
		requireKind(t, err, domain.ErrNotFound, "Payment not found with id: "+string(pending.ID))
	}
	_, err := h.confirm.Execute(ctx, reviewer, pending.ID)
	requireKind(t, err, domain.ErrForbidden, "")

	_, err = h.confirm.Execute(ctx, alice, held.ID)
	requireKind(t, err, domain.ErrInvalidState, "Cannot complete payment in status: UNDER_REVIEW")

	confirmed, err := h.confirm.Execute(ctx, alice, pending.ID)
	if err != nil || confirmed.Status != domain.StatusCompleted || confirmed.Version != 1 {
		t.Fatalf("confirm = %+v, %v", confirmed, err)
	}
	_, err = h.confirm.Execute(ctx, alice, pending.ID)
	requireKind(t, err, domain.ErrInvalidState, "Cannot complete payment in status: COMPLETED")

	_, err = h.confirm.Execute(ctx, alice, "99999999-9999-4999-8999-999999999999")
	requireKind(t, err, domain.ErrNotFound, "")
}

func TestCancel(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	pending := h.mustCreate(t, alice, "pending")
	held := h.mustCreateHeld(t, alice, "held")
	other := h.mustCreate(t, alice, "other")

	_, err := h.cancel.Execute(ctx, bob, pending.ID, "")
	requireKind(t, err, domain.ErrNotFound, "")
	_, err = h.cancel.Execute(ctx, admin, pending.ID, "")
	requireKind(t, err, domain.ErrNotFound, "")

	for _, tc := range []struct {
		id         domain.PaymentID
		reason     string
		wantReason string
	}{
		{pending.ID, "", domain.DefaultCancellationReason},
		{held.ID, "  ", domain.DefaultCancellationReason},
		{other.ID, "changed my mind", "changed my mind"},
	} {
		view, err := h.cancel.Execute(ctx, alice, tc.id, tc.reason)
		if err != nil || view.Status != domain.StatusCancelled {
			t.Fatalf("cancel %s = %+v, %v", tc.id, view, err)
		}
		records := h.payments.StreamRecords(tc.id)
		last, err := domain.UnmarshalEvent(records[len(records)-1])
		if err != nil {
			t.Fatal(err)
		}
		if cancelled := last.(domain.PaymentCancelled); cancelled.Reason != tc.wantReason {
			t.Fatalf("reason = %q, want %q", cancelled.Reason, tc.wantReason)
		}
	}
	_, err = h.cancel.Execute(ctx, alice, pending.ID, "")
	requireKind(t, err, domain.ErrInvalidState, "Cannot cancel payment in status: CANCELLED")

	completed := h.mustCreate(t, alice, "done")
	if _, err := h.confirm.Execute(ctx, alice, completed.ID); err != nil {
		t.Fatal(err)
	}
	_, err = h.cancel.Execute(ctx, alice, completed.ID, "")
	requireKind(t, err, domain.ErrInvalidState, "Cannot cancel payment in status: COMPLETED")
}

func TestConcurrentWritesConflictOnExpectedVersion(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	view := h.mustCreate(t, alice, "race")
	first, err := h.payments.Load(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.payments.Load(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Complete(start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := second.Cancel(domain.DefaultCancellationReason, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := h.payments.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	requireKind(t, h.payments.Save(ctx, second), domain.ErrConflict, "")
	if names := h.payments.StreamNames(view.ID); len(names) != 2 || names[1] != domain.EventPaymentCompleted {
		t.Fatalf("stream = %v", names)
	}
}

func TestStoredStreamRebuildsTheProjection(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	held := h.mustCreateHeld(t, alice, "audit")
	if _, err := h.review.Execute(ctx, reviewer, held.ID, "APPROVE"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.confirm.Execute(ctx, alice, held.ID); err != nil {
		t.Fatal(err)
	}
	want := []string{domain.EventPaymentHeldForReview, domain.EventPaymentReleasedFromReview, domain.EventPaymentCompleted}
	names := h.payments.StreamNames(held.ID)
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("stream = %v, want %v", names, want)
		}
	}
	rebuilt, err := h.payments.Load(ctx, held.ID)
	if err != nil {
		t.Fatal(err)
	}
	projection, _ := h.get.Execute(ctx, alice, held.ID)
	if !sameView(application.ViewOf(rebuilt), projection) || projection.Version != 2 {
		t.Fatalf("rebuilt %+v vs projection %+v", application.ViewOf(rebuilt), projection)
	}
	if rebuilt.ReviewerID() != reviewer.UserID || rebuilt.HeldReason() != "provider down" {
		t.Fatal("audit fields lost in the stream")
	}
}

func TestConstructorsRequireDependencies(t *testing.T) {
	cases := map[string]func(){
		"create":     func() { application.NewCreatePayment(application.CreatePaymentDeps{}) },
		"review":     func() { application.NewReviewPayment(application.LifecycleDeps{}) },
		"confirm":    func() { application.NewConfirmPayment(application.LifecycleDeps{}) },
		"cancel":     func() { application.NewCancelPayment(application.LifecycleDeps{Payments: testsupport.NewPayments()}) },
		"get":        func() { application.NewGetPayment(nil, nil) },
		"listMine":   func() { application.NewListMyPayments(nil) },
		"listReview": func() { application.NewListUnderReview(nil) },
	}
	for name, construct := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected a panic for missing dependencies")
				}
			}()
			construct()
		})
	}
}
