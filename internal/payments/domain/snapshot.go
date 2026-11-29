package domain

import (
	"errors"
	"fmt"
	"time"
)

// SnapshotSchemaVersion is the schema version of Snapshot.State. Snapshots are
// a disposable cache: a snapshot with another schema version is rejected with
// ErrIncompatibleSnapshot and the caller replays the full stream instead.
const SnapshotSchemaVersion = 1

// ErrIncompatibleSnapshot reports a snapshot the current code cannot restore.
var ErrIncompatibleSnapshot = errors.New("payments: incompatible snapshot")

// Snapshot captures committed aggregate state at a stream version.
type Snapshot struct {
	SchemaVersion int           `json:"schemaVersion"`
	StreamVersion int64         `json:"streamVersion"`
	State         SnapshotState `json:"state"`
}

// SnapshotState is the serializable payment state. It holds only primitive
// fields so the JSON shape is explicit and stable.
type SnapshotState struct {
	ID                PaymentID  `json:"id"`
	UserID            UserID     `json:"userId"`
	Amount            string     `json:"amount"`
	Currency          string     `json:"currency"`
	Description       string     `json:"description,omitempty"`
	Status            Status     `json:"status"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	ScreeningReason   string     `json:"screeningReason,omitempty"`
	HeldReason        string     `json:"heldReason,omitempty"`
	ReviewerID        UserID     `json:"reviewerId,omitempty"`
	ReviewedAt        *time.Time `json:"reviewedAt,omitempty"`
	Provider          string     `json:"provider,omitempty"`
	ProviderReference string     `json:"providerReference,omitempty"`
}

// TakeSnapshot captures committed state. It fails while events are
// uncommitted, so a snapshot never runs ahead of the stream.
func (p *Payment) TakeSnapshot() (Snapshot, error) {
	if p.id == "" || p.version < 1 {
		return Snapshot{}, fmt.Errorf("payments: cannot snapshot an empty payment")
	}
	if len(p.uncommitted) > 0 {
		return Snapshot{}, fmt.Errorf("payments: cannot snapshot payment %s with uncommitted events", p.id)
	}
	state := SnapshotState{
		ID:                p.id,
		UserID:            p.userID,
		Amount:            p.money.Amount().String(),
		Currency:          p.money.Currency().String(),
		Description:       p.description,
		Status:            p.status,
		CreatedAt:         p.createdAt,
		UpdatedAt:         p.updatedAt,
		ScreeningReason:   p.screeningReason,
		HeldReason:        p.heldReason,
		ReviewerID:        p.reviewerID,
		Provider:          p.provider,
		ProviderReference: p.providerReference,
	}
	if !p.reviewedAt.IsZero() {
		reviewedAt := p.reviewedAt
		state.ReviewedAt = &reviewedAt
	}
	return Snapshot{SchemaVersion: SnapshotSchemaVersion, StreamVersion: p.version, State: state}, nil
}

// RestoreFromSnapshot rebuilds a payment from a snapshot plus the events
// appended after it (stream positions StreamVersion+1 onwards).
func RestoreFromSnapshot(snapshot Snapshot, tail []Event) (*Payment, error) {
	if snapshot.SchemaVersion != SnapshotSchemaVersion {
		return nil, fmt.Errorf("%w: schema version %d, want %d",
			ErrIncompatibleSnapshot, snapshot.SchemaVersion, SnapshotSchemaVersion)
	}
	state := snapshot.State
	if snapshot.StreamVersion < 1 || state.ID == "" || state.UserID == "" || !state.Status.Valid() {
		return nil, fmt.Errorf("%w: invalid state", ErrIncompatibleSnapshot)
	}
	money, err := NewMoney(state.Amount, state.Currency)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIncompatibleSnapshot, err)
	}
	payment := &Payment{
		id:                state.ID,
		userID:            state.UserID,
		money:             money,
		description:       state.Description,
		status:            state.Status,
		createdAt:         state.CreatedAt,
		updatedAt:         state.UpdatedAt,
		screeningReason:   state.ScreeningReason,
		heldReason:        state.HeldReason,
		reviewerID:        state.ReviewerID,
		provider:          state.Provider,
		providerReference: state.ProviderReference,
		version:           snapshot.StreamVersion,
	}
	if state.ReviewedAt != nil {
		payment.reviewedAt = *state.ReviewedAt
	}
	if err := payment.replay(tail); err != nil {
		return nil, err
	}
	return payment, nil
}
