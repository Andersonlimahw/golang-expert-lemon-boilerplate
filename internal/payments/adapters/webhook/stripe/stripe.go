// Package stripe verifies and parses Stripe snapshot webhooks. Verification
// is pure: exact raw bytes, an injectable clock and no I/O.
package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// ProviderID is the {provider} path segment for Stripe.
const ProviderID = "stripe"

// SignatureHeader carries "t=<unix seconds>" and one or more "v1=<hex>".
const SignatureHeader = "Stripe-Signature"

// DefaultTolerance is the replay window, Stripe's library default.
const DefaultTolerance = 5 * time.Minute

// Verifier checks Stripe-Signature: HMAC-SHA256 with the endpoint secret over
// "{t}.{rawBody}", compared in constant time against every v1 value, with
// |now - t| within the tolerance. v0 and unknown entries are ignored.
type Verifier struct {
	secret    []byte
	tolerance time.Duration
	now       func() time.Time
}

// Option customizes a Verifier.
type Option func(*Verifier)

// WithTolerance sets the replay window (past and future).
func WithTolerance(tolerance time.Duration) Option {
	return func(v *Verifier) { v.tolerance = tolerance }
}

// WithClock injects the time source.
func WithClock(now func() time.Time) Option { return func(v *Verifier) { v.now = now } }

// NewVerifier builds a verifier for the endpoint secret.
func NewVerifier(secret string, opts ...Option) (*Verifier, error) {
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("stripe: webhook secret is required")
	}
	v := &Verifier{secret: []byte(secret), tolerance: DefaultTolerance, now: time.Now}
	for _, opt := range opts {
		opt(v)
	}
	if v.tolerance <= 0 {
		return nil, errors.New("stripe: webhook tolerance must be positive")
	}
	if v.now == nil {
		return nil, errors.New("stripe: clock is required")
	}
	return v, nil
}

// ProviderID implements webhook.Verifier.
func (v *Verifier) ProviderID() string { return ProviderID }

// VerifyAndParse verifies the signature over the exact raw body, then parses
// the event. Signature problems wrap webhook.ErrInvalidSignature; a signed
// body that is not a Stripe event wraps webhook.ErrInvalidPayload.
func (v *Verifier) VerifyAndParse(request application.WebhookRequest) (application.WebhookEvent, error) {
	if err := v.Verify(request.Signature, request.RawBody); err != nil {
		return application.WebhookEvent{}, err
	}
	return v.Parse(request.RawBody)
}

// Verify checks a Stripe-Signature header value against rawBody.
func (v *Verifier) Verify(header string, rawBody []byte) error {
	if strings.TrimSpace(header) == "" {
		return invalidSignature("missing " + SignatureHeader + " header")
	}
	timestamp, signatures, err := parseHeader(header)
	if err != nil {
		return err
	}
	if !v.withinTolerance(timestamp) {
		return invalidSignature("timestamp is outside the tolerance window")
	}
	expected := v.sign(timestamp, rawBody)
	matched := 0
	for _, candidate := range signatures {
		matched |= subtle.ConstantTimeCompare(expected, []byte(strings.ToLower(candidate)))
	}
	if matched != 1 {
		return invalidSignature("signature verification failed")
	}
	return nil
}

func (v *Verifier) sign(timestamp int64, rawBody []byte) []byte {
	mac := hmac.New(sha256.New, v.secret)
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte{'.'})
	mac.Write(rawBody)
	sum := mac.Sum(nil)
	out := make([]byte, hex.EncodedLen(len(sum)))
	hex.Encode(out, sum)
	return out
}

func (v *Verifier) withinTolerance(timestamp int64) bool {
	now := v.now().Unix()
	window := int64(v.tolerance / time.Second)
	// now and window are small, so these bounds cannot overflow for any
	// int64 timestamp.
	return timestamp >= now-window && timestamp <= now+window
}

func parseHeader(header string) (int64, []string, error) {
	var (
		timestamp    int64
		hasTimestamp bool
		signatures   []string
	)
	for _, element := range strings.Split(header, ",") {
		key, value, ok := strings.Cut(element, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "t":
			if hasTimestamp {
				return 0, nil, invalidSignature("more than one timestamp")
			}
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return 0, nil, invalidSignature("timestamp is not a number")
			}
			timestamp, hasTimestamp = parsed, true
		case "v1":
			if value != "" {
				signatures = append(signatures, value)
			}
		}
	}
	if !hasTimestamp {
		return 0, nil, invalidSignature("no timestamp")
	}
	if len(signatures) == 0 {
		return 0, nil, invalidSignature("no v1 signature")
	}
	return timestamp, signatures, nil
}

func invalidSignature(reason string) error {
	return fmt.Errorf("%w: %s", application.ErrWebhookInvalidSignature, reason)
}

type stripeEvent struct {
	ID      string  `json:"id"`
	Type    *string `json:"type"`
	Created *int64  `json:"created"`
	Data    *struct {
		Object *struct {
			ID       string `json:"id"`
			Metadata *struct {
				PaymentID string `json:"payment_id"`
			} `json:"metadata"`
		} `json:"object"`
	} `json:"data"`
}

// Parse translates a verified Stripe event body. Call it only after Verify.
func (v *Verifier) Parse(rawBody []byte) (application.WebhookEvent, error) {
	var event stripeEvent
	if err := json.Unmarshal(rawBody, &event); err != nil {
		return application.WebhookEvent{}, fmt.Errorf("%w: body is not a Stripe event", application.ErrWebhookInvalidPayload)
	}
	if strings.TrimSpace(event.ID) == "" || event.Type == nil {
		return application.WebhookEvent{}, fmt.Errorf("%w: event has no id or type", application.ErrWebhookInvalidPayload)
	}
	eventType := *event.Type
	parsed := application.WebhookEvent{
		Provider:   ProviderID,
		EventID:    event.ID,
		EventType:  eventType,
		Outcome:    outcome(eventType),
		Reason:     reason(eventType),
		OccurredAt: v.now().UTC(),
	}
	if event.Created != nil {
		parsed.OccurredAt = time.Unix(*event.Created, 0).UTC()
	}
	if event.Data != nil && event.Data.Object != nil {
		parsed.ProviderReference = event.Data.Object.ID
		if event.Data.Object.Metadata != nil {
			parsed.PaymentID = paymentID(event.Data.Object.Metadata.PaymentID)
		}
	}
	return parsed, nil
}

func outcome(eventType string) application.WebhookOutcome {
	switch eventType {
	case "payment_intent.succeeded":
		return application.WebhookCompleted
	case "payment_intent.payment_failed", "payment_intent.canceled":
		return application.WebhookCancelled
	default:
		return application.WebhookIgnored
	}
}

func reason(eventType string) string {
	switch eventType {
	case "payment_intent.succeeded":
		return "Stripe reported payment success"
	case "payment_intent.payment_failed":
		return "Stripe reported payment failure"
	case "payment_intent.canceled":
		return "Stripe reported payment cancellation"
	default:
		return "Stripe reported " + eventType
	}
}

// paymentID returns the canonical lowercase UUID or "" when raw is not a
// UUID (the event is then not addressable).
func paymentID(raw string) domain.PaymentID {
	if len(raw) != 36 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return ""
			}
		default:
			if !isHex(c) {
				return ""
			}
		}
	}
	return domain.PaymentID(strings.ToLower(raw))
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
