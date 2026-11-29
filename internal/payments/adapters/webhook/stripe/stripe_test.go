package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/webhook"
)

const (
	secret        = "whsec_test_secret"
	now           = int64(1_700_000_000)
	testPaymentID = "11111111-2222-3333-4444-555555555555"
)

func clock() time.Time { return time.Unix(now, 0) }

func hexHMAC(key string, timestamp int64, body string) string {
	mac := hmac.New(sha256.New, []byte(key))
	fmt.Fprintf(mac, "%d.%s", timestamp, body)
	return hex.EncodeToString(mac.Sum(nil))
}

func eventBody(eventType string) string {
	return fmt.Sprintf(`{"id":"evt_test_1","object":"event","type":"%s","created":%d,
 "data":{"object":{"id":"pi_test_1","object":"payment_intent","status":"succeeded",
 "metadata":{"payment_id":"%s"}}}}`, eventType, now, testPaymentID)
}

func newVerifier(t *testing.T) *Verifier {
	t.Helper()
	v, err := NewVerifier(secret, WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func request(body, signature string) webhook.Request {
	header := http.Header{}
	if signature != "" {
		header.Set("stripe-signature", signature) // canonicalized, looked up case-insensitively
	}
	return webhook.Request{RawBody: []byte(body), Header: header}
}

func TestVerifySignature(t *testing.T) {
	body := eventBody("payment_intent.succeeded")
	valid := hexHMAC(secret, now, body)
	cases := []struct {
		name   string
		body   string
		header string
		ok     bool
	}{
		{"valid", body, fmt.Sprintf("t=%d,v1=%s", now, valid), true},
		{"uppercase hex and spaces", body, fmt.Sprintf(" t=%d , v1=%s ", now, strings.ToUpper(valid)), true},
		{"multiple v1 with one valid", body, fmt.Sprintf("t=%d,v1=%s,v1=%s", now, hexHMAC("whsec_old", now, body), valid), true},
		{"v0 and unknown entries ignored", body, fmt.Sprintf("t=%d,v0=abc,foo,=x,v1=%s", now, valid), true},
		{"edge of past tolerance", body, fmt.Sprintf("t=%d,v1=%s", now-300, hexHMAC(secret, now-300, body)), true},
		{"edge of future tolerance", body, fmt.Sprintf("t=%d,v1=%s", now+300, hexHMAC(secret, now+300, body)), true},
		{"wrong secret", body, fmt.Sprintf("t=%d,v1=%s", now, hexHMAC("whsec_other", now, body)), false},
		{"tampered body", body + " ", fmt.Sprintf("t=%d,v1=%s", now, valid), false},
		{"expired", body, fmt.Sprintf("t=%d,v1=%s", now-301, hexHMAC(secret, now-301, body)), false},
		{"expired six minutes", body, fmt.Sprintf("t=%d,v1=%s", now-360, hexHMAC(secret, now-360, body)), false},
		{"future skew", body, fmt.Sprintf("t=%d,v1=%s", now+301, hexHMAC(secret, now+301, body)), false},
		{"signed with another timestamp", body, fmt.Sprintf("t=%d,v1=%s", now, hexHMAC(secret, now-1, body)), false},
		{"missing t", body, "v1=" + valid, false},
		{"missing v1", body, fmt.Sprintf("t=%d", now), false},
		{"only v0", body, fmt.Sprintf("t=%d,v0=%s", now, valid), false},
		{"empty v1", body, fmt.Sprintf("t=%d,v1=", now), false},
		{"non-numeric t", body, "t=abc,v1=" + valid, false},
		{"duplicate t", body, fmt.Sprintf("t=%d,t=%d,v1=%s", now, now, valid), false},
		{"extreme negative t", body, "t=-9223372036854775808,v1=" + valid, false},
		{"extreme positive t", body, "t=9223372036854775807,v1=" + valid, false},
		{"truncated signature", body, fmt.Sprintf("t=%d,v1=%s", now, valid[:63]), false},
		{"missing header", body, "", false},
		{"garbage header", body, "garbage", false},
	}
	v := newVerifier(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := v.VerifyAndParse(request(tc.body, tc.header))
			if tc.ok && err != nil {
				t.Fatalf("want valid, got %v", err)
			}
			if !tc.ok {
				if !errors.Is(err, webhook.ErrInvalidSignature) {
					t.Fatalf("err = %v, want ErrInvalidSignature", err)
				}
				if strings.Contains(err.Error(), secret) || (len(tc.header) > 10 && strings.Contains(err.Error(), tc.header)) {
					t.Fatalf("error leaks secret or header: %v", err)
				}
			}
		})
	}
}

