package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// Idempotency contract for payment creation.
const (
	CreatePaymentOperation  = "payments.create"
	MaxIdempotencyKeyLength = 120

	// Status codes stored with the idempotent outcome so a replay returns
	// exactly what the first request returned.
	StatusCreated  = 201
	StatusDeclined = 422

	outcomeCreated  = "CREATED"
	outcomeDeclined = "DECLINED"
)

// CreatePaymentCommand is the transport-neutral create request. Amount is the
// exact decimal literal from the request body (never a float).
type CreatePaymentCommand struct {
	IdempotencyKey string
	Amount         string
	Currency       string
	Description    string
}

// CreatePaymentResult describes a successful create or replay. On a decline,
// Execute returns an ErrDeclined error together with a result whose
// StatusCode is StatusDeclined and whose Replayed flag is meaningful.
type CreatePaymentResult struct {
	Payment    PaymentView
	StatusCode int
	Replayed   bool
}

// CreatePaymentDeps are the ports CreatePayment needs.
type CreatePaymentDeps struct {
	Payments    PaymentRepository
	Tx          Transactor
	Screening   FraudScreening
	Idempotency IdempotencyStore
	Clock       Clock
	IDs         IDGenerator
}

// CreatePayment validates, claims the idempotency key, screens the payment
// outside any transaction, and stores the payment plus the idempotent
// response atomically.
type CreatePayment struct {
	deps CreatePaymentDeps
}

// NewCreatePayment wires the use case. Every dependency is required.
func NewCreatePayment(deps CreatePaymentDeps) *CreatePayment {
	if deps.Payments == nil || deps.Tx == nil || deps.Screening == nil ||
		deps.Idempotency == nil || deps.Clock == nil || deps.IDs == nil {
		panic("payments: CreatePayment requires every dependency")
	}
	return &CreatePayment{deps: deps}
}

type canonicalCreate struct {
	Actor       domain.UserID `json:"actor"`
	Operation   string        `json:"operation"`
	Amount      string        `json:"amount"`
	Currency    string        `json:"currency"`
	Description string        `json:"description"`
}

type storedOutcome struct {
	Outcome string       `json:"outcome"`
	Payment *PaymentView `json:"payment,omitempty"`
}

// Fingerprint returns the SHA-256 (hex) of the canonical request: actor,
// operation, canonical amount (scale 2), canonical currency and description.
// Equivalent requests such as "10"/"brl" and "10.00"/"BRL" share it.
func Fingerprint(actor domain.UserID, operation string, money domain.Money, description string) string {
	canonical, err := json.Marshal(canonicalCreate{
		Actor:       actor,
		Operation:   operation,
		Amount:      money.Amount().String(),
		Currency:    money.Currency().String(),
		Description: description,
	})
	if err != nil {
		// A struct of strings always marshals.
		panic(fmt.Sprintf("payments: marshal canonical request: %v", err))
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

// NormalizeIdempotencyKey trims the key and requires 1-120 characters.
func NormalizeIdempotencyKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", domain.NewError(domain.ErrValidation, "Idempotency-Key header is required for payment creation")
	}
	if utf8.RuneCountInString(key) > MaxIdempotencyKeyLength {
		return "", domain.NewError(domain.ErrValidation,
			fmt.Sprintf("Idempotency-Key header must not exceed %d characters", MaxIdempotencyKeyLength))
	}
	return key, nil
}

