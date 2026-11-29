package postgres

import (
	"fmt"

	notificationdomain "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
)

func RegisterEvents(registry *eventstore.Registry) error {
	if err := registry.Register(notificationdomain.EventNotificationRecorded, notificationdomain.CurrentEventSchemaVersion); err != nil {
		return fmt.Errorf("notifications: register event schema: %w", err)
	}
	return nil
}
