package messaging

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestResolveURLPrecedence(t *testing.T) {
	got, err := ResolveURL(env(map[string]string{
		EnvRabbitMQURL:  "amqp://app:first@rabbit:5672/",
		EnvCloudAMQPURL: "amqps://app:second@cloud:5671/vhost",
	}))
	if err != nil || got != "amqp://app:first@rabbit:5672/" {
		t.Fatalf("RABBITMQ_URL must win, got %q %v", got, err)
	}
	got, err = ResolveURL(env(map[string]string{
		EnvRabbitMQURL:  "   ",
		EnvCloudAMQPURL: " amqps://app:second@cloud:5671/vhost ",
	}))
	if err != nil || got != "amqps://app:second@cloud:5671/vhost" {
		t.Fatalf("CLOUDAMQP_URL fallback, got %q %v", got, err)
	}
	if _, err := ResolveURL(env(nil)); !errors.Is(err, ErrMissingURL) {
		t.Fatalf("missing error = %v", err)
	}
	_, err = ResolveURL(env(map[string]string{EnvRabbitMQURL: "http://app:s3cr3t@rabbit/"}))
	if !errors.Is(err, ErrInvalidURL) || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "rabbit") {
		t.Fatalf("invalid scheme error = %v", err)
	}
}

func TestEncodedVhostAndTLSSchemeAreParsed(t *testing.T) {
	resolved, err := ResolveURL(env(map[string]string{EnvCloudAMQPURL: "amqps://app:p%40ss@broker.example:5671/%2Fpayments"}))
	if err != nil {
		t.Fatal(err)
	}
	uri, err := amqp.ParseURI(resolved)
	if err != nil {
		t.Fatal(err)
	}
	if uri.Scheme != "amqps" || uri.Vhost != "/payments" || uri.Password != "p@ss" || uri.Port != 5671 {
		t.Fatalf("parsed URI = scheme %q vhost %q port %d", uri.Scheme, uri.Vhost, uri.Port)
	}
	if got := Redact(resolved); got != "amqps://broker.example:5671/%2Fpayments" {
		t.Fatalf("Redact = %q", got)
	}
	if got := Redact("amqp://guest:guest@localhost/"); got != "amqp://localhost:5672/%2F" {
		t.Fatalf("Redact default vhost = %q", got)
	}
	if got := Redact("::not a url::"); strings.Contains(got, "not a url") {
		t.Fatalf("Redact invalid leaked input: %q", got)
	}
}

func TestDialErrorsNeverContainCredentials(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close() // nothing listens on this port any more

	for _, raw := range []string{
		"amqp://payments:sup3r-s3cret@" + address + "/%2Fvh",
		"amqps://payments:sup3r-s3cret@" + address + "/%2Fvh",
	} {
		_, err := Dial(Config{URL: raw, TLS: &tls.Config{MinVersion: tls.VersionTLS12}})
		if err == nil {
			t.Fatalf("dial to closed port succeeded")
		}
		if strings.Contains(err.Error(), "sup3r-s3cret") || strings.Contains(err.Error(), "payments:") {
			t.Fatalf("dial error leaks credentials: %v", err)
		}
	}
	if _, err := Dial(Config{URL: "nope://user:pw@host"}); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("invalid URL error = %v", err)
	}
}

func TestQueueDepthsHonorsContextDuringAMQPHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close AMQP test listener: %v", err)
		}
	})
	accepted := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		close(accepted)
		_, _ = io.Copy(io.Discard, conn)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = QueueDepths(ctx, Config{URL: "amqp://guest:guest@" + listener.Addr().String() + "/"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("QueueDepths error = %v, want context deadline exceeded", err)
	}
	select {
	case <-accepted:
	case <-time.After(time.Second):
		t.Fatal("AMQP peer did not accept the connection")
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("QueueDepths exceeded timeout by too much: %s", elapsed)
	}
}

func TestParseDeliveryRejectsPoison(t *testing.T) {
	good := amqp.Delivery{
		MessageId:  "0194f6c8-6f7e-7c3a-9d2b-4a1e5f6a7b8c",
		Type:       "PaymentCreated",
		RoutingKey: "payment.created",
		Body:       []byte(`{"paymentId":"p1"}`),
	}
	delivery, err := parseDelivery(good)
	if err != nil || delivery.EventID.String() != good.MessageId || delivery.EventType != "PaymentCreated" {
		t.Fatalf("parseDelivery good = %+v %v", delivery, err)
	}
	headerWins := good
	headerWins.Headers = amqp.Table{"X-Event-Id": "0194f6c8-6f7e-7c3a-9d2b-000000000001", "X-Event-Type": "PaymentCompleted"}
	delivery, err = parseDelivery(headerWins)
	if err != nil || delivery.EventID.String() != "0194f6c8-6f7e-7c3a-9d2b-000000000001" || delivery.EventType != "PaymentCompleted" {
		t.Fatalf("headers must win, got %+v %v", delivery, err)
	}
	bodyID := amqp.Delivery{Type: "PaymentCreated", Body: []byte(`{"eventId":"0194f6c8-6f7e-7c3a-9d2b-000000000002"}`)}
	if delivery, err = parseDelivery(bodyID); err != nil || delivery.EventID.String() != "0194f6c8-6f7e-7c3a-9d2b-000000000002" {
		t.Fatalf("body eventId fallback = %+v %v", delivery, err)
	}
	for name, d := range map[string]amqp.Delivery{
		"invalid json":   {MessageId: good.MessageId, Type: "T", Body: []byte(`{`)},
		"array payload":  {MessageId: good.MessageId, Type: "T", Body: []byte(`[1]`)},
		"missing id":     {Type: "T", Body: []byte(`{}`)},
		"invalid id":     {MessageId: "nope", Type: "T", Body: []byte(`{}`)},
		"missing type":   {MessageId: good.MessageId, Body: []byte(`{}`)},
		"empty body":     {MessageId: good.MessageId, Type: "T"},
		"nil uuid as id": {MessageId: "00000000-0000-0000-0000-000000000000", Type: "T", Body: []byte(`{}`)},
	} {
		if _, err := parseDelivery(d); err == nil {
			t.Errorf("%s: parseDelivery accepted poison", name)
		}
	}
}
