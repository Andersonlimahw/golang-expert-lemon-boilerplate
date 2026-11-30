package application

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

const MaxWebhookBodyBytes = 512 << 10

var (
	ErrWebhookInvalidSignature = errors.New("webhook: invalid signature")
	ErrWebhookInvalidPayload   = errors.New("webhook: invalid payload")
	ErrWebhookUnknownProvider  = errors.New("webhook: unknown provider")
)

type WebhookOutcome string

const (
	WebhookCompleted  WebhookOutcome = "COMPLETED"
	WebhookCancelled  WebhookOutcome = "CANCELLED"
	WebhookIgnored    WebhookOutcome = "IGNORED"
	WebhookDuplicate  WebhookOutcome = "DUPLICATE"
	webhookProcessing WebhookOutcome = "PROCESSING"
)

// WebhookEvent is a verified provider callback translated to local meaning.
type WebhookEvent struct {
	Provider          string
	EventID           string
	EventType         string
	PaymentID         domain.PaymentID
	ProviderReference string
	Outcome           WebhookOutcome
	Reason            string
	OccurredAt        time.Time
}

// WebhookRequest carries exact signed bytes and the provider signature value.
type WebhookRequest struct {
	RawBody   []byte
	Signature string
}

type WebhookVerifier interface {
	ProviderID() string
	VerifyAndParse(request WebhookRequest) (WebhookEvent, error)
}

type WebhookRegistry interface {
	Lookup(provider string) (WebhookVerifier, error)
}

// WebhookEventStore must join the caller's transaction for both methods.
type WebhookEventStore interface {
	Claim(ctx context.Context, event WebhookEvent) (bool, error)
	Resolve(ctx context.Context, event WebhookEvent, outcome WebhookOutcome) error
}

type WebhookProcessDeps struct {
	Payments PaymentRepository
	Cache    PaymentCache
	Events   WebhookEventStore
	Registry WebhookRegistry
	Tx       Transactor
	Clock    Clock
}

type WebhookCommand struct {
	Provider  string
	RawBody   []byte
	Signature string
}

type WebhookResult struct {
	Provider string         `json:"provider"`
	EventID  string         `json:"eventId"`
	Outcome  WebhookOutcome `json:"outcome"`
}

type ProcessProviderWebhook struct{ deps WebhookProcessDeps }

func NewProcessProviderWebhook(deps WebhookProcessDeps) *ProcessProviderWebhook {
	if deps.Payments == nil || deps.Events == nil || deps.Registry == nil || deps.Tx == nil || deps.Clock == nil {
		panic("payments: ProcessProviderWebhook requires every dependency")
	}
	return &ProcessProviderWebhook{deps: deps}
}

func (uc *ProcessProviderWebhook) Execute(ctx context.Context, command WebhookCommand) (WebhookResult, error) {
	if len(command.RawBody) > MaxWebhookBodyBytes {
		return WebhookResult{}, ErrWebhookInvalidPayload
	}
	provider := strings.ToLower(strings.TrimSpace(command.Provider))
	verifier, err := uc.deps.Registry.Lookup(provider)
	if err != nil {
		return WebhookResult{}, err
	}
	if strings.ToLower(strings.TrimSpace(verifier.ProviderID())) != provider {
		return WebhookResult{}, fmt.Errorf("%w: verifier does not match provider", ErrWebhookInvalidPayload)
	}
	event, err := verifier.VerifyAndParse(WebhookRequest{RawBody: command.RawBody, Signature: command.Signature})
	if err != nil {
		return WebhookResult{}, err
	}
	if err := validateWebhookEvent(event); err != nil {
		return WebhookResult{}, err
	}
	event.Provider = provider
	if event.OccurredAt.IsZero() {
		event.OccurredAt = now(uc.deps.Clock)
	} else {
		event.OccurredAt = event.OccurredAt.UTC()
	}

	result := WebhookResult{Provider: provider, EventID: event.EventID}
	var committed *domain.Payment
	err = uc.deps.Tx.WithinTx(ctx, func(txCtx context.Context) error {
		claimed, err := uc.deps.Events.Claim(txCtx, event)
		if err != nil {
			return fmt.Errorf("payments: claim provider event: %w", err)
		}
		if !claimed {
			result.Outcome = WebhookDuplicate
			return nil
		}

		outcome, payment, changed, err := uc.settle(txCtx, event)
		if err != nil {
			return err
		}
		if changed {
			if err := uc.deps.Payments.Save(txCtx, payment); err != nil {
				return fmt.Errorf("payments: persist provider settlement: %w", err)
			}
			committed = payment
		}
		if err := uc.deps.Events.Resolve(txCtx, event, outcome); err != nil {
			return fmt.Errorf("payments: resolve provider event: %w", err)
		}
		result.Outcome = outcome
		return nil
	})
	if err != nil {
		return WebhookResult{}, err
	}
	if committed != nil {
		committed.MarkCommitted()
		invalidatePaymentCache(ctx, uc.deps.Cache, committed.ID())
	}
	return result, nil
}

func (uc *ProcessProviderWebhook) settle(ctx context.Context, event WebhookEvent) (WebhookOutcome, *domain.Payment, bool, error) {
	if event.Outcome == WebhookIgnored || event.PaymentID == "" {
		return WebhookIgnored, nil, false, nil
	}
	payment, err := uc.deps.Payments.Load(ctx, event.PaymentID)
	if errors.Is(err, domain.ErrNotFound) {
		return WebhookIgnored, nil, false, nil
	}
	if err != nil {
		return "", nil, false, fmt.Errorf("payments: load provider settlement target: %w", err)
	}
	if payment.Status() != domain.StatusPending {
		return WebhookIgnored, nil, false, nil
	}
	if !strings.EqualFold(payment.Provider(), event.Provider) || payment.ProviderReference() == "" ||
		payment.ProviderReference() != event.ProviderReference {
		return WebhookIgnored, nil, false, nil
	}

	switch event.Outcome {
	case WebhookCompleted:
		if err := payment.Complete(event.OccurredAt); err != nil {
			return "", nil, false, err
		}
		return WebhookCompleted, payment, true, nil
	case WebhookCancelled:
		if err := payment.Cancel(limitWebhookReason(event.Reason), event.OccurredAt); err != nil {
			return "", nil, false, err
		}
		return WebhookCancelled, payment, true, nil
	default:
		return "", nil, false, ErrWebhookInvalidPayload
	}
}

func validateWebhookEvent(event WebhookEvent) error {
	if strings.TrimSpace(event.EventID) == "" || event.EventID != strings.TrimSpace(event.EventID) ||
		utf8.RuneCountInString(event.EventID) > 120 || strings.TrimSpace(event.EventType) == "" ||
		utf8.RuneCountInString(event.EventType) > 120 {
		return ErrWebhookInvalidPayload
	}
	if event.Outcome != WebhookCompleted && event.Outcome != WebhookCancelled && event.Outcome != WebhookIgnored {
		return ErrWebhookInvalidPayload
	}
	return nil
}

func limitWebhookReason(reason string) string {
	const maxUnits = 500
	units := 0
	for index, char := range reason {
		width := utf16.RuneLen(char)
		if width < 0 {
			width = 1
		}
		if units+width > maxUnits {
			return reason[:index]
		}
		units += width
	}
	return reason
}
