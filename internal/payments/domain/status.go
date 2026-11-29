package domain

// Status is the lifecycle state of a payment.
type Status string

// Payment statuses. UNDER_REVIEW is never an approval: it cannot be confirmed
// until a reviewer who does not own the payment releases it.
const (
	StatusPending     Status = "PENDING"
	StatusUnderReview Status = "UNDER_REVIEW"
	StatusCompleted   Status = "COMPLETED"
	StatusCancelled   Status = "CANCELLED"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusUnderReview, StatusCompleted, StatusCancelled:
		return true
	}
	return false
}

// ReviewDecision is a fraud reviewer's decision on a held payment.
type ReviewDecision string

// Review decisions. Parsing is case-sensitive, like the reference enum.
const (
	ReviewApprove ReviewDecision = "APPROVE"
	ReviewReject  ReviewDecision = "REJECT"
)

// ParseReviewDecision accepts exactly APPROVE or REJECT.
func ParseReviewDecision(raw string) (ReviewDecision, error) {
	switch ReviewDecision(raw) {
	case ReviewApprove, ReviewReject:
		return ReviewDecision(raw), nil
	}
	return "", validationError("decision must be one of: APPROVE, REJECT")
}

// Reasons recorded by lifecycle commands.
const (
	DefaultCancellationReason = "Customer requested cancellation"
	ReviewRejectionReason     = "Rejected in fraud review"
)
