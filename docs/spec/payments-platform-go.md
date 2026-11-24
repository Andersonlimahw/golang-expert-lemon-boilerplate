---
title: Payments Platform Go implementation specification
status: approved-for-implementation
updated: 2026-11-23
related: [../paridade-java-go.md, ../architecture.md, ../platform-versions.md, ../adr/README.md]
---

# Payments Platform Go implementation specification

## Goal and source of truth

Build an original, executable Go/Gin implementation of the public API and operational guarantees in `Andersonlimahw/java-clean-arch-sample`, pinned at `6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6`. The Java checkout, its main branch, worktrees, credentials, and local services are read-only. Current Java code and tests at that SHA take precedence over older prose specs when they differ; every difference must be documented in the parity matrix.

The Java repository at that SHA has no `LICENSE`, `NOTICE`, or `COPYING` file. Do not copy its code or claim a code-reuse license. Implement independently and cite the repository/SHA only as the source of behavioral requirements.

## Scope

Implement the same API surface and security/business semantics, including authentication and refresh-token families, payments and review, provider webhooks, notifications, event store, sync/async projections, transactional outbox, cache, rate limiting, user erasure, operations, and production configuration. Use a single Go module with domain packages `shared`, `identity`, `payments`, and `notifications`.

Outside scope: new PSPs, double-entry ledger, reconciliation, new refunds, migration of historical Java data, live payments, real provider accounts, cloud provisioning, public registries, production deploy, DNS, and external load testing.

## HTTP contract

Base path is `/api/v1`. All authenticated identity comes from a verified bearer access token. Never accept caller-supplied `userId`, `roles`, `CurrentUser`, or equivalent authority in a request body or query parameter.

| Method | Route | Access | Contract |
|---|---|---|---|
| `POST` | `/api/v1/auth/register` | Public; IP limit | Body: `email`, `password`, `displayName`. Valid email; password 8–100 characters; display name 2–120. `201`, `Location: /api/v1/users/{id}`, body `id,email,displayName,roles`. Duplicate email is `409`. |
| `POST` | `/api/v1/auth/login` | Public; IP and normalized-account limits | Body: valid `email`, nonblank `password`. `200` with `accessToken,refreshToken,tokenType=Bearer,expiresIn`; invalid credentials `401`. |
| `POST` | `/api/v1/auth/refresh` | Public; IP limit | Body: nonblank `refreshToken`. Rotate a single-use refresh token. Reuse revokes the whole family durably; invalid/revoked token `401`. |
| `POST` | `/api/v1/auth/logout` | Public; optional refresh token | Revoke the indicated family; body may be absent. `204`. |
| `DELETE` | `/api/v1/users/{userId}` | Owner or `ADMIN` | Erase personal data with crypto-shredding and projection cleanup. `204`, idempotent. Other caller `403`; unknown user `404`. |
| `POST` | `/api/v1/payments` | `USER` or `ADMIN`; per-user write limit | Body: `amount,currency,description?`; `Idempotency-Key` required, trimmed, 1–120 chars. New payment `201` with `Location`. Replay returns stored status/body plus `Idempotent-Replayed: true`; same key with another canonical request is `409`. |
| `GET` | `/api/v1/payments/{id}` | Owner, `ADMIN`, or `FRAUD_REVIEWER` | `200` payment body; another user's payment is `404` for ordinary users. |
| `GET` | `/api/v1/payments/{id}/history` | Owner, `ADMIN`, or `FRAUD_REVIEWER` | Async history projection; `page=0`, `size=20` defaults. |
| `GET` | `/api/v1/payments` | `USER` or `ADMIN` | Caller-owned page only, even for `ADMIN`. |
| `GET` | `/api/v1/payments/under-review` | `ADMIN` or `FRAUD_REVIEWER` | Paginated review queue. |
| `POST` | `/api/v1/payments/{id}/review?decision=APPROVE\|REJECT` | `ADMIN` or `FRAUD_REVIEWER` | Reviewer cannot own the payment. `APPROVE` moves `UNDER_REVIEW` to `PENDING`; `REJECT` cancels it. `200`. |
| `POST` | `/api/v1/payments/{id}/confirm` | Owner | `PENDING` to `COMPLETED`; `UNDER_REVIEW` cannot be confirmed. `200`. |
| `POST` | `/api/v1/payments/{id}/cancel?reason=...` | Owner | Cancel `PENDING` or `UNDER_REVIEW`; default reason is `Customer requested cancellation`. `200`. |
| `GET` | `/api/v1/notifications` | Authenticated user | Current user's notifications only. `200` list. |
| `POST` | `/api/v1/webhooks/payments/{provider}` | Provider signature, no JWT | Read exact raw bytes, validate signature/timestamp, dedupe and settle transactionally. `200` with `provider,eventId,outcome` (`COMPLETED`, `CANCELLED`, `IGNORED`, `DUPLICATE`). Invalid signature/timestamp/payload `400`; unknown provider `404`. |