func TestVerifyUsesExactRawBytes(t *testing.T) {
	// Non-UTF-8 bytes are signed as-is; nothing re-encodes the body.
	body := string([]byte{'{', 0xff, 0xfe, '}'})
	err := newVerifier(t).Verify(fmt.Sprintf("t=%d,v1=%s", now, hexHMAC(secret, now, body)), []byte(body))
	if err != nil {
		t.Fatalf("raw bytes: %v", err)
	}
}

func TestConfigurableTolerance(t *testing.T) {
	v, err := NewVerifier(secret, WithClock(clock), WithTolerance(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	body := eventBody("payment_intent.succeeded")
	if err := v.Verify(fmt.Sprintf("t=%d,v1=%s", now-61, hexHMAC(secret, now-61, body)), []byte(body)); !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Fatalf("61s old with 1m tolerance: %v", err)
	}
	if _, err := NewVerifier(secret, WithTolerance(0)); err == nil {
		t.Fatal("zero tolerance must be rejected")
	}
	if _, err := NewVerifier("  "); err == nil {
		t.Fatal("blank secret must be rejected")
	}
}

func TestParseMapsEventTypes(t *testing.T) {
	cases := map[string]webhook.Outcome{
		"payment_intent.succeeded":      webhook.OutcomeCompleted,
		"payment_intent.payment_failed": webhook.OutcomeCancelled,
		"payment_intent.canceled":       webhook.OutcomeCancelled,
		"charge.refunded":               webhook.OutcomeIgnored,
		"payment_intent.created":        webhook.OutcomeIgnored,
	}
	v := newVerifier(t)
	for eventType, want := range cases {
		body := eventBody(eventType)
		event, err := v.VerifyAndParse(request(body, fmt.Sprintf("t=%d,v1=%s", now, hexHMAC(secret, now, body))))
		if err != nil {
			t.Fatalf("%s: %v", eventType, err)
		}
		if event.Outcome != want {
			t.Errorf("%s: outcome = %s, want %s", eventType, event.Outcome, want)
		}
		if event.Provider != "stripe" || event.EventID != "evt_test_1" || event.EventType != eventType ||
			event.PaymentID != testPaymentID || event.ProviderReference != "pi_test_1" ||
			!event.OccurredAt.Equal(time.Unix(now, 0)) || event.Reason == "" {
			t.Errorf("%s: event = %+v", eventType, event)
		}
	}
}

func TestParsePayloadEdgeCases(t *testing.T) {
	v := newVerifier(t)
	for name, body := range map[string]string{
		"not json":     "{not json",
		"missing id":   `{"type":"payment_intent.succeeded"}`,
		"blank id":     `{"id":"  ","type":"payment_intent.succeeded"}`,
		"missing type": `{"id":"evt_1"}`,
	} {
		_, err := v.VerifyAndParse(request(body, fmt.Sprintf("t=%d,v1=%s", now, hexHMAC(secret, now, body))))
		if !errors.Is(err, webhook.ErrInvalidPayload) || errors.Is(err, webhook.ErrInvalidSignature) {
			t.Errorf("%s: err = %v, want ErrInvalidPayload", name, err)
		}
	}

	// No data, no created, metadata payment_id not a UUID: still a valid,
	// unaddressable event stamped with the clock.
	event, err := v.Parse([]byte(`{"id":"evt_2","type":"payment_intent.succeeded","data":{"object":{"id":"pi_2","metadata":{"payment_id":"nope"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if event.PaymentID != "" || event.ProviderReference != "pi_2" || !event.OccurredAt.Equal(clock()) {
		t.Fatalf("event = %+v", event)
	}
	event, err = v.Parse([]byte(`{"id":"evt_3","type":"x","data":{"object":{"metadata":{"payment_id":"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"}}}}`))
	if err != nil || event.PaymentID != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatalf("uppercase UUID: %+v %v", event, err)
	}
}

func TestRegistry(t *testing.T) {
	v := newVerifier(t)
	registry, err := webhook.NewRegistry(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stripe", " Stripe "} {
		got, err := registry.Lookup(name)
		if err != nil || got != v {
			t.Fatalf("Lookup(%q) = %v, %v", name, got, err)
		}
	}
	for _, name := range []string{"", "adyen", "strip"} {
		if _, err := registry.Lookup(name); !errors.Is(err, webhook.ErrUnknownProvider) {
			t.Fatalf("Lookup(%q) err = %v, want ErrUnknownProvider", name, err)
		}
	}
	if _, err := webhook.NewRegistry(v, newVerifier(t)); err == nil {
		t.Fatal("duplicate provider must be rejected")
	}
}
