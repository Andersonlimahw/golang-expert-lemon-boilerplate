// Package messaging is the RabbitMQ adapter: connection settings, the
// payments topology, a confirming publisher for the outbox relay, and a
// consumer helper with inbox deduplication and dead-lettering.
package messaging

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Environment variables in precedence order.
const (
	EnvRabbitMQURL  = "RABBITMQ_URL"
	EnvCloudAMQPURL = "CLOUDAMQP_URL"
)

// ErrMissingURL means neither RABBITMQ_URL nor CLOUDAMQP_URL is set.
var ErrMissingURL = errors.New("messaging: RABBITMQ_URL or CLOUDAMQP_URL is required")

// ErrInvalidURL means the configured URL is not an amqp:// or amqps:// URI.
// The message never contains the URL.
var ErrInvalidURL = errors.New("messaging: AMQP URL is invalid")

// ResolveURL returns RABBITMQ_URL, or CLOUDAMQP_URL when the first is empty.
// The URL is validated but never included in errors. Percent-encoded vhosts
// (for example %2F) are decoded by the AMQP client.
func ResolveURL(getenv func(string) string) (string, error) {
	for _, key := range []string{EnvRabbitMQURL, EnvCloudAMQPURL} {
		value := strings.TrimSpace(getenv(key))
		if value == "" {
			continue
		}
		if _, err := amqp.ParseURI(value); err != nil {
			return "", fmt.Errorf("%w (%s)", ErrInvalidURL, key)
		}
		return value, nil
	}
	return "", ErrMissingURL
}

// Redact returns scheme://host:port/vhost without credentials or query, safe
// for logs.
func Redact(raw string) string {
	uri, err := amqp.ParseURI(raw)
	if err != nil {
		return "[invalid AMQP URL]"
	}
	return fmt.Sprintf("%s://%s:%d/%s", uri.Scheme, uri.Host, uri.Port, url.PathEscape(uri.Vhost))
}

// Config holds connection settings.
type Config struct {
	// URL is an amqp:// or amqps:// URI. It is never logged.
	URL string
	// TLS overrides the TLS settings derived from an amqps:// URI.
	TLS *tls.Config
	// Heartbeat defaults to 10s.
	Heartbeat time.Duration
	// ConnectionName is shown in the RabbitMQ management UI.
	ConnectionName string
}

// Dial opens a connection. amqps:// URIs use TLS (minimum TLS 1.2 when TLS is
// set here; otherwise the client's defaults plus URI query settings). Errors
// carry only the redacted address.
func Dial(cfg Config) (*amqp.Connection, error) {
	return DialContext(context.Background(), cfg)
}

// DialContext opens an AMQP connection whose TCP connection, TLS handshake,
// protocol handshake, and later channel operations are interrupted when ctx
// is canceled. The context should live for the full connection lifetime.
func DialContext(ctx context.Context, cfg Config) (*amqp.Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	uri, err := amqp.ParseURI(cfg.URL)
	if err != nil {
		return nil, ErrInvalidURL
	}
	heartbeat := cfg.Heartbeat
	if heartbeat <= 0 {
		heartbeat = 10 * time.Second
	}
	name := cfg.ConnectionName
	if name == "" {
		name = "payments"
	}
	amqpConfig := amqp.Config{
		Heartbeat:  heartbeat,
		Locale:     "en_US",
		Properties: amqp.Table{"connection_name": name},
		Dial: func(network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			context.AfterFunc(ctx, func() { _ = conn.Close() })
			return conn, nil
		},
	}
	if uri.Scheme == "amqps" && cfg.TLS != nil {
		tlsConfig := cfg.TLS.Clone()
		if tlsConfig.MinVersion < tls.VersionTLS12 {
			tlsConfig.MinVersion = tls.VersionTLS12
		}
		if tlsConfig.ServerName == "" {
			tlsConfig.ServerName = uri.Host
		}
		amqpConfig.TLSClientConfig = tlsConfig
	}
	conn, err := amqp.DialConfig(cfg.URL, amqpConfig)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("messaging: connect to %s: %s", Redact(cfg.URL), scrub(err.Error(), cfg.URL, uri.Password))
	}
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	return conn, nil
}

func scrub(message, rawURL, password string) string {
	message = strings.ReplaceAll(message, rawURL, "[AMQP_URL]")
	if password != "" {
		message = strings.ReplaceAll(message, password, "[REDACTED]")
	}
	return message
}