Operational routes are also part of the contract: `GET /actuator/health`, `/actuator/health/liveness`, `/actuator/health/readiness`, and `/actuator/info` are public. `GET /actuator/prometheus`, `/actuator/metrics`, `/actuator/metrics/**`, `/v3/api-docs`, `/v3/api-docs/**`, `/swagger-ui/**`, and `/swagger-ui.html` require `ADMIN` unless `EXPOSE_PUBLIC_DOCS_AND_METRICS=true`. In production, `SPRINGDOC_ENABLED` and public docs/metrics exposure default to false. Preserve readiness/liveness groups and readiness' database check. The generated OpenAPI contract must omit caller identity/roles from request schemas.

### Request and response details

- Payment amount is exact decimal, at least `0.01`, stored in PostgreSQL `NUMERIC`; canonicalize to scale 2 using `HALF_UP`. Trim and uppercase the three-character currency code. Description is optional and at most 255 characters.
- Payment response fields: `id,userId,amount,currency,description,status,createdAt,updatedAt,version`.
- Payment statuses: `PENDING`, `UNDER_REVIEW`, `COMPLETED`, `CANCELLED`.
- List query defaults: `page=0`, `size=20`, `sort=createdAt,desc`. `size` is 1–100; `page >= 0`; `page*size <= 10000`, checked without integer overflow. Sort is case-sensitive and limited to `createdAt,desc` and `createdAt,asc`; use a stable ID tie-break. Page fields: `items,page,size,totalElements,totalPages,sort`.
- History items contain `eventType,occurredAt,status,actor` and optional `reason`. Notification items contain `id,userId,paymentId,type,title,message,createdAt`.
- Use `application/problem+json` with stable `type,title,status,detail,instance` fields; include `correlationId` only when the Java contract does. Authentication/authorization, validation, not-found, conflict, rate-limit, upstream/transient failure, and payment-decline statuses must remain distinct. Rate limits include `Retry-After: 60`.

## Identity and security

- Use RS256 access JWTs with issuer, audience, expiry, subject, roles and `kid`. Verify active and previous public keys during rotation; never accept unknown `kid` or invalid issuer/audience/algorithm.
- Hash passwords using the current safe work factor in the reference and keep hashing outside database transactions. Never log password, token, signature, body containing personal data, or secret.
- Store refresh-token hashes, not raw tokens. Rotation, revocation and replay detection must be durable across replicas. On refresh-token reuse, revoke the family even though the HTTP response is `401`; concurrent refresh attempts must have one winner.
- Rate limits are atomic Redis Lua operations: auth IP 20/min, normalized lower-case account-key hash 15/min for login, and authenticated payment writes 120/min/user. Hash account identifiers with SHA-256 before using them in Redis keys. Trust forwarded client IP only from explicitly configured proxy CIDRs. Preserve the reference's Redis failure policy.
- Keep API identity context hidden from OpenAPI and request DTOs. Unauthorized resource lookup behavior must not leak other users' payment existence.

## Payment processing and providers

