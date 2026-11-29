// Package domain holds the identity aggregates. It depends only on the Go
// standard library and shared contracts, per docs/architecture.md.
package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
)

// RoleUser is granted to every self-registered account.
const RoleUser = "USER"

// Event names registered for the identity streams. They are part of the
// external contract and must never be renamed.
const (
	EventUserRegistered     = "identity.user-registered"
	EventUserDisabled       = "identity.user-disabled"
	EventFamilyStarted      = "identity.family-started"
	EventTokenRotated       = "identity.token-rotated"
	EventTokenRevoked       = "identity.token-revoked"
	EventFamilyRevoked      = "identity.family-revoked"
	EventAnonymizationAsked = "identity.user-anonymization-requested"
)

// StreamUser is the event-store stream type of the user aggregate.
const StreamUser = "User"

// StreamRefreshTokenFamily is the event-store stream type of refresh families.
const StreamRefreshTokenFamily = "RefreshTokenFamily"

var emailPattern = regexp.MustCompile(`^[A-Za-z0-9+_.-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// Event is one domain event ready to be persisted by an adapter.
type Event struct {
	Name          string
	SchemaVersion int
	OccurredAt    time.Time
	Data          any
}

// User is the identity aggregate. Password material never enters it.
type User struct {
	ID          string
	Email       string
	DisplayName string
	Roles       []string
	Enabled     bool
	Version     int64
	CreatedAt   time.Time
	UpdatedAt   time.Time

	events []Event
}

// Create validates and builds a new enabled user with the USER role.
func Create(id, email, displayName string, now time.Time) (*User, error) {
	normalizedEmail, err := NormalizeEmail(email)
	if err != nil {
		return nil, err
	}
	if err := ValidateDisplayName(displayName); err != nil {
		return nil, err
	}
	user := &User{
		ID:          id,
		Email:       normalizedEmail,
		DisplayName: strings.TrimSpace(displayName),
		Roles:       []string{RoleUser},
		Enabled:     true,
		Version:     1,
		CreatedAt:   now.UTC(),
		UpdatedAt:   now.UTC(),
	}
	user.events = append(user.events, Event{
		Name:          EventUserRegistered,
		SchemaVersion: 1,
		OccurredAt:    now.UTC(),
		Data: map[string]any{
			"userId":      user.ID,
			"email":       user.Email,
			"displayName": user.DisplayName,
			"roles":       user.Roles,
		},
	})
	return user, nil
}

// NormalizeEmail lower-cases and trims the address, then validates it.
func NormalizeEmail(email string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(email))
	if normalized == "" {
		return "", apperr.FieldValidation("Invalid request parameters.",
			map[string][]string{"email": {"Email is required"}})
	}
	if len(normalized) > 255 || !emailPattern.MatchString(normalized) {
		return "", apperr.FieldValidation("Invalid request parameters.",
			map[string][]string{"email": {"Email must be valid"}})
	}
	return normalized, nil
}

// ValidateDisplayName enforces the 2–120 character contract.
func ValidateDisplayName(displayName string) error {
	length := utf8.RuneCountInString(strings.TrimSpace(displayName))
	if length < 2 || length > 120 {
		return apperr.FieldValidation("Invalid request parameters.",
			map[string][]string{"displayName": {"Display name must be between 2 and 120 characters"}})
	}
	return nil
}

// ValidatePassword enforces the 8–100 character contract.
func ValidatePassword(password string) error {
	length := utf8.RuneCountInString(password)
	if length < 8 || length > 100 {
		return apperr.FieldValidation("Invalid request parameters.",
			map[string][]string{"password": {"Password must be between 8 and 100 characters"}})
	}
	return nil
}

// Events returns the events raised since the last persistence boundary.
func (u *User) Events() []Event { return u.events }

// ClearEvents drops persisted events from the aggregate.
func (u *User) ClearEvents() { u.events = nil }
