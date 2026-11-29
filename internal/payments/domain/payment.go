package domain

import (
	"fmt"
	"strings"
	"time"
)

// Payment is the event-sourced payment aggregate. It is pure: commands
// validate invariants and raise events; apply rebuilds state from events.
// Every raised event is applied, appended to the uncommitted list, and
// increments the version. Persisting the events is a repository concern.
type Payment struct {
	id                PaymentID
	userID            UserID
	money             Money
	description       string
	status            Status
	createdAt         time.Time
	updatedAt         time.Time
	screeningReason   string
	heldReason        string
	reviewerID        UserID
	reviewedAt        time.Time
	provider          string
	providerReference string

	version     int64
	uncommitted []Event
}

// Initiate creates a PENDING payment (screening cleared it).
func Initiate(id PaymentID, userID UserID, money Money, description string, at time.Time) (*Payment, error) {
	if err := validateCreation(id, userID, money, description, at); err != nil {
		return nil, err
	}
	payment := &Payment{}
	payment.raise(PaymentInitiated{
		PaymentID:   id,
		UserID:      userID,
		Amount:      money.Amount().String(),
		Currency:    money.Currency().String(),
		Description: description,
		At:          at,
	})
	return payment, nil
}

// HoldForReview creates an UNDER_REVIEW payment (screening could not decide).
// It cannot be confirmed until a reviewer who does not own it releases it;
// the owner may cancel it.
func HoldForReview(id PaymentID, userID UserID, money Money, description, reason string, at time.Time) (*Payment, error) {
	if err := validateCreation(id, userID, money, description, at); err != nil {
		return nil, err
	}
	if strings.TrimSpace(reason) == "" {
		reason = DefaultScreeningUnavailableReason
	}
	payment := &Payment{}
	payment.raise(PaymentHeldForReview{
		PaymentID:   id,
		UserID:      userID,
		Amount:      money.Amount().String(),
		Currency:    money.Currency().String(),
		Description: description,
		Reason:      reason,
		At:          at,
	})
	return payment, nil
}

func validateCreation(id PaymentID, userID UserID, money Money, description string, at time.Time) error {
	switch {
	case id == "":
		return validationError("Payment id is required")
	case userID == "":
		return validationError("User id is required")
	case money.IsZero():
		return validationError("Money is required")
	case at.IsZero():
		return validationError("Event time is required")
	}
	return ValidateDescription(description)
}

// Rehydrate rebuilds a payment from its full, ordered event history. The
// result has no uncommitted events and version == len(history).
func Rehydrate(history []Event) (*Payment, error) {
	if len(history) == 0 {
		return nil, fmt.Errorf("payments: cannot rehydrate an empty history")
	}
	payment := &Payment{}
	if err := payment.replay(history); err != nil {
		return nil, err
	}
	return payment, nil
}

// Review applies a reviewer's decision. APPROVE releases UNDER_REVIEW to
// PENDING; REJECT cancels it with ReviewRejectionReason.
func (p *Payment) Review(reviewerID UserID, decision ReviewDecision, at time.Time) error {
	switch decision {
	case ReviewApprove:
		return p.ReleaseFromReview(reviewerID, at)
	case ReviewReject:
		return p.RejectInReview(reviewerID, ReviewRejectionReason, at)
	}
	return validationError("decision must be one of: APPROVE, REJECT")
}

// ReleaseFromReview moves UNDER_REVIEW to PENDING. The active screening reason
// is cleared; the held reason stays for audit.
func (p *Payment) ReleaseFromReview(reviewerID UserID, at time.Time) error {
	if err := p.requireReviewable(reviewerID, at); err != nil {
		return err
	}
	p.raise(PaymentReleasedFromReview{
		PaymentID:   p.id,
		UserID:      p.userID,
		Amount:      p.money.Amount().String(),
		Currency:    p.money.Currency().String(),
		Description: p.description,
		ReviewerID:  reviewerID,
		At:          at,
	})
	return nil
}