- Fraud screening runs outside the database transaction. A clear decision creates `PENDING`; an explicit decline produces `422` without exposing fraud details; provider outage stores `UNDER_REVIEW`, which cannot be confirmed until approved.
- Preserve the decorator order `Retry(CircuitBreaker(Bulkhead(TimeLimiter(HTTP))))`, exponential backoff multiplier 2 with randomized wait factor 0.5, and settings: default 3 attempts/100 ms/12-call window/minimum 12/50% threshold/20 s open/2 half-open/25 permits/800 ms; local 4/250 ms/16/16/60%/10 s/inherit 2/8/2 s; production 2/200 ms/20/20/40%/30 s/3/50/400 ms. Retry timeouts, I/O, HTTP 408/429/5xx; do not retry explicit decline or treat other provider 4xx as breaker failures. Never hold a DB transaction while calling fraud screening or a PSP.
- Implement the PSP through a consumer-owned provider interface and a local WireMock stub. Create provider intent only after the payment event transaction commits. Keep credentials out of event replay.
- Stripe webhook verification uses raw request bytes and the provider's `t` plus every `v1` signature; verify HMAC-SHA256 over `{t}.{rawBody}` in constant time and enforce the configured 5-minute tolerance. Dedupe provider event IDs; settlement and dedupe record commit in one transaction. A duplicate, unknown-but-valid event, held payment, mismatch, or unsupported event type is acknowledged as the reference does and never repeated as a side effect.

## Idempotency

Scope keys by actor and operation; fingerprint the canonical request. Persist lease/claim state and the exact status, headers required by the contract, and response body. Concurrent identical requests have one creator and stable replay; a different request under the same key is `409`. Expired/incomplete leases recover safely with bounded `503` plus `Retry-After` where the reference requires it. Replay an original `201 UNDER_REVIEW` body even if later review changed the payment projection.

## Event store, projections, and messaging

- Keep domain aggregates pure Go. Persist append-only `User`, `Payment`, `RefreshTokenFamily`, and `Notification` streams with expected-version concurrency, stable event names/schema versions, upcasters, and snapshots. App credentials must not have permission to mutate event-store history.
- Keep users/payments/refresh tokens as synchronous projections. Keep payment history and notifications asynchronous. Rebuild one async projection offline with a positional checkpoint fence; do not invoke providers, publish messages, mutate the outbox, rebuild sibling projections, or lose events written during the checkpoint window.
- Add event and outbox rows in the same PostgreSQL transaction. Relay with a lease and `SKIP LOCKED`, never holding a DB transaction while waiting for the broker. Use persistent mandatory publishing, publisher confirms, and unroutable-return handling. Mark published only after broker ack and confirmed routing. Consumers ack only after projection plus inbox dedupe commit; retries are bounded and poison events reach DLQ. Delivery is at least once.
- Preserve topic exchange `payments.events`, routing keys `payment.created`, `payment.completed`, `payment.cancelled`, `payment.held`, queue `payments.created.notifications`, dead-letter exchange `payments.events.dlx`, dead-letter routing key `payment.created.dlq`, and dead-letter queue `payments.created.notifications.dlq`. All four event keys bind to the same notification queue. Keep Redis cache invalidation after commit and bound retention cleanup batches.
- Preserve registered event names, including `identity.user-registered`, `identity.user-disabled`, `identity.user-anonymization-requested`, `identity.family-started`, `identity.token-rotated`, `identity.token-revoked`, `identity.family-revoked`, `payments.payment-initiated`, `payments.payment-held-for-review`, `payments.payment-released-from-review`, `payments.payment-rejected-in-review`, `payments.payment-completed`, `payments.payment-cancelled`, `payments.payment-provider-intent-created`, and `notifications.notification-recorded`.

## User erasure (LGPD)

