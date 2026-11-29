package outbox

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestBackoffDelayIsExponentialJitteredAndCapped(t *testing.T) {
	backoff := Backoff{Base: time.Second, Max: 300 * time.Second, Jitter: 2 * time.Second,
		Rand: func(n int64) int64 { return n / 2 }} // fixed 1s jitter
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{0, 2 * time.Second},
		{1, 2 * time.Second},
		{2, 3 * time.Second},
		{3, 5 * time.Second},
		{9, 257 * time.Second},
		{10, 300 * time.Second}, // 512s capped
		{1000, 300 * time.Second},
	}
	for _, tc := range cases {
		if got := backoff.Delay(tc.attempts); got != tc.want {
			t.Errorf("Delay(%d) = %s, want %s", tc.attempts, got, tc.want)
		}
	}
	noJitter := Backoff{Base: 100 * time.Millisecond, Max: time.Second}
	if got := noJitter.Delay(3); got != 400*time.Millisecond {
		t.Errorf("Delay without jitter = %s", got)
	}
	random := DefaultBackoff()
	for range 100 {
		if got := random.Delay(1); got < time.Second || got >= 3*time.Second {
			t.Fatalf("default Delay(1) = %s, want [1s,3s)", got)
		}
	}
}

func TestPrepareValidatesAndStoresRoutingKey(t *testing.T) {
	valid := Message{
		AggregateType: "Payment",
		AggregateID:   uuid.New(),
		EventType:     "PaymentCreated",
		RoutingKey:    "payment.created",
		Payload:       json.RawMessage(`{"paymentId":"x"}`),
		Headers:       map[string]string{HeaderCorrelationID: "corr-1"},
	}
	msg, headers, err := prepare(valid)
	if err != nil {
		t.Fatal(err)
	}
	if msg.ID == uuid.Nil || msg.OccurredAt.IsZero() {
		t.Fatal("prepare must fill id and occurred_at")
	}
	var decoded map[string]string
	if err := json.Unmarshal(headers, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded[HeaderRoutingKey] != "payment.created" || decoded[HeaderCorrelationID] != "corr-1" {
		t.Fatalf("stored headers = %v", decoded)
	}

	for name, mutate := range map[string]func(*Message){
		"no routing key (event-store-only events)": func(m *Message) { m.RoutingKey = "" },
		"no aggregate type":                        func(m *Message) { m.AggregateType = "" },
		"no aggregate id":                          func(m *Message) { m.AggregateID = uuid.Nil },
		"no event type":                            func(m *Message) { m.EventType = "" },
		"invalid payload":                          func(m *Message) { m.Payload = json.RawMessage(`{`) },
		"long routing key":                         func(m *Message) { m.RoutingKey = strings.Repeat("k", 256) },
	} {
		candidate := valid
		mutate(&candidate)
		if _, _, err := prepare(candidate); !errors.Is(err, ErrInvalidMessage) {
			t.Errorf("%s: error = %v, want ErrInvalidMessage", name, err)
		}
	}
}

func TestTruncateKeepsUTF8Boundaries(t *testing.T) {
	if got := truncate("short", 10); got != "short" {
		t.Fatalf("truncate short = %q", got)
	}
	got := truncate(strings.Repeat("é", 10), 5) // 2 bytes per rune
	if got != "éé" {
		t.Fatalf("truncate multibyte = %q", got)
	}
}
