package application

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// GetPayment returns one payment to its owner, ADMIN, or FRAUD_REVIEWER.
type GetPayment struct {
	queries PaymentQueries
	cache   PaymentCache
	mu      sync.Mutex
	flights map[domain.PaymentID]*paymentQueryFlight
}

type paymentQueryFlight struct {
	done chan struct{}
	view PaymentView
	err  error
}

// NewGetPayment wires the use case. cache may be nil to disable caching.
func NewGetPayment(queries PaymentQueries, cache PaymentCache) *GetPayment {
	if queries == nil {
		panic("payments: GetPayment requires PaymentQueries")
	}
	return &GetPayment{queries: queries, cache: cache, flights: make(map[domain.PaymentID]*paymentQueryFlight)}
}

// Execute hides another user's payment as not found, never forbidden, so its
// existence is not disclosed.
func (uc *GetPayment) Execute(ctx context.Context, principal Principal, id domain.PaymentID) (PaymentView, error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin, RoleFraudReviewer); err != nil {
		return PaymentView{}, err
	}
	view, err := uc.findByID(ctx, id)
	if err != nil {
		return PaymentView{}, err
	}
	if !principal.canReadAnyPayment() && view.UserID != principal.UserID {
		return PaymentView{}, paymentNotFound(id)
	}
	return view, nil
}

func (uc *GetPayment) findByID(ctx context.Context, id domain.PaymentID) (PaymentView, error) {
	if uc.cache != nil {
		view, found, err := uc.cache.Get(ctx, id)
		if err != nil {
			slog.WarnContext(ctx, "payment cache read failed; falling back to PostgreSQL", "payment_id", id, "error", err)
		} else if found {
			if view.ID == id {
				return view, nil
			}
			slog.WarnContext(ctx, "payment cache returned a mismatched id; falling back to PostgreSQL", "payment_id", id)
		}
	}

	uc.mu.Lock()
	if flight := uc.flights[id]; flight != nil {
		uc.mu.Unlock()
		select {
		case <-ctx.Done():
			return PaymentView{}, ctx.Err()
		case <-flight.done:
			return flight.view, flight.err
		}
	}
	flight := &paymentQueryFlight{done: make(chan struct{})}
	uc.flights[id] = flight
	uc.mu.Unlock()

	flight.view, flight.err = uc.queries.FindByID(ctx, id)
	if flight.err == nil && uc.cache != nil {
		if err := uc.cache.Put(ctx, flight.view); err != nil {
			slog.WarnContext(ctx, "payment cache write failed", "payment_id", id, "error", err)
		}
	}

	uc.mu.Lock()
	delete(uc.flights, id)
	close(flight.done)
	uc.mu.Unlock()
	return flight.view, flight.err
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