`DELETE /api/v1/users/{userId}` is owner-or-`ADMIN`, `204` on repeat, `403` for another caller, and `404` for an unknown user. Generate a per-user AES-256-GCM DEK wrapped by the active KEK; support active and previous KEKs for rotation. Production startup fails closed if key configuration is missing or invalid. Persist a tombstone and destroy the DEK; disable/obfuscate the identity, remove credentials, sanitize user-derived projections and outbox payloads, and invalidate caches after commit. Append one no-PII `identity.user-anonymization-requested` event. Preserve old event bytes and payment references; sensitive event fields must become unreadable by crypto-shredding. Every read, write, replay, and rebuild path must respect the tombstone.

## Runtime and deployment

- PostgreSQL 16, Redis 7, RabbitMQ (local 3.13 compatibility and a currently supported production line), fraud/PSP WireMock, Docker Compose, Kustomize/Kubernetes, Prometheus/Grafana, OpenTelemetry/OTLP. Pin Go, libraries, scanner/linter, and OCI image patch versions; record the version matrix.
- Use a unique Compose project and local ports (API `18080`) to coexist with the Java reference. Avoid fixed `container_name`; keep project volumes isolated. Do not expose test databases or brokers unless a documented local tool needs them.
- Support precedence for `DATABASE_URL`, `REDIS_URL`, `RABBITMQ_URL`/`CLOUDAMQP_URL`, TLS and encoded vhost. Provide base/debug/observability Compose, staging/production Kustomize overlays, dedicated migration Job, least-privilege NetworkPolicy, probes, resources, rollout, HPA, PDB, ingress limited to API, graceful shutdown, compatible rollback and restore guidance. Keep local docs off and metrics protected in production.

## Implementation phases and acceptance

1. This PR: source inventory, API contract, architecture boundary, ADR, and parity matrix.
2. Foundation: pinned Go/tooling, composition root/CLI (`serve`, `migrate`, projection rebuild), PostgreSQL schema and migrations, Compose base/debug/observability, startup/readiness, architecture and schema checks.
3. Identity: registration, login, RS256 access tokens, refresh rotation/reuse family revocation, logout, rate limits, and LGPD deletion with real local PostgreSQL/Redis tests.
4. Payments: exact money, fraud policy, idempotency leases/replay, ownership, pagination, review, confirmation/cancel, event store, cache, PSP intent, signed/deduped webhooks.
5. Messaging/operations: outbox/inbox, Rabbit compatibility and production profiles, async history/notification projections, observability, Kustomize, secrets/startup validation.
6. Gate and delivery: strict `scripts/ci-local.sh` (shell syntax, gofmt, module verification, pinned linter, vet, race tests, Testcontainers integration count, govulncheck, Go/OCI build, Compose renders, strict Kustomize validation, docs/tooling/OpenAPI validators, Newman API smoke, secret scan, pinned image scan). No required integration may silently skip.
7. Run HTTP E2E: register/login, create/detail/list payment, synthetic confirm or PSP settlement, history, notification, idempotent retry and erasure. Run all four local k6 scenarios: concurrent payment p95 SLO 200 ms, idempotency race, auth limits, and outbox soak. Record each command, exit code, p95, throughput, errors, load, CPU, pool and image versions; for outbox also pending/ready/unacked/DLQ. Java's historical 969 ms is context, never a Go result. Fix Go bottlenecks in scope; if 200 ms remains unmet under representative local load, report it as a performance blocker.

Every PR must update the parity matrix and evidence, review the full diff at the published SHA, fix all findings, run the applicable local gate/smokes on that SHA, record command results/exit codes in the PR, verify the remote SHA matches, and merge only with the user's explicit project authorization. The user has authorized merge for this task; protected-branch restrictions must still be reported accurately.

## Eval

- Run `bash scripts/validate-docs.sh` for front matter, `## Eval`, and local documentation links. This specification-only phase does not execute the API; Compose, Kubernetes, Newman, and k6 gates remain `not executed` until their implementation exists.
- Source evidence: pinned Java controllers, DTOs, event registries, integration tests, `docs/api.md`, `docs/data.md`, `docs/messaging.md`, `docs/resilience.md`, ADRs 0006 and 0012, 0016–0020, and specs 001–015 including LGPD and k6.
