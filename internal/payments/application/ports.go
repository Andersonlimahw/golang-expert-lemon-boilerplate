package application

import (
	"context"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// PaymentRepository is the event-sourced write side.
type PaymentRepository interface {
	// Load rebuilds a payment from its stream (optionally via a snapshot).
	// An unknown id returns an error wrapping domain.ErrNotFound.
	Load(ctx context.Context, id domain.PaymentID) (*domain.Payment, error)
	// Save appends payment.Uncommitted() only if the stream is exactly at
	// payment.ExpectedVersion(), and updates the synchronous payment
	// projection in the same transaction. A version mismatch returns an
	// error wrapping domain.ErrConflict. Save does not clear uncommitted
	// events; the use case calls MarkCommitted after success. When ctx
	// carries a transaction opened by Transactor, Save joins it.
	Save(ctx context.Context, payment *domain.Payment) error
}

// PaymentQueries is the read side over the synchronous payment projection.
type PaymentQueries interface {
	// FindByID returns an error wrapping domain.ErrNotFound for an unknown id.
	FindByID(ctx context.Context, id domain.PaymentID) (PaymentView, error)
	// ListByOwner returns one page of the owner's payments and the total.
	ListByOwner(ctx context.Context, owner domain.UserID, page PageRequest) ([]PaymentView, int64, error)
	// ListByStatus returns one page of payments in status and the total.
	ListByStatus(ctx context.Context, status domain.Status, page PageRequest) ([]PaymentView, int64, error)
}

// PaymentCache is the optional read-through cache for payment details. Redis
// failures are handled as misses by the application layer; the database
// remains the source of truth.
type PaymentCache interface {
	Get(ctx context.Context, id domain.PaymentID) (PaymentView, bool, error)
	Put(ctx context.Context, view PaymentView) error
	Invalidate(ctx context.Context, id domain.PaymentID) error
}

// Transactor runs fn in one database transaction; adapters called with the
// ctx passed to fn join it. Returning an error rolls everything back. Never
// call fraud screening or a PSP inside fn.
type Transactor interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// ScreeningRequest is what the fraud provider sees. PaymentID doubles as the
// provider idempotency key.
type ScreeningRequest struct {
	PaymentID domain.PaymentID
	UserID    domain.UserID
	Money     domain.Money
}

// FraudScreening is the outbound fraud provider port. It should return an
// explicit decision; any returned error is treated as "unavailable" and the
// payment is held for review, never cleared.
type FraudScreening interface {
	Screen(ctx context.Context, request ScreeningRequest) (domain.ScreeningDecision, error)
}

// Clock supplies the current time.
type Clock interface {
	Now() time.Time
}

// IDGenerator supplies new payment ids (UUIDs at the edges).
type IDGenerator interface {
	NewPaymentID() domain.PaymentID
}

// IdempotencyScope scopes a client key by actor and operation.
type IdempotencyScope struct {
	Actor     domain.UserID
	Operation string
	Key       string
}

// ClaimState is the state of an idempotency key found by Claim.
type ClaimState int

// Claim outcomes.
const (
	// ClaimAcquired: no live record existed (or it had expired); the caller
	// now holds a processing lease and must Complete or Release it.
	ClaimAcquired ClaimState = iota + 1
	// ClaimInProgress: another live lease is processing this key.
	ClaimInProgress
	// ClaimCompleted: a live completed response is stored for this key.
	ClaimCompleted
)

// StoredResponse is the exact outcome persisted for replay.
type StoredResponse struct {
	StatusCode int
	Body       []byte
}

// IdempotencyClaim is the result of Claim.
type IdempotencyClaim struct {
	State ClaimState
	// LeaseID identifies the caller's lease when State == ClaimAcquired.
	LeaseID string
	// AcquiredAt is when the lease was created (ClaimAcquired only).
	AcquiredAt time.Time
	// Fingerprint is the stored request fingerprint for ClaimInProgress and
	// ClaimCompleted, so the use case can detect a mismatched request.
	Fingerprint string
	// Response is the stored response when State == ClaimCompleted.
	Response StoredResponse
}

// IdempotencyStore persists lease/claim state. Claim must be atomic: for one
// scope at most one caller can hold a live processing lease. Expired records
// (processing or completed) are treated as absent and reclaimed.
type IdempotencyStore interface {
	Claim(ctx context.Context, scope IdempotencyScope, fingerprint string) (IdempotencyClaim, error)
	// Complete stores the response and extends the record to the completed
	// TTL. It only succeeds for the live processing lease with the same
	// fingerprint; otherwise it returns an error wrapping
	// domain.ErrTransient (the lease was lost). It joins a ctx transaction.
	Complete(ctx context.Context, scope IdempotencyScope, leaseID, fingerprint string, response StoredResponse) error
	// Release deletes the processing record only if leaseID and fingerprint
	// still own it, so the client can retry after a failure.
	Release(ctx context.Context, scope IdempotencyScope, leaseID, fingerprint string) error
}
