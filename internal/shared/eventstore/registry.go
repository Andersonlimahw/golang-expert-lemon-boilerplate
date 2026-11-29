package eventstore

import (
	"encoding/json"
	"fmt"
	"sync"
)

// Upcaster converts a payload stored at schema version N into version N+1.
// It must be pure: it runs on every read of an old event and never writes the
// converted bytes back, because event_store rows are immutable.
type Upcaster func(payload json.RawMessage) (json.RawMessage, error)

type registration struct {
	current   int
	upcasters map[int]Upcaster // keyed by the source schema version
}

// Registry records every stable event type name with its current schema
// version and the upcasters that lift older stored versions to it. Build it at
// startup; it is safe for concurrent use afterwards.
type Registry struct {
	mu    sync.RWMutex
	types map[string]*registration
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{types: make(map[string]*registration)}
}

// Register declares eventType with its current schema version. Registering
// the same type twice is an error so two modules cannot silently disagree.
func (r *Registry) Register(eventType string, currentSchemaVersion int) error {
	if eventType == "" || len(eventType) > maxEventTypeLength {
		return fmt.Errorf("%w: event type must have 1..%d characters", ErrInvalidEvent, maxEventTypeLength)
	}
	if currentSchemaVersion < 1 {
		return fmt.Errorf("%w: schema version of %s must be positive", ErrInvalidEvent, eventType)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.types[eventType]; exists {
		return fmt.Errorf("%w: event type %s is already registered", ErrInvalidEvent, eventType)
	}
	r.types[eventType] = &registration{current: currentSchemaVersion, upcasters: make(map[int]Upcaster)}
	return nil
}

// RegisterUpcaster adds the step that lifts eventType from fromVersion to
// fromVersion+1. fromVersion must be lower than the registered current version.
func (r *Registry) RegisterUpcaster(eventType string, fromVersion int, upcaster Upcaster) error {
	if upcaster == nil {
		return fmt.Errorf("%w: nil upcaster for %s", ErrInvalidEvent, eventType)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	reg, ok := r.types[eventType]
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownEventType, eventType)
	}
	if fromVersion < 1 || fromVersion >= reg.current {
		return fmt.Errorf("%w: upcaster for %s must start below current version %d", ErrSchemaVersion, eventType, reg.current)
	}
	if _, exists := reg.upcasters[fromVersion]; exists {
		return fmt.Errorf("%w: upcaster %s v%d already registered", ErrInvalidEvent, eventType, fromVersion)
	}
	reg.upcasters[fromVersion] = upcaster
	return nil
}

// CurrentVersion returns the current schema version of eventType.
func (r *Registry) CurrentVersion(eventType string) (int, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.types[eventType]
	if !ok {
		return 0, false
	}
	return reg.current, true
}

// Upcast lifts payload from storedVersion to the current version of
// eventType. Unregistered types are returned unchanged so a reader that only
// knows its own module's events can still tail the shared store.
func (r *Registry) Upcast(eventType string, storedVersion int, payload json.RawMessage) (json.RawMessage, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.types[eventType]
	if !ok {
		return payload, storedVersion, nil
	}
	if storedVersion > reg.current {
		return nil, 0, fmt.Errorf("%w: %s v%d is newer than supported v%d", ErrSchemaVersion, eventType, storedVersion, reg.current)
	}
	for version := storedVersion; version < reg.current; version++ {
		upcaster, ok := reg.upcasters[version]
		if !ok {
			return nil, 0, fmt.Errorf("%w: no upcaster for %s v%d", ErrSchemaVersion, eventType, version)
		}
		next, err := upcaster(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("upcast %s v%d: %w", eventType, version, err)
		}
		payload = next
	}
	return payload, reg.current, nil
}
