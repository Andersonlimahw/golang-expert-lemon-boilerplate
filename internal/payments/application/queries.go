package application

import (
	"context"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// GetPayment returns one payment to its owner, ADMIN, or FRAUD_REVIEWER.
type GetPayment struct{ queries PaymentQueries }

// NewGetPayment wires the use case.
func NewGetPayment(queries PaymentQueries) *GetPayment {
	if queries == nil {
		panic("payments: GetPayment requires PaymentQueries")
	}
	return &GetPayment{queries: queries}
}

// Execute hides another user's payment as not found, never forbidden, so its
// existence is not disclosed.
func (uc *GetPayment) Execute(ctx context.Context, principal Principal, id domain.PaymentID) (PaymentView, error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin, RoleFraudReviewer); err != nil {
		return PaymentView{}, err
	}
	view, err := uc.queries.FindByID(ctx, id)
	if err != nil {
		return PaymentView{}, err
	}
	if !principal.canReadAnyPayment() && view.UserID != principal.UserID {
		return PaymentView{}, paymentNotFound(id)
	}
	return view, nil
}

// ListMyPayments lists the caller's own payments; ADMIN is owner-scoped too.
type ListMyPayments struct{ queries PaymentQueries }

// NewListMyPayments wires the use case.
func NewListMyPayments(queries PaymentQueries) *ListMyPayments {
	if queries == nil {
		panic("payments: ListMyPayments requires PaymentQueries")
	}
	return &ListMyPayments{queries: queries}
}

// Execute returns one page of the caller's payments.
func (uc *ListMyPayments) Execute(ctx context.Context, principal Principal, page PageRequest) (Page[PaymentView], error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin); err != nil {
		return Page[PaymentView]{}, err
	}
	items, total, err := uc.queries.ListByOwner(ctx, principal.UserID, page)
	if err != nil {
		return Page[PaymentView]{}, err
	}
	return NewPage(items, page, total), nil
}

// ListUnderReview is the review queue for ADMIN and FRAUD_REVIEWER.
type ListUnderReview struct{ queries PaymentQueries }

// NewListUnderReview wires the use case.
func NewListUnderReview(queries PaymentQueries) *ListUnderReview {
	if queries == nil {
		panic("payments: ListUnderReview requires PaymentQueries")
	}
	return &ListUnderReview{queries: queries}
}

// Execute returns one page of UNDER_REVIEW payments.
func (uc *ListUnderReview) Execute(ctx context.Context, principal Principal, page PageRequest) (Page[PaymentView], error) {
	if err := requireAnyRole(principal, RoleAdmin, RoleFraudReviewer); err != nil {
		return Page[PaymentView]{}, err
	}
	items, total, err := uc.queries.ListByStatus(ctx, domain.StatusUnderReview, page)
	if err != nil {
		return Page[PaymentView]{}, err
	}
	return NewPage(items, page, total), nil
}