// RejectInReview moves UNDER_REVIEW to CANCELLED with the reviewer's reason.
func (p *Payment) RejectInReview(reviewerID UserID, reason string, at time.Time) error {
	if err := p.requireReviewable(reviewerID, at); err != nil {
		return err
	}
	p.raise(PaymentRejectedInReview{
		PaymentID:  p.id,
		UserID:     p.userID,
		ReviewerID: reviewerID,
		Reason:     reason,
		At:         at,
	})
	return nil
}

// requireReviewable keeps the reference order: status first, then reviewer
// presence, then the reviewer-owns-payment rule.
func (p *Payment) requireReviewable(reviewerID UserID, at time.Time) error {
	if p.status != StatusUnderReview {
		return NewError(ErrInvalidState, fmt.Sprintf("Cannot review payment in status: %s", p.status))
	}
	if reviewerID == "" {
		return validationError("Reviewer is required")
	}
	if p.IsOwnedBy(reviewerID) {
		return NewError(ErrForbidden, "The payment owner cannot review their own payment")
	}
	return requireTime(at)
}

// Complete confirms a PENDING payment. UNDER_REVIEW cannot be confirmed.
func (p *Payment) Complete(at time.Time) error {
	if p.status != StatusPending {
		return NewError(ErrInvalidState, fmt.Sprintf("Cannot complete payment in status: %s", p.status))
	}
	if err := requireTime(at); err != nil {
		return err
	}
	p.raise(PaymentCompleted{PaymentID: p.id, UserID: p.userID, At: at})
	return nil
}

// Cancel cancels a PENDING or UNDER_REVIEW payment. The reason is recorded as
// given; callers apply DefaultCancellationReason for an absent reason.
func (p *Payment) Cancel(reason string, at time.Time) error {
	if p.status != StatusPending && p.status != StatusUnderReview {
		return NewError(ErrInvalidState, fmt.Sprintf("Cannot cancel payment in status: %s", p.status))
	}
	if err := requireTime(at); err != nil {
		return err
	}
	p.raise(PaymentCancelled{PaymentID: p.id, UserID: p.userID, Reason: reason, At: at})
	return nil
}

// RecordProviderIntent records the PSP intent of a PENDING payment, once.
func (p *Payment) RecordProviderIntent(provider, providerReference string, at time.Time) error {
	if p.status != StatusPending {
		return NewError(ErrInvalidState,
			fmt.Sprintf("Cannot open a provider intent for a payment in status: %s", p.status))
	}
	if p.providerReference != "" {
		return NewError(ErrInvalidState, "Payment already has a provider intent")
	}
	if strings.TrimSpace(provider) == "" || strings.TrimSpace(providerReference) == "" {
		return NewError(ErrInvalidState, "Provider and provider reference are required")
	}
	if err := requireTime(at); err != nil {
		return err
	}
	p.raise(PaymentProviderIntentCreated{
		PaymentID: p.id, Provider: provider, ProviderReference: providerReference, At: at,
	})
	return nil
}

func requireTime(at time.Time) error {
	if at.IsZero() {
		return validationError("Event time is required")
	}
	return nil
}

func (p *Payment) raise(event Event) {
	// Commands validate before raising, so apply cannot fail here; a failure
	// is a programming error in this package.
	if err := p.apply(event); err != nil {
		panic(err)
	}
	p.uncommitted = append(p.uncommitted, event)
	p.version++
}

func (p *Payment) replay(events []Event) error {
	for _, event := range events {
		if err := p.apply(event); err != nil {
			return err
		}
		p.version++
	}
	return nil
}

