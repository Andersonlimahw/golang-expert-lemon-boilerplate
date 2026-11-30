---
title: Messaging and asynchronous projections
status: implemented-with-operational-gaps
updated: 2026-11-29
related: [paridade-java-go.md, spec/payments-platform-go.md, architecture.md]
---

# Messaging and asynchronous projections

## Runtime behavior

`go run ./cmd/payments serve` starts the HTTP API, the payment-history projector, and the notifications projector. The projectors read committed events through a transaction fence and persist one checkpoint per projection. Each projector advances in its own transaction, so an apply failure leaves its checkpoint unchanged and the batch can be retried.

When RabbitMQ is configured through `RABBITMQ_URL` or `CLOUDAMQP_URL`, the outbox relay publishes payment events and the notification consumer records notification events. Consumer inbox deduplication, notification event append, and broker acknowledgement share one database transaction boundary. Delivery is at least once; handlers must remain idempotent. If RabbitMQ is absent in a local environment, projection workers still run while publishing and consuming are disabled. Production startup requires a broker URL.

The read models are eventually consistent. `GET /api/v1/payments/{id}/history` and `GET /api/v1/notifications` can return the prior projection state while a worker is behind. Notification queries are scoped to the authenticated user.

## Rebuilding a projection

Run one maintenance process against the same `DATABASE_URL`:

```sh
go run ./cmd/payments rebuild-projection payment-history
go run ./cmd/payments rebuild-projection notifications
```

The command takes an exclusive PostgreSQL advisory lock; serving processes take a shared lock and refuse to start while a rebuild owns it. Rebuild captures and settles an event-store fence, truncates only the selected read model, replays events through that fence, and commits the replacement with its checkpoint atomically. It never deletes or rewrites source events. Run it after confirming no conflicting maintenance operation is active; a failed transaction leaves the previous read model intact.

## Current limits

Projection lag, queue depth, retries, and dead-letter counts do not yet have the final Prometheus/OpenTelemetry instrumentation. User-linked notification payloads are protected by per-user crypto-shredding. Payment detail cache, eviction after payment mutations, and bounded retention/cleanup remain pending; user-erasure cache invalidation already runs after commit. See the [parity matrix](paridade-java-go.md).

## Eval

- `go test -count=1 -p 1 ./internal/notifications/adapters/messaging ./internal/notifications/adapters/postgres ./internal/shared/projection ./internal/payments/application` — RabbitMQ/PostgreSQL projection and deduplication integration tests.
- `go test -count=1 -run '^TestAsyncPaymentHistoryAndNotificationsHTTPIntegration$' ./cmd/payments` — authenticated history/notification HTTP and rebuild-lock integration test.
- `go test -count=1 -run '^TestHistoryProjectorBuildsAndRebuildsPaymentHistoryIntegration$' ./internal/payments/adapters/postgres` — payment history projection/rebuild integration test.
- `bash scripts/smoke-payments.sh` — real Compose HTTP flow, including eventual history and RabbitMQ-backed notification delivery.
- `bash scripts/validate-docs.sh` — front matter, `## Eval`, and local links.
