package eventstore

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRegistryUpcastsThroughEveryStep(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("payments.payment-initiated", 3); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterUpcaster("payments.payment-initiated", 1, func(json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"v":2}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterUpcaster("payments.payment-initiated", 2, func(in json.RawMessage) (json.RawMessage, error) {
		if string(in) != `{"v":2}` {
			t.Errorf("step 2 received %s", in)
		}
		return json.RawMessage(`{"v":3}`), nil
	}); err != nil {
		t.Fatal(err)
	}

	payload, version, err := registry.Upcast("payments.payment-initiated", 1, json.RawMessage(`{"v":1}`))
	if err != nil || version != 3 || string(payload) != `{"v":3}` {
		t.Fatalf("Upcast = (%s, %d, %v), want ({\"v\":3}, 3, nil)", payload, version, err)
	}
	if _, _, err := registry.Upcast("payments.payment-initiated", 4, json.RawMessage(`{}`)); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("newer stored version error = %v, want ErrSchemaVersion", err)
	}
	payload, version, err = registry.Upcast("other.module-event", 7, json.RawMessage(`{"x":1}`))
	if err != nil || version != 7 || string(payload) != `{"x":1}` {
		t.Fatalf("unregistered type must pass through, got (%s, %d, %v)", payload, version, err)
	}
}

func TestRegistryRejectsInvalidRegistrations(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register("identity.user-registered", 2); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register("identity.user-registered", 2); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("duplicate registration error = %v", err)
	}
	if err := registry.Register("x", 0); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("zero version error = %v", err)
	}
	if err := registry.RegisterUpcaster("identity.user-registered", 2, func(in json.RawMessage) (json.RawMessage, error) { return in, nil }); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("upcaster at current version error = %v", err)
	}
	if err := registry.RegisterUpcaster("missing", 1, func(in json.RawMessage) (json.RawMessage, error) { return in, nil }); !errors.Is(err, ErrUnknownEventType) {
		t.Fatalf("unknown type upcaster error = %v", err)
	}
	if _, _, err := registry.Upcast("identity.user-registered", 1, json.RawMessage(`{}`)); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("missing upcaster error = %v", err)
	}
}
