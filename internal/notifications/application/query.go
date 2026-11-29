// Package application contains notification read use cases and their ports.
package application

import (
	"context"
	"errors"
	"strings"
	"time"
)

type Notification struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId"`
	PaymentID string    `json:"paymentId"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"createdAt"`
}

type Queries interface {
	ListByUser(context.Context, string) ([]Notification, error)
}

type ListNotifications struct{ queries Queries }

func NewListNotifications(queries Queries) *ListNotifications {
	if queries == nil {
		panic("notifications: query port is required")
	}
	return &ListNotifications{queries: queries}
}

func (uc *ListNotifications) Execute(ctx context.Context, userID string) ([]Notification, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, errors.New("notifications: authenticated user id is required")
	}
	return uc.queries.ListByUser(ctx, userID)
}
