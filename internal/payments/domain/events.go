package domain

import "time"

// Stable event names. They are persisted in the event store and must never
// change; evolve payloads with a new schema version plus an Upcaster instead.
const (
	EventPaymentInitiated             = "payments.payment-initiated"
	EventPaymentHeldForReview         = "payments.payment-held-for-review"
	EventPaymentReleasedFromReview    = "payments.payment-released-from-review"
	EventPaymentRejectedInReview      = "payments.payment-rejected-in-review"
	EventPaymentCompleted             = "payments.payment-completed"
	EventPaymentCancelled             = "payments.payment-cancelled"
	EventPaymentProviderIntentCreated = "payments.payment-provider-intent-created"
)

// CurrentEventSchemaVersion is the schema version every event is written with.
const CurrentEventSchemaVersion = 1

// PaymentID identifies a payment stream (a UUID string at the edges).
type PaymentID string

// UserID identifies a user (a UUID string at the edges).
type UserID string

// Event is a payment domain event. Event IDs and stream positions are
// envelope data assigned by the event store, not by the pure domain.
type Event interface {
	EventName() string
	SchemaVersion() int
	AggregateID() PaymentID
	OccurredAt() time.Time
	paymentEvent()
}

// PaymentInitiated: screening cleared the payment; it starts PENDING.
type PaymentInitiated struct {
	PaymentID   PaymentID `json:"paymentId"`
	UserID      UserID    `json:"userId"`
	Amount      string    `json:"amount"`
	Currency    string    `json:"currency"`
	Description string    `json:"description,omitempty"`
	At          time.Time `json:"occurredAt"`
}

// PaymentHeldForReview: screening could not decide; it starts UNDER_REVIEW.
// It is not an approval and must not be announced as created.
type PaymentHeldForReview struct {
	PaymentID   PaymentID `json:"paymentId"`
	UserID      UserID    `json:"userId"`
	Amount      string    `json:"amount"`
	Currency    string    `json:"currency"`
	Description string    `json:"description,omitempty"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"occurredAt"`
}

// PaymentReleasedFromReview: a reviewer approved a held payment (-> PENDING).
type PaymentReleasedFromReview struct {
	PaymentID   PaymentID `json:"paymentId"`
	UserID      UserID    `json:"userId"`
	Amount      string    `json:"amount"`
	Currency    string    `json:"currency"`
	Description string    `json:"description,omitempty"`
	ReviewerID  UserID    `json:"reviewerId"`
	At          time.Time `json:"occurredAt"`
}

// PaymentRejectedInReview: a reviewer rejected a held payment (-> CANCELLED).
type PaymentRejectedInReview struct {
	PaymentID  PaymentID `json:"paymentId"`
	UserID     UserID    `json:"userId"`
	ReviewerID UserID    `json:"reviewerId"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"occurredAt"`
}

// PaymentCompleted: the owner confirmed a PENDING payment (-> COMPLETED).
type PaymentCompleted struct {
	PaymentID PaymentID `json:"paymentId"`
	UserID    UserID    `json:"userId"`
	At        time.Time `json:"occurredAt"`
}

// PaymentCancelled: a PENDING or UNDER_REVIEW payment was cancelled.
type PaymentCancelled struct {
	PaymentID PaymentID `json:"paymentId"`
	UserID    UserID    `json:"userId"`
	Reason    string    `json:"reason,omitempty"`
	At        time.Time `json:"occurredAt"`
}

// PaymentProviderIntentCreated: the PSP accepted a PENDING payment. The status
// stays PENDING until a verified webhook settles it. No credentials here.
type PaymentProviderIntentCreated struct {
	PaymentID         PaymentID `json:"paymentId"`
	Provider          string    `json:"provider"`
	ProviderReference string    `json:"providerReference"`
	At                time.Time `json:"occurredAt"`
}

func (PaymentInitiated) EventName() string             { return EventPaymentInitiated }
func (PaymentHeldForReview) EventName() string         { return EventPaymentHeldForReview }
func (PaymentReleasedFromReview) EventName() string    { return EventPaymentReleasedFromReview }
func (PaymentRejectedInReview) EventName() string      { return EventPaymentRejectedInReview }
func (PaymentCompleted) EventName() string             { return EventPaymentCompleted }
func (PaymentCancelled) EventName() string             { return EventPaymentCancelled }
func (PaymentProviderIntentCreated) EventName() string { return EventPaymentProviderIntentCreated }

func (PaymentInitiated) SchemaVersion() int             { return CurrentEventSchemaVersion }
func (PaymentHeldForReview) SchemaVersion() int         { return CurrentEventSchemaVersion }
func (PaymentReleasedFromReview) SchemaVersion() int    { return CurrentEventSchemaVersion }
func (PaymentRejectedInReview) SchemaVersion() int      { return CurrentEventSchemaVersion }
func (PaymentCompleted) SchemaVersion() int             { return CurrentEventSchemaVersion }
func (PaymentCancelled) SchemaVersion() int             { return CurrentEventSchemaVersion }
func (PaymentProviderIntentCreated) SchemaVersion() int { return CurrentEventSchemaVersion }

func (e PaymentInitiated) AggregateID() PaymentID             { return e.PaymentID }
func (e PaymentHeldForReview) AggregateID() PaymentID         { return e.PaymentID }
func (e PaymentReleasedFromReview) AggregateID() PaymentID    { return e.PaymentID }
func (e PaymentRejectedInReview) AggregateID() PaymentID      { return e.PaymentID }
func (e PaymentCompleted) AggregateID() PaymentID             { return e.PaymentID }
func (e PaymentCancelled) AggregateID() PaymentID             { return e.PaymentID }
func (e PaymentProviderIntentCreated) AggregateID() PaymentID { return e.PaymentID }

func (e PaymentInitiated) OccurredAt() time.Time             { return e.At }
func (e PaymentHeldForReview) OccurredAt() time.Time         { return e.At }
func (e PaymentReleasedFromReview) OccurredAt() time.Time    { return e.At }
func (e PaymentRejectedInReview) OccurredAt() time.Time      { return e.At }
func (e PaymentCompleted) OccurredAt() time.Time             { return e.At }
func (e PaymentCancelled) OccurredAt() time.Time             { return e.At }
func (e PaymentProviderIntentCreated) OccurredAt() time.Time { return e.At }

func (PaymentInitiated) paymentEvent()             {}
func (PaymentHeldForReview) paymentEvent()         {}
func (PaymentReleasedFromReview) paymentEvent()    {}
func (PaymentRejectedInReview) paymentEvent()      {}
func (PaymentCompleted) paymentEvent()             {}
func (PaymentCancelled) paymentEvent()             {}
func (PaymentProviderIntentCreated) paymentEvent() {}