// Execute creates a payment for principal (USER or ADMIN).
func (uc *CreatePayment) Execute(
	ctx context.Context, principal Principal, cmd CreatePaymentCommand,
) (CreatePaymentResult, error) {
	if err := requireAnyRole(principal, RoleUser, RoleAdmin); err != nil {
		return CreatePaymentResult{}, err
	}
	// Validate everything before claiming, so an invalid request never
	// occupies the key.
	key, err := NormalizeIdempotencyKey(cmd.IdempotencyKey)
	if err != nil {
		return CreatePaymentResult{}, err
	}
	money, err := domain.NewMoney(cmd.Amount, cmd.Currency)
	if err != nil {
		return CreatePaymentResult{}, err
	}
	if err := domain.ValidateDescription(cmd.Description); err != nil {
		return CreatePaymentResult{}, err
	}

	scope := IdempotencyScope{Actor: principal.UserID, Operation: CreatePaymentOperation, Key: key}
	fingerprint := Fingerprint(principal.UserID, CreatePaymentOperation, money, cmd.Description)

	claim, err := uc.deps.Idempotency.Claim(ctx, scope, fingerprint)
	if err != nil {
		return CreatePaymentResult{}, domain.WrapError(domain.ErrTransient, "Idempotency store unavailable", err)
	}
	switch claim.State {
	case ClaimAcquired:
	case ClaimInProgress:
		return CreatePaymentResult{}, domain.NewError(domain.ErrConflict,
			"Concurrent request in progress for idempotency key: "+key)
	case ClaimCompleted:
		if claim.Fingerprint != fingerprint {
			return CreatePaymentResult{}, domain.NewError(domain.ErrConflict,
				"Idempotency key payload mismatch for key: "+key)
		}
		return replay(claim.Response)
	default:
		return CreatePaymentResult{}, fmt.Errorf("payments: unknown idempotency claim state %d", claim.State)
	}

	result, err := uc.createWithLease(ctx, principal.UserID, scope, claim.LeaseID, fingerprint, money, cmd.Description)
	if err != nil && !errors.Is(err, domain.ErrDeclined) {
		// Free the key so the client can retry. The release must run even
		// if the request context was cancelled.
		releaseErr := uc.deps.Idempotency.Release(context.WithoutCancel(ctx), scope, claim.LeaseID, fingerprint)
		if releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}
	return result, err
}

func (uc *CreatePayment) createWithLease(
	ctx context.Context, owner domain.UserID, scope IdempotencyScope, leaseID, fingerprint string,
	money domain.Money, description string,
) (CreatePaymentResult, error) {
	paymentID := uc.deps.IDs.NewPaymentID()

	// Fraud screening runs before, and outside, any transaction.
	decision, screenErr := uc.deps.Screening.Screen(ctx, ScreeningRequest{PaymentID: paymentID, UserID: owner, Money: money})
	if screenErr != nil {
		decision = domain.ScreeningNotAvailable(domain.DefaultScreeningUnavailableReason)
	}

	payment, err := domain.NewScreenedPayment(paymentID, owner, money, description, decision, now(uc.deps.Clock))
	if errors.Is(err, domain.ErrDeclined) {
		stored := mustStore(StatusDeclined, storedOutcome{Outcome: outcomeDeclined})
		if completeErr := uc.deps.Idempotency.Complete(ctx, scope, leaseID, fingerprint, stored); completeErr != nil {
			return CreatePaymentResult{}, completeErr
		}
		return CreatePaymentResult{StatusCode: StatusDeclined}, err
	}
	if err != nil {
		return CreatePaymentResult{}, err
	}

	view := ViewOf(payment)
	stored := mustStore(StatusCreated, storedOutcome{Outcome: outcomeCreated, Payment: &view})
	err = uc.deps.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := uc.deps.Payments.Save(ctx, payment); err != nil {
			return err
		}
		return uc.deps.Idempotency.Complete(ctx, scope, leaseID, fingerprint, stored)
	})
	if err != nil {
		return CreatePaymentResult{}, err
	}
	payment.MarkCommitted()
	return CreatePaymentResult{Payment: view, StatusCode: StatusCreated}, nil
}

func mustStore(status int, outcome storedOutcome) StoredResponse {
	body, err := json.Marshal(outcome)
	if err != nil {
		panic(fmt.Sprintf("payments: marshal stored outcome: %v", err))
	}
	return StoredResponse{StatusCode: status, Body: body}
}

// replay returns the originally stored outcome, even if the payment changed
// since (an original 201 UNDER_REVIEW body stays UNDER_REVIEW).
func replay(stored StoredResponse) (CreatePaymentResult, error) {
	var outcome storedOutcome
	if err := json.Unmarshal(stored.Body, &outcome); err != nil {
		return CreatePaymentResult{}, fmt.Errorf("payments: read stored create outcome: %w", err)
	}
	switch {
	case outcome.Outcome == outcomeCreated && outcome.Payment != nil:
		return CreatePaymentResult{Payment: *outcome.Payment, StatusCode: stored.StatusCode, Replayed: true}, nil
	case outcome.Outcome == outcomeDeclined:
		return CreatePaymentResult{StatusCode: stored.StatusCode, Replayed: true}, domain.NewDeclinedError()
	}
	return CreatePaymentResult{}, fmt.Errorf("payments: unknown stored create outcome %q", outcome.Outcome)
}

// now truncates to microseconds, the PostgreSQL timestamp precision, so the
// stored replay body and later reads agree.
func now(clock Clock) time.Time { return clock.Now().UTC().Truncate(time.Microsecond) }
