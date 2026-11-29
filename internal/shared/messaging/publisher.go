package messaging

import (
	"context"
	"errors"
	"fmt"
	"sync"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/outbox"
)

// Publish outcome errors. A nil result means confirmed and routed.
var (
	ErrNacked         = errors.New("messaging: broker nacked the message")
	ErrUnroutable     = errors.New("messaging: message returned as unroutable")
	ErrConfirmTimeout = errors.New("messaging: publisher confirm timed out")
	ErrChannelClosed  = errors.New("messaging: channel closed before confirm")
)

// returnBuffer bounds one publish round. basic.return frames are buffered
// here, so a round never sends more messages than the buffer can hold.
const returnBuffer = 256

// PublisherOptions tunes the publisher.
type PublisherOptions struct {
	// Exchange defaults to ExchangeEvents.
	Exchange string
	// DeclareTopology declares the payments topology on every new channel.
	DeclareTopology bool
}

// Publisher publishes outbox envelopes as persistent, mandatory messages on a
// confirm-mode channel. It reconnects lazily after a failure and is safe for
// concurrent use (batches are serialized).
type Publisher struct {
	cfg  Config
	opts PublisherOptions

	mu      sync.Mutex
	conn    *amqp.Connection
	ch      *amqp.Channel
	returns chan amqp.Return
}

var _ outbox.Publisher = (*Publisher)(nil)

// NewPublisher returns a publisher; the first PublishBatch connects.
func NewPublisher(cfg Config, opts PublisherOptions) *Publisher {
	if opts.Exchange == "" {
		opts.Exchange = ExchangeEvents
	}
	return &Publisher{cfg: cfg, opts: opts}
}

// PublishBatch implements outbox.Publisher. Messages are sent back to back,
// then every confirm is awaited until ctx ends. A message succeeds only when
// the broker acked it and did not return it: RabbitMQ acks an unroutable
// mandatory message, and the basic.return that precedes the ack is what marks
// it failed.
func (p *Publisher) PublishBatch(ctx context.Context, batch []outbox.Envelope) []error {
	errs := make([]error, len(batch))
	p.mu.Lock()
	defer p.mu.Unlock()
	for start := 0; start < len(batch); start += returnBuffer {
		end := min(start+returnBuffer, len(batch))
		p.publishRound(ctx, batch[start:end], errs[start:end])
	}
	return errs
}

func (p *Publisher) publishRound(ctx context.Context, batch []outbox.Envelope, errs []error) {
	if err := p.ensureChannel(); err != nil {
		for i := range errs {
			errs[i] = err
		}
		return
	}
	// Keep this round's channel: resetLocked clears the fields.
	ch, returns := p.ch, p.returns
	drain(returns) // stale returns cannot exist on a healthy channel; be defensive

	confirms := make([]*amqp.DeferredConfirmation, len(batch))
	for i, env := range batch {
		confirm, err := ch.PublishWithDeferredConfirmWithContext(ctx, p.opts.Exchange, env.RoutingKey, true, false, toPublishing(env))
		if err != nil {
			for j := i; j < len(batch); j++ {
				errs[j] = fmt.Errorf("messaging: publish not sent: %w", err)
			}
			p.resetLocked()
			break
		}
		confirms[i] = confirm
	}

	broken := false
	for i, confirm := range confirms {
		if confirm == nil {
			continue
		}
		acked, err := confirm.WaitContext(ctx)
		switch {
		case err != nil:
			errs[i] = ErrConfirmTimeout
			broken = true
		case !acked && ch.IsClosed():
			errs[i] = ErrChannelClosed
			broken = true
		case !acked:
			errs[i] = ErrNacked
		}
	}

	// Every basic.return of an acked message was already handed to p.returns
	// by the connection reader before it processed the matching ack.
	returned := make(map[string]amqp.Return)
	for _, ret := range drain(returns) {
		returned[ret.MessageId] = ret
	}
	for i, env := range batch {
		if errs[i] != nil {
			continue
		}
		if ret, ok := returned[env.ID.String()]; ok {
			errs[i] = fmt.Errorf("%w: %d %s (routing key %q)", ErrUnroutable, ret.ReplyCode, ret.ReplyText, env.RoutingKey)
		}
	}
	if broken {
		// Late confirms of this channel must never be applied to a later
		// attempt; a fresh channel restarts delivery tags.
		p.resetLocked()
	}
}

func toPublishing(env outbox.Envelope) amqp.Publishing {
	headers := make(amqp.Table, len(env.Headers))
	for key, value := range env.Headers {
		headers[key] = value
	}
	return amqp.Publishing{
		ContentType:   "application/json",
		DeliveryMode:  amqp.Persistent,
		MessageId:     env.ID.String(),
		CorrelationId: env.Headers[outbox.HeaderCorrelationID],
		Type:          env.EventType,
		Timestamp:     env.OccurredAt,
		AppId:         "payments",
		Headers:       headers,
		Body:          env.Payload,
	}
}

func drain(returns chan amqp.Return) []amqp.Return {
	var out []amqp.Return
	for {
		select {
		case ret, ok := <-returns:
			if !ok {
				return out
			}
			out = append(out, ret)
		default:
			return out
		}
	}
}

func (p *Publisher) ensureChannel() error {
	if p.ch != nil && !p.ch.IsClosed() && p.conn != nil && !p.conn.IsClosed() {
		return nil
	}
	p.resetLocked()
	conn, err := Dial(p.cfg)
	if err != nil {
		return err
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("messaging: open channel: %w", err)
	}
	if p.opts.DeclareTopology {
		if err := DeclareTopology(ch); err != nil {
			_ = conn.Close()
			return err
		}
	}
	if err := ch.Confirm(false); err != nil {
		_ = conn.Close()
		return fmt.Errorf("messaging: enable publisher confirms: %w", err)
	}
	p.conn = conn
	p.ch = ch
	p.returns = ch.NotifyReturn(make(chan amqp.Return, returnBuffer))
	return nil
}

func (p *Publisher) resetLocked() {
	if p.ch != nil {
		_ = p.ch.Close()
	}
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.ch, p.conn, p.returns = nil, nil, nil
}

// Close releases the connection.
func (p *Publisher) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetLocked()
	return nil
}
