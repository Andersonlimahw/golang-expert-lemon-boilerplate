package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	ProtectedPrefix = "lgpd:v1:"
	Redacted        = "[REDACTED]"
)

type QueryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Transaction interface {
	QueryRower
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// KeyStore returns a fresh, uncached DEK per call. A false result means a
// tombstone or missing key; callers must redact protected fields.
type KeyStore interface {
	KeyForWrite(context.Context, Transaction, uuid.UUID) ([]byte, bool, error)
	KeyForRead(context.Context, QueryRower, uuid.UUID) ([]byte, bool, error)
	Destroy(context.Context, Transaction, uuid.UUID, time.Time) error
}

func (p *Protector) Destroy(ctx context.Context, tx Transaction, subject uuid.UUID, at time.Time) error {
	return p.keys.Destroy(ctx, tx, subject, at)
}

type Registration struct {
	EventType    string
	SubjectField string
	Fields       []string
}

type Protector struct {
	keys   KeyStore
	byType map[string]Registration
}

func NewProtector(keys KeyStore, registrations ...Registration) (*Protector, error) {
	if keys == nil {
		return nil, errors.New("privacy: key store is required")
	}
	byType := make(map[string]Registration, len(registrations))
	for _, registration := range registrations {
		if registration.EventType == "" || registration.SubjectField == "" || len(registration.Fields) == 0 {
			return nil, errors.New("privacy: event type, subject field and personal fields are required")
		}
		if _, exists := byType[registration.EventType]; exists {
			return nil, fmt.Errorf("privacy: duplicate registration for %s", registration.EventType)
		}
		fields := append([]string(nil), registration.Fields...)
		byType[registration.EventType] = Registration{
			EventType: registration.EventType, SubjectField: registration.SubjectField, Fields: fields,
		}
	}
	return &Protector{keys: keys, byType: byType}, nil
}

// LockSubjectForWrite creates/locks the DEK row inside the transaction. It
// serializes any subject-scoped write with erasure and returns false when the
// key has already been destroyed.
func (p *Protector) LockSubjectForWrite(ctx context.Context, tx Transaction, subject uuid.UUID) (bool, error) {
	key, exists, err := p.keys.KeyForWrite(ctx, tx, subject)
	zero(key)
	return exists, err
}

func (p *Protector) Protect(ctx context.Context, tx Transaction, eventType string, raw json.RawMessage) (json.RawMessage, error) {
	registration, ok := p.byType[eventType]
	if !ok {
		return raw, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("privacy: decode %s payload: %w", eventType, err)
	}
	var subject uuid.UUID
	if err := json.Unmarshal(payload[registration.SubjectField], &subject); err != nil || subject == uuid.Nil {
		return nil, fmt.Errorf("privacy: %s has invalid subject field %q", eventType, registration.SubjectField)
	}
	var key []byte
	keyLoaded := false
	for _, field := range registration.Fields {
		encoded, exists := payload[field]
		if !exists || string(encoded) == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal(encoded, &value); err != nil {
			return nil, fmt.Errorf("privacy: %s field %q must be text", eventType, field)
		}
		if value == Redacted || value == "" {
			continue
		}
		if !keyLoaded {
			var hasKey bool
			var err error
			key, hasKey, err = p.keys.KeyForWrite(ctx, tx, subject)
			if err != nil {
				return nil, err
			}
			keyLoaded = true
			if !hasKey {
				key = nil
			}
		}
		if key == nil {
			payload[field], _ = json.Marshal(Redacted)
			continue
		}
		sealed, err := Seal(key, []byte(value), aad(eventType, field, subject))
		if err != nil {
			zero(key)
			return nil, err
		}
		payload[field], _ = json.Marshal(ProtectedPrefix + subject.String() + ":" + Encode(sealed))
	}
	zero(key)
	return json.Marshal(payload)
}

// Reveal decrypts protected values with the row's DEK; a missing or destroyed
// DEK returns the redaction marker. It never caches keys across calls.
func (p *Protector) Reveal(ctx context.Context, db QueryRower, eventType string, raw json.RawMessage) (json.RawMessage, error) {
	registration, ok := p.byType[eventType]
	if !ok {
		return raw, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("privacy: decode protected %s payload: %w", eventType, err)
	}
	var subject uuid.UUID
	foundProtectedField := false
	for _, field := range registration.Fields {
		encoded, exists := payload[field]
		if !exists {
			continue
		}
		var value string
		if err := json.Unmarshal(encoded, &value); err != nil || !strings.HasPrefix(value, ProtectedPrefix) {
			continue
		}
		foundProtectedField = true
		subjectText, sealedText, found := strings.Cut(strings.TrimPrefix(value, ProtectedPrefix), ":")
		if !found {
			return nil, fmt.Errorf("privacy: malformed protected %s field %q", eventType, field)
		}
		markerSubject, err := uuid.Parse(subjectText)
		if err != nil || markerSubject == uuid.Nil {
			return nil, fmt.Errorf("privacy: malformed subject in protected %s field %q", eventType, field)
		}
		if subject == uuid.Nil {
			if err := json.Unmarshal(payload[registration.SubjectField], &subject); err != nil || subject == uuid.Nil {
				return nil, fmt.Errorf("privacy: %s has invalid subject field %q", eventType, registration.SubjectField)
			}
		}
		if markerSubject != subject {
			return nil, fmt.Errorf("privacy: protected %s field %q belongs to a different subject", eventType, field)
		}
		sealed, err := Decode(sealedText)
		if err != nil {
			return nil, fmt.Errorf("privacy: malformed protected %s field %q", eventType, field)
		}
		key, exists, err := p.keys.KeyForRead(ctx, db, subject)
		if err != nil {
			return nil, err
		}
		if !exists {
			zero(key)
			payload[field], _ = json.Marshal(Redacted)
			continue
		}
		plaintext, err := Open(key, sealed, aad(eventType, field, subject))
		zero(key)
		if err != nil {
			return nil, fmt.Errorf("privacy: protected %s field %q: %w", eventType, field, ErrIntegrity)
		}
		payload[field], _ = json.Marshal(string(plaintext))
		zero(plaintext)
	}
	if !foundProtectedField {
		return raw, nil
	}
	return json.Marshal(payload)
}

func aad(eventType, field string, subject uuid.UUID) []byte {
	return []byte("lgpd-field|" + eventType + "|" + field + "|" + subject.String())
}

func zero(value []byte) {
	for i := range value {
		value[i] = 0
	}
}
