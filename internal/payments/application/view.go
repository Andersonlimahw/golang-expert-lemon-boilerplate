package application

import (
	"encoding/json"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// PaymentView is the payment response body:
// id,userId,amount,currency,description,status,createdAt,updatedAt,version.
// Amount is a JSON number literal with scale 2 (never a float in Go).
type PaymentView struct {
	ID          domain.PaymentID `json:"id"`
	UserID      domain.UserID    `json:"userId"`
	Amount      json.Number      `json:"amount"`
	Currency    string           `json:"currency"`
	Description *string          `json:"description"`
	Status      domain.Status    `json:"status"`
	CreatedAt   time.Time        `json:"createdAt"`
	UpdatedAt   time.Time        `json:"updatedAt"`
	Version     int64            `json:"version"`
}

// ViewOf projects an aggregate to its response body. An empty description is
// reported as null.
func ViewOf(payment *domain.Payment) PaymentView {
	view := PaymentView{
		ID:        payment.ID(),
		UserID:    payment.UserID(),
		Amount:    json.Number(payment.Money().Amount().String()),
		Currency:  payment.Money().Currency().String(),
		Status:    payment.Status(),
		CreatedAt: payment.CreatedAt(),
		UpdatedAt: payment.UpdatedAt(),
		Version:   payment.ProjectionVersion(),
	}
	if description := payment.Description(); description != "" {
		view.Description = &description
	}
	return view
}
