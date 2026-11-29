package application

import (
	"context"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

type PaymentHistoryEntry struct {
	EventType     string        `json:"eventType"`
	OccurredAt    time.Time     `json:"occurredAt"`
	Status        domain.Status `json:"status"`
	Actor         *string       `json:"actor"`
	Reason        *string       `json:"reason,omitempty"`
	StreamVersion int64         `json:"-"`
}

type PaymentHistoryQueries interface {
	OwnerByPayment(context.Context, domain.PaymentID) (domain.UserID, error)
	ListHistory(context.Context, domain.PaymentID, int, int) ([]PaymentHistoryEntry, int64, error)
}

type PaymentHistoryPage struct {
	Items         []PaymentHistoryEntry `json:"items"`
	Page          int                   `json:"page"`
	Size          int                   `json:"size"`
	TotalElements int64                 `json:"totalElements"`
	TotalPages    int                   `json:"totalPages"`
	Sort          string                `json:"sort"`
}

type GetPaymentHistory struct{ queries PaymentHistoryQueries }

func NewGetPaymentHistory(queries PaymentHistoryQueries) *GetPaymentHistory {
	if queries == nil {
		panic("payments: history query port is required")
	}
	return &GetPaymentHistory{queries: queries}
}

func (uc *GetPaymentHistory) Execute(ctx context.Context, principal Principal, id domain.PaymentID, page, size int) (PaymentHistoryPage, error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin, RoleFraudReviewer); err != nil {
		return PaymentHistoryPage{}, err
	}
	if page < 0 || size < 1 || size > MaxPageSize || page > MaxOffset/size {
		return PaymentHistoryPage{}, domain.NewError(domain.ErrValidation, "Invalid page or size")
	}
	owner, err := uc.queries.OwnerByPayment(ctx, id)
	if err != nil {
		return PaymentHistoryPage{}, err
	}
	if !principal.canReadAnyPayment() && owner != principal.UserID {
		return PaymentHistoryPage{}, paymentNotFound(id)
	}
	items, total, err := uc.queries.ListHistory(ctx, id, page*size, size)
	if err != nil {
		return PaymentHistoryPage{}, err
	}
	totalPages := 0
	if total > 0 {
		totalPages = int((total + int64(size) - 1) / int64(size))
	}
	if items == nil {
		items = []PaymentHistoryEntry{}
	}
	return PaymentHistoryPage{Items: items, Page: page, Size: size, TotalElements: total, TotalPages: totalPages, Sort: "streamVersion,asc"}, nil
}
