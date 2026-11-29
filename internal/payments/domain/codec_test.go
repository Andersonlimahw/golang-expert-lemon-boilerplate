package domain

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestEventNamesAreStable(t *testing.T) {
	want := map[Event]string{
		PaymentInitiated{}:             "payments.payment-initiated",
		PaymentHeldForReview{}:         "payments.payment-held-for-review",
		PaymentReleasedFromReview{}:    "payments.payment-released-from-review",
		PaymentRejectedInReview{}:      "payments.payment-rejected-in-review",
		PaymentCompleted{}:             "payments.payment-completed",
		PaymentCancelled{}:             "payments.payment-cancelled",
		PaymentProviderIntentCreated{}: "payments.payment-provider-intent-created",
	}
	for event, name := range want {
		if event.EventName() != name || event.SchemaVersion() != 1 {
			t.Fatalf("%T = %s v%d, want %s v1", event, event.EventName(), event.SchemaVersion(), name)
		}
	}
}

func TestCodecRoundTrip(t *testing.T) {
	at := time.Date(2026, 11, 29, 12, 0, 0, 123456000, time.UTC)
	events := []Event{
		PaymentInitiated{PaymentID: pid, UserID: owner, Amount: "10.00", Currency: "BRL", Description: "d", At: at},
		PaymentHeldForReview{PaymentID: pid, UserID: owner, Amount: "10.00", Currency: "BRL", Reason: "down", At: at},
		PaymentReleasedFromReview{PaymentID: pid, UserID: owner, Amount: "10.00", Currency: "BRL", ReviewerID: reviewer, At: at},
		PaymentRejectedInReview{PaymentID: pid, UserID: owner, ReviewerID: reviewer, Reason: "no", At: at},
		PaymentCompleted{PaymentID: pid, UserID: owner, At: at},
		PaymentCancelled{PaymentID: pid, UserID: owner, Reason: DefaultCancellationReason, At: at},
		PaymentProviderIntentCreated{PaymentID: pid, Provider: "stripe", ProviderReference: "pi_1", At: at},
	}
	for _, event := range events {
		t.Run(event.EventName(), func(t *testing.T) {
			record, err := MarshalEvent(event)
			if err != nil {
				t.Fatal(err)
			}
			if record.Name != event.EventName() || record.SchemaVersion != 1 {
				t.Fatalf("record header = %s v%d", record.Name, record.SchemaVersion)
			}
			if !bytes.Contains(record.Payload, []byte(`"occurredAt"`)) || !bytes.Contains(record.Payload, []byte(`"paymentId"`)) {
				t.Fatalf("payload lacks stable field names: %s", record.Payload)
			}
			decoded, err := UnmarshalEvent(record)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(decoded, event) {
				t.Fatalf("decoded %#v, want %#v", decoded, event)
			}
		})
	}
}

func TestCodecRejectsBadRecords(t *testing.T) {
	if _, err := MarshalEvent(nil); err == nil {
		t.Fatal("nil event must fail")
	}
	tests := map[string]EventRecord{
		"unknown name":      {Name: "payments.payment-exploded", SchemaVersion: 1, Payload: []byte(`{"paymentId":"x"}`)},
		"future version":    {Name: EventPaymentCompleted, SchemaVersion: 2, Payload: []byte(`{"paymentId":"x"}`)},
		"version zero":      {Name: EventPaymentCompleted, SchemaVersion: 0, Payload: []byte(`{"paymentId":"x"}`)},
		"malformed json":    {Name: EventPaymentCompleted, SchemaVersion: 1, Payload: []byte(`{`)},
		"missing paymentId": {Name: EventPaymentCompleted, SchemaVersion: 1, Payload: []byte(`{}`)},
	}
	for name, record := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := UnmarshalEvent(record); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

type renameUpcaster struct {
	from     int
	old, new string
	fail     bool
}

func (u renameUpcaster) EventName() string { return EventPaymentCancelled }
func (u renameUpcaster) FromVersion() int  { return u.from }
func (u renameUpcaster) Upcast(payload []byte) ([]byte, error) {
	if u.fail {
		return nil, errors.New("boom")
	}
	return []byte(strings.Replace(string(payload), u.old, u.new, 1)), nil
}

func TestUpcastChain(t *testing.T) {
	record := EventRecord{
		Name: EventPaymentCancelled, SchemaVersion: 1,
		Payload: []byte(`{"paymentId":"p","why":"x"}`),
	}
	chain := []Upcaster{
		renameUpcaster{from: 2, old: `"cause"`, new: `"reason"`},
		renameUpcaster{from: 1, old: `"why"`, new: `"cause"`},
	}
	upcast, err := UpcastRecord(record, 3, chain)
	if err != nil {
		t.Fatal(err)
	}
	if upcast.SchemaVersion != 3 || string(upcast.Payload) != `{"paymentId":"p","reason":"x"}` {
		t.Fatalf("upcast = v%d %s", upcast.SchemaVersion, upcast.Payload)
	}
	if string(record.Payload) != `{"paymentId":"p","why":"x"}` {
		t.Fatal("upcasting must not mutate the stored record")
	}
	if _, err := UpcastRecord(record, 3, chain[:1]); err == nil {
		t.Fatal("a missing step must fail")
	}
	if _, err := UpcastRecord(record, 2, []Upcaster{renameUpcaster{from: 1, fail: true}}); err == nil {
		t.Fatal("a failing upcaster must fail")
	}
	same, err := UpcastRecord(record, 1, nil)
	if err != nil || same.SchemaVersion != 1 {
		t.Fatalf("no-op upcast = %+v, %v", same, err)
	}
}
