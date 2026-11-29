package application_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

type historyQueryStub struct {
	owner      domain.UserID
	ownerErr   error
	items      []application.PaymentHistoryEntry
	total      int64
	listErr    error
	ownerCalls int
	listCalls  int
	listOffset int
	listLimit  int
}

func (q *historyQueryStub) OwnerByPayment(context.Context, domain.PaymentID) (domain.UserID, error) {
	q.ownerCalls++
	return q.owner, q.ownerErr
}

func (q *historyQueryStub) ListHistory(_ context.Context, _ domain.PaymentID, offset, limit int) ([]application.PaymentHistoryEntry, int64, error) {
	q.listCalls++
	q.listOffset, q.listLimit = offset, limit
	return q.items, q.total, q.listErr
}

func TestGetPaymentHistoryOwnerPaginationAndPageMetadata(t *testing.T) {
	queries := &historyQueryStub{
		owner: alice.UserID,
		items: []application.PaymentHistoryEntry{{EventType: "payments.payment-initiated", OccurredAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), Status: domain.StatusPending, Actor: stringPointer(string(alice.UserID))}},
		total: 5,
	}
	uc := application.NewGetPaymentHistory(queries)
	page, err := uc.Execute(context.Background(), alice, "11111111-1111-4111-8111-111111111111", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if queries.ownerCalls != 1 || queries.listCalls != 1 || queries.listOffset != 2 || queries.listLimit != 2 {
		t.Fatalf("query calls/arguments = owner:%d list:%d offset:%d limit:%d", queries.ownerCalls, queries.listCalls, queries.listOffset, queries.listLimit)
	}
	if page.Page != 1 || page.Size != 2 || page.TotalElements != 5 || page.TotalPages != 3 || page.Sort != "streamVersion,asc" || len(page.Items) != 1 {
		t.Fatalf("page metadata = %+v", page)
	}
	if page.Items[0].Actor == nil || *page.Items[0].Actor != string(alice.UserID) {
		t.Fatalf("history actor = %v", page.Items[0].Actor)
	}
}

func TestGetPaymentHistoryHidesOtherOwnersAndAllowsReviewRoles(t *testing.T) {
	id := domain.PaymentID("11111111-1111-4111-8111-111111111111")
	queries := &historyQueryStub{owner: alice.UserID, total: 1}
	uc := application.NewGetPaymentHistory(queries)
	if _, err := uc.Execute(context.Background(), bob, id, 0, 20); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other owner error = %v, want not found", err)
	}
	if queries.listCalls != 0 {
		t.Fatalf("other owner's history queried %d times", queries.listCalls)
	}
	for _, principal := range []application.Principal{admin, reviewer} {
		if _, err := uc.Execute(context.Background(), principal, id, 0, 20); err != nil {
			t.Fatalf("privileged principal %+v could not read history: %v", principal, err)
		}
	}
	if queries.listCalls != 2 {
		t.Fatalf("privileged history queries = %d, want 2", queries.listCalls)
	}
}

func TestGetPaymentHistoryRejectsInvalidPageAndRoleBeforeLookup(t *testing.T) {
	queries := &historyQueryStub{owner: alice.UserID}
	uc := application.NewGetPaymentHistory(queries)
	for _, tc := range []struct {
		name      string
		principal application.Principal
		page      int
		size      int
		want      error
	}{
		{name: "missing role", principal: nobody, size: 20, want: domain.ErrForbidden},
		{name: "negative page", principal: alice, page: -1, size: 20, want: domain.ErrValidation},
		{name: "zero size", principal: alice, size: 0, want: domain.ErrValidation},
		{name: "oversized page", principal: alice, size: application.MaxPageSize + 1, want: domain.ErrValidation},
		{name: "offset limit", principal: alice, page: application.MaxOffset + 1, size: 1, want: domain.ErrValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := uc.Execute(context.Background(), tc.principal, "11111111-1111-4111-8111-111111111111", tc.page, tc.size); !errors.Is(err, tc.want) {
				t.Fatalf("Execute error = %v, want %v", err, tc.want)
			}
		})
	}
	if queries.ownerCalls != 0 || queries.listCalls != 0 {
		t.Fatalf("invalid requests reached query port: owner=%d list=%d", queries.ownerCalls, queries.listCalls)
	}
}

func TestGetPaymentHistoryReturnsAnEmptyArrayForNoEvents(t *testing.T) {
	queries := &historyQueryStub{owner: alice.UserID, total: 0}
	page, err := application.NewGetPaymentHistory(queries).Execute(context.Background(), alice, "11111111-1111-4111-8111-111111111111", 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if page.Items == nil || len(page.Items) != 0 || page.TotalPages != 0 {
		t.Fatalf("empty page = %+v", page)
	}
}

func stringPointer(value string) *string { return &value }
