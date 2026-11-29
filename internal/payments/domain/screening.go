package domain

import (
	"strings"
	"time"
)

// ScreeningOutcome is the decision a fraud provider returned.
type ScreeningOutcome string

// Screening outcomes. Unavailable covers timeouts, 5xx, I/O errors, an open
// circuit, or any failure to obtain a decision; it is never a clearance.
const (
	ScreeningClear       ScreeningOutcome = "CLEAR"
	ScreeningDecline     ScreeningOutcome = "DECLINED"
	ScreeningUnavailable ScreeningOutcome = "UNAVAILABLE"
)

// DefaultScreeningUnavailableReason is recorded when a hold has no reason.
const DefaultScreeningUnavailableReason = "Fraud screening unavailable"

// DeclinedPublicMessage is the only text a client sees for a decline; the
// provider reason stays in logs.
const DeclinedPublicMessage = "Payment was declined by fraud screening."

// ScreeningDecision is the explicit result of fraud screening.
type ScreeningDecision struct {
	Outcome ScreeningOutcome
	// Reason is internal (logs and the held-for-review event). It is never
	// returned to clients on a decline.
	Reason string
}

// ScreeningCleared returns a clear decision.
func ScreeningCleared() ScreeningDecision { return ScreeningDecision{Outcome: ScreeningClear} }

// ScreeningDeclined returns an explicit decline.
func ScreeningDeclined(reason string) ScreeningDecision {
	return ScreeningDecision{Outcome: ScreeningDecline, Reason: reason}
}

// ScreeningNotAvailable returns an "unable to decide" result.
func ScreeningNotAvailable(reason string) ScreeningDecision {
	return ScreeningDecision{Outcome: ScreeningUnavailable, Reason: reason}
}

// Disposition is what the platform does with a screened payment.
type Disposition int

// Dispositions produced by ScreeningPolicy.
const (
	DispositionCreatePending Disposition = iota + 1
	DispositionHoldForReview
	DispositionReject
)

// ScreeningPolicy maps a screening decision to a disposition and the reason to
// record. It fails safe: anything that is not an explicit CLEAR or DECLINED is
// held for review, never cleared.
func ScreeningPolicy(decision ScreeningDecision) (Disposition, string) {
	switch decision.Outcome {
	case ScreeningClear:
		return DispositionCreatePending, ""
	case ScreeningDecline:
		return DispositionReject, decision.Reason
	default:
		reason := strings.TrimSpace(decision.Reason)
		if reason == "" {
			reason = DefaultScreeningUnavailableReason
		}
		return DispositionHoldForReview, reason
	}
}

// NewDeclinedError returns the generic decline error.
func NewDeclinedError() *Error { return NewError(ErrDeclined, DeclinedPublicMessage) }

// NewScreenedPayment creates a payment according to the screening policy: a
// clear decision starts PENDING, an outage starts UNDER_REVIEW, and a decline
// creates nothing and returns an ErrDeclined error without fraud details.
func NewScreenedPayment(
	id PaymentID, userID UserID, money Money, description string, decision ScreeningDecision, at time.Time,
) (*Payment, error) {
	disposition, reason := ScreeningPolicy(decision)
	switch disposition {
	case DispositionCreatePending:
		return Initiate(id, userID, money, description, at)
	case DispositionHoldForReview:
		return HoldForReview(id, userID, money, description, reason, at)
	default:
		return nil, NewDeclinedError()
	}
}
