// Package domain contains notification events without infrastructure imports.
package domain

import "time"

const (
	StreamTypeNotification    = "Notification"
	EventNotificationRecorded = "notifications.notification-recorded"
	CurrentEventSchemaVersion = 1
)

// NotificationRecorded is the immutable source for the notifications read
// model. Personal text is stored in the event stream for crypto-shredding.
type NotificationRecorded struct {
	NotificationID string    `json:"notificationId"`
	UserID         string    `json:"userId"`
	PaymentID      string    `json:"paymentId"`
	SourceEventID  string    `json:"sourceEventId"`
	Type           string    `json:"type"`
	Title          string    `json:"title"`
	Message        string    `json:"message"`
	CreatedAt      time.Time `json:"createdAt"`
}
