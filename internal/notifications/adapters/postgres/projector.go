package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	notificationdomain "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
)

const ProjectionName = "notifications"

type Projector struct{}

func (Projector) Name() string       { return ProjectionName }
func (Projector) StreamType() string { return notificationdomain.StreamTypeNotification }

func (Projector) Apply(ctx context.Context, tx pgx.Tx, recorded eventstore.RecordedEvent) error {
	if recorded.EventType != notificationdomain.EventNotificationRecorded {
		return fmt.Errorf("notifications: unsupported event type %q", recorded.EventType)
	}
	var event notificationdomain.NotificationRecorded
	if err := json.Unmarshal(recorded.Payload, &event); err != nil {
		return fmt.Errorf("notifications: decode recorded event: %w", err)
	}
	id, err := uuid.Parse(event.NotificationID)
	if err != nil || id == uuid.Nil || id != recorded.StreamID {
		return errors.New("notifications: event id does not match its stream")
	}
	if _, err := uuid.Parse(event.UserID); err != nil {
		return errors.New("notifications: invalid user id in event")
	}
	if _, err := uuid.Parse(event.PaymentID); err != nil {
		return errors.New("notifications: invalid payment id in event")
	}
	if event.Type == "" || event.Title == "" || event.CreatedAt.IsZero() {
		return errors.New("notifications: event is missing required fields")
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO notifications (id, user_id, payment_id, type, title, message, created_at)
		VALUES ($1, $2::uuid, $3::uuid, $4, $5, $6, $7)
		ON CONFLICT (id) DO NOTHING`,
		id, event.UserID, event.PaymentID, event.Type, event.Title, event.Message, event.CreatedAt)
	if err != nil {
		return fmt.Errorf("notifications: insert read model: %w", err)
	}
	return nil
}

func (Projector) Truncate(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `TRUNCATE TABLE notifications`)
	if err != nil {
		return fmt.Errorf("notifications: truncate read model: %w", err)
	}
	return nil
}
