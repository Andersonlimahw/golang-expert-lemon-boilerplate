package domain

import (
	"encoding/json"
	"fmt"
)

// EventRecord is the persisted form of one event: stable name, schema version
// and JSON payload. Envelope fields (event id, stream position, metadata)
// belong to the event-store adapter.
type EventRecord struct {
	Name          string
	SchemaVersion int
	Payload       []byte
}

// Upcaster converts the JSON payload of one event name from FromVersion to
// FromVersion+1. Upcasters are pure byte transformations and run before
// decoding, so stored history is never rewritten.
type Upcaster interface {
	EventName() string
	FromVersion() int
	Upcast(payload []byte) ([]byte, error)
}

// MarshalEvent encodes an event at its current schema version.
func MarshalEvent(event Event) (EventRecord, error) {
	if event == nil {
		return EventRecord{}, fmt.Errorf("payments: cannot marshal a nil event")
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return EventRecord{}, fmt.Errorf("payments: marshal %s: %w", event.EventName(), err)
	}
	return EventRecord{Name: event.EventName(), SchemaVersion: event.SchemaVersion(), Payload: payload}, nil
}

// UpcastRecord applies upcasters one version at a time until the record
// reaches target. A missing step, a version below 1, or a version above target
// is an error; nothing is guessed.
func UpcastRecord(record EventRecord, target int, upcasters []Upcaster) (EventRecord, error) {
	if record.SchemaVersion < 1 {
		return EventRecord{}, fmt.Errorf("payments: %s has invalid schema version %d", record.Name, record.SchemaVersion)
	}
	if record.SchemaVersion > target {
		return EventRecord{}, fmt.Errorf("payments: %s schema version %d is newer than supported %d",
			record.Name, record.SchemaVersion, target)
	}
	for record.SchemaVersion < target {
		step := findUpcaster(upcasters, record.Name, record.SchemaVersion)
		if step == nil {
			return EventRecord{}, fmt.Errorf("payments: no upcaster for %s from schema version %d",
				record.Name, record.SchemaVersion)
		}
		payload, err := step.Upcast(record.Payload)
		if err != nil {
			return EventRecord{}, fmt.Errorf("payments: upcast %s from version %d: %w",
				record.Name, record.SchemaVersion, err)
		}
		record = EventRecord{Name: record.Name, SchemaVersion: record.SchemaVersion + 1, Payload: payload}
	}
	return record, nil
}

func findUpcaster(upcasters []Upcaster, name string, from int) Upcaster {
	for _, candidate := range upcasters {
		if candidate != nil && candidate.EventName() == name && candidate.FromVersion() == from {
			return candidate
		}
	}
	return nil
}

// UnmarshalEvent upcasts a record to CurrentEventSchemaVersion and decodes it
// into the matching event type.
func UnmarshalEvent(record EventRecord, upcasters ...Upcaster) (Event, error) {
	record, err := UpcastRecord(record, CurrentEventSchemaVersion, upcasters)
	if err != nil {
		return nil, err
	}
	switch record.Name {
	case EventPaymentInitiated:
		return decodeEvent[PaymentInitiated](record)
	case EventPaymentHeldForReview:
		return decodeEvent[PaymentHeldForReview](record)
	case EventPaymentReleasedFromReview:
		return decodeEvent[PaymentReleasedFromReview](record)
	case EventPaymentRejectedInReview:
		return decodeEvent[PaymentRejectedInReview](record)
	case EventPaymentCompleted:
		return decodeEvent[PaymentCompleted](record)
	case EventPaymentCancelled:
		return decodeEvent[PaymentCancelled](record)
	case EventPaymentProviderIntentCreated:
		return decodeEvent[PaymentProviderIntentCreated](record)
	}
	return nil, fmt.Errorf("payments: unknown event name %q", record.Name)
}

func decodeEvent[E Event](record EventRecord) (Event, error) {
	var event E
	if err := json.Unmarshal(record.Payload, &event); err != nil {
		return nil, fmt.Errorf("payments: decode %s: %w", record.Name, err)
	}
	if event.AggregateID() == "" {
		return nil, fmt.Errorf("payments: decode %s: missing paymentId", record.Name)
	}
	return event, nil
}
