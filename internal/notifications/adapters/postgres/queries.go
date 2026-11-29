package postgres

import (
	"context"
	"fmt"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

type Queries struct{ db postgres.DBTX }

func NewQueries(db postgres.DBTX) *Queries {
	if db == nil {
		panic("notifications/postgres: database is required")
	}
	return &Queries{db: db}
}

func (q *Queries) ListByUser(ctx context.Context, userID string) ([]application.Notification, error) {
	rows, err := q.db.Query(ctx, `
		SELECT id::text, user_id::text, payment_id::text, type, title, message, created_at
		FROM notifications
		WHERE user_id = $1::uuid
		ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("notifications: list read model: %w", err)
	}
	defer rows.Close()
	result := make([]application.Notification, 0)
	for rows.Next() {
		var item application.Notification
		if err := rows.Scan(&item.ID, &item.UserID, &item.PaymentID, &item.Type, &item.Title, &item.Message, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("notifications: scan read model: %w", err)
		}
		item.CreatedAt = item.CreatedAt.UTC()
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("notifications: read rows: %w", err)
	}
	return result, nil
}
