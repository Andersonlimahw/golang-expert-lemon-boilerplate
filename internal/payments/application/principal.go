// Package application holds the payments use cases and the consumer-owned
// ports they depend on. It imports only the standard library and the payments
// domain; adapters (HTTP, PostgreSQL, Redis, fraud/PSP clients) live outside.
package application

import (
	"slices"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// Role is an authority granted by a verified access token.
type Role string

// Roles used by the payments module.
const (
	RoleUser          Role = "USER"
	RoleAdmin         Role = "ADMIN"
	RoleFraudReviewer Role = "FRAUD_REVIEWER"
)

// Principal is the authenticated caller. The transport layer builds it only
// from a verified bearer token, never from request bodies or query params.
type Principal struct {
	UserID domain.UserID
	Roles  []Role
}

// HasRole reports whether the principal holds role.
func (p Principal) HasRole(role Role) bool { return slices.Contains(p.Roles, role) }

// HasAnyRole reports whether the principal holds at least one of roles.
func (p Principal) HasAnyRole(roles ...Role) bool {
	for _, role := range roles {
		if p.HasRole(role) {
			return true
		}
	}
	return false
}

// canReadAnyPayment: ADMIN and FRAUD_REVIEWER may read any payment by id.
func (p Principal) canReadAnyPayment() bool { return p.HasAnyRole(RoleAdmin, RoleFraudReviewer) }

// requireAnyRole is the route-level role gate. A missing role is ErrForbidden;
// it reveals nothing about any payment because it runs before any lookup.
func requireAnyRole(principal Principal, roles ...Role) error {
	if principal.UserID == "" || !principal.HasAnyRole(roles...) {
		return domain.NewError(domain.ErrForbidden, "Access denied")
	}
	return nil
}

func paymentNotFound(id domain.PaymentID) error {
	return domain.NewError(domain.ErrNotFound, "Payment not found with id: "+string(id))
}
