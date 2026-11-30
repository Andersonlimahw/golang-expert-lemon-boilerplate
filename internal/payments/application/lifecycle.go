package application

import (
	"context"
	"strings"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// LifecycleDeps are the ports the review/confirm/cancel use cases need.
type LifecycleDeps struct {
	Payments PaymentRepository
	Clock    Clock
	Cache    PaymentCache
}

func (d LifecycleDeps) mustBeComplete(name string) {
	if d.Payments == nil || d.Clock == nil {
		panic("payments: " + name + " requires every dependency")
	}
}

// ReviewPayment lets ADMIN or FRAUD_REVIEWER approve or reject a held payment.
// The reviewer cannot own the payment.
type ReviewPayment struct{ deps LifecycleDeps }

// NewReviewPayment wires the use case.
func NewReviewPayment(deps LifecycleDeps) *ReviewPayment {
	deps.mustBeComplete("ReviewPayment")
	return &ReviewPayment{deps: deps}
}

// Execute applies decision ("APPROVE" or "REJECT", case-sensitive).
func (uc *ReviewPayment) Execute(
	ctx context.Context, principal Principal, id domain.PaymentID, decision string,
) (PaymentView, error) {
	if err := requireAnyRole(principal, RoleAdmin, RoleFraudReviewer); err != nil {
		return PaymentView{}, err
	}
	parsed, err := domain.ParseReviewDecision(decision)
	if err != nil {
		return PaymentView{}, err
	}
	payment, err := uc.deps.Payments.Load(ctx, id)
	if err != nil {
		return PaymentView{}, err
	}
	if err := payment.Review(principal.UserID, parsed, now(uc.deps.Clock)); err != nil {
		return PaymentView{}, err
	}
	view, err := save(ctx, uc.deps.Payments, payment)
	if err != nil {
		return PaymentView{}, err
	}
	invalidatePaymentCache(ctx, uc.deps.Cache, id)
	return view, nil
}

// ConfirmPayment lets the owner move PENDING to COMPLETED.
type ConfirmPayment struct{ deps LifecycleDeps }

// NewConfirmPayment wires the use case.
func NewConfirmPayment(deps LifecycleDeps) *ConfirmPayment {
	deps.mustBeComplete("ConfirmPayment")
	return &ConfirmPayment{deps: deps}
}

// Execute confirms the caller's payment. Another user's payment is not found,
// even for ADMIN.
func (uc *ConfirmPayment) Execute(ctx context.Context, principal Principal, id domain.PaymentID) (PaymentView, error) {
	payment, err := loadOwned(ctx, uc.deps.Payments, principal, id)
	if err != nil {
		return PaymentView{}, err
	}
	if err := payment.Complete(now(uc.deps.Clock)); err != nil {
		return PaymentView{}, err
	}
	view, err := save(ctx, uc.deps.Payments, payment)
	if err != nil {
		return PaymentView{}, err
	}
	invalidatePaymentCache(ctx, uc.deps.Cache, id)
	return view, nil
}

// CancelPayment lets the owner cancel a PENDING or UNDER_REVIEW payment.
type CancelPayment struct{ deps LifecycleDeps }

// NewCancelPayment wires the use case.
func NewCancelPayment(deps LifecycleDeps) *CancelPayment {
	deps.mustBeComplete("CancelPayment")
	return &CancelPayment{deps: deps}
}

// Execute cancels the caller's payment. A blank reason becomes
// domain.DefaultCancellationReason.
func (uc *CancelPayment) Execute(
	ctx context.Context, principal Principal, id domain.PaymentID, reason string,
) (PaymentView, error) {
	payment, err := loadOwned(ctx, uc.deps.Payments, principal, id)
	if err != nil {
		return PaymentView{}, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = domain.DefaultCancellationReason
	}
	if err := payment.Cancel(reason, now(uc.deps.Clock)); err != nil {
		return PaymentView{}, err
	}
	view, err := save(ctx, uc.deps.Payments, payment)
	if err != nil {
		return PaymentView{}, err
	}
	invalidatePaymentCache(ctx, uc.deps.Cache, id)
	return view, nil
}

// loadOwned applies the USER/ADMIN route gate and hides other users' payments
// as not found (never forbidden).
func loadOwned(
	ctx context.Context, payments PaymentRepository, principal Principal, id domain.PaymentID,
) (*domain.Payment, error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin); err != nil {
		return nil, err
	}
	payment, err := payments.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	if !payment.IsOwnedBy(principal.UserID) {
		return nil, paymentNotFound(id)
	}
	return payment, nil
}

func save(ctx context.Context, payments PaymentRepository, payment *domain.Payment) (PaymentView, error) {
	if err := payments.Save(ctx, payment); err != nil {
		return PaymentView{}, err
	}
	payment.MarkCommitted()
	return ViewOf(payment), nil
}