// apply mutates state from one event. Replayed history is trusted as fact; only
// structural problems (unknown event, wrong stream, bad ordering, corrupt
// money) are rejected.
func (p *Payment) apply(event Event) error {
	if event == nil {
		return fmt.Errorf("payments: nil event at version %d", p.version)
	}
	created := p.id != ""
	switch e := event.(type) {
	case PaymentInitiated:
		if created {
			return fmt.Errorf("payments: %s applied to existing payment %s", e.EventName(), p.id)
		}
		money, err := NewMoney(e.Amount, e.Currency)
		if err != nil {
			return fmt.Errorf("payments: corrupt %s: %w", e.EventName(), err)
		}
		*p = Payment{
			id: e.PaymentID, userID: e.UserID, money: money, description: e.Description,
			status: StatusPending, createdAt: e.At, updatedAt: e.At,
			version: p.version, uncommitted: p.uncommitted,
		}
		return nil
	case PaymentHeldForReview:
		if created {
			return fmt.Errorf("payments: %s applied to existing payment %s", e.EventName(), p.id)
		}
		money, err := NewMoney(e.Amount, e.Currency)
		if err != nil {
			return fmt.Errorf("payments: corrupt %s: %w", e.EventName(), err)
		}
		*p = Payment{
			id: e.PaymentID, userID: e.UserID, money: money, description: e.Description,
			status: StatusUnderReview, createdAt: e.At, updatedAt: e.At,
			screeningReason: e.Reason, heldReason: e.Reason,
			version: p.version, uncommitted: p.uncommitted,
		}
		return nil
	}

	if !created {
		return fmt.Errorf("payments: %s applied before the payment was created", event.EventName())
	}
	if event.AggregateID() != p.id {
		return fmt.Errorf("payments: %s for payment %s applied to payment %s",
			event.EventName(), event.AggregateID(), p.id)
	}
	switch e := event.(type) {
	case PaymentReleasedFromReview:
		p.status = StatusPending
		p.screeningReason = ""
		p.reviewerID = e.ReviewerID
		p.reviewedAt = e.At
	case PaymentRejectedInReview:
		p.status = StatusCancelled
		p.reviewerID = e.ReviewerID
		p.reviewedAt = e.At
	case PaymentCompleted:
		p.status = StatusCompleted
	case PaymentCancelled:
		p.status = StatusCancelled
	case PaymentProviderIntentCreated:
		p.provider = e.Provider
		p.providerReference = e.ProviderReference
	default:
		return fmt.Errorf("payments: unsupported event %T", event)
	}
	p.updatedAt = event.OccurredAt()
	return nil
}

// IsOwnedBy reports whether userID owns the payment.
func (p *Payment) IsOwnedBy(userID UserID) bool { return userID != "" && p.userID == userID }

// ID returns the payment id.
func (p *Payment) ID() PaymentID { return p.id }

// UserID returns the owner.
func (p *Payment) UserID() UserID { return p.userID }

// Money returns the canonical amount and currency.
func (p *Payment) Money() Money { return p.money }

// Description returns the description ("" when absent).
func (p *Payment) Description() string { return p.description }

// Status returns the current status.
func (p *Payment) Status() Status { return p.status }

// CreatedAt returns the creation time.
func (p *Payment) CreatedAt() time.Time { return p.createdAt }

// UpdatedAt returns the time of the last event.
func (p *Payment) UpdatedAt() time.Time { return p.updatedAt }

// ScreeningReason is the active hold reason; cleared on release.
func (p *Payment) ScreeningReason() string { return p.screeningReason }

// HeldReason is the original hold reason, kept for audit.
func (p *Payment) HeldReason() string { return p.heldReason }

// ReviewerID returns the reviewer of the last review decision.
func (p *Payment) ReviewerID() UserID { return p.reviewerID }

// ReviewedAt returns the time of the last review decision.
func (p *Payment) ReviewedAt() time.Time { return p.reviewedAt }

// Provider returns the PSP name of the recorded intent.
func (p *Payment) Provider() string { return p.provider }

// ProviderReference returns the PSP reference of the recorded intent.
func (p *Payment) ProviderReference() string { return p.providerReference }

// Version is the number of events applied, including uncommitted ones.
func (p *Payment) Version() int64 { return p.version }

// ExpectedVersion is the stream version the repository must find before
// appending Uncommitted(): Version() - len(Uncommitted()).
func (p *Payment) ExpectedVersion() int64 { return p.version - int64(len(p.uncommitted)) }

// ProjectionVersion is the zero-based version exposed in API responses, as in
// the reference: the first event yields version 0.
func (p *Payment) ProjectionVersion() int64 { return p.version - 1 }

// Uncommitted returns a copy of the events raised since the last commit.
func (p *Payment) Uncommitted() []Event {
	events := make([]Event, len(p.uncommitted))
	copy(events, p.uncommitted)
	return events
}

// MarkCommitted clears the uncommitted events after a successful save.
func (p *Payment) MarkCommitted() { p.uncommitted = nil }
