---
title: Java-to-Go API parity matrix
status: implementation-pending
updated: 2026-11-29
related: [spec/payments-platform-go.md, architecture.md]
---

# Java-to-Go API parity matrix

Pinned source: `Andersonlimahw/java-clean-arch-sample@6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6` (read-only). “Pending” means no Go route or behavior is implemented yet. Update source/test evidence and Go implementation/tests in the same PR that closes each row.

| Area / route | Contract evidence in Java | Required Go proof | Status |
|---|---|---|---|
| `POST /api/v1/auth/register` | `identity/web/AuthController.java`, `identity/application/RegisterRequest.java`, `identity/IdentityIT.java` | 201, Location, response roles, field validation, duplicate 409, persistence | pending |
| `POST /api/v1/auth/login` | `identity/web/AuthController.java`, `identity/IdentityIT.java`, `RateLimitingIT.java` | RS256 JWT, account/IP limits, password hash outside transaction, 401 and Retry-After | pending |
| `POST /api/v1/auth/refresh`, `/logout` | `identity/web/AuthController.java`, `RefreshTokenFamilyIT.java`, `identity/IdentityIT.java` | rotation, reuse family revocation, concurrency winner, durable revoke, logout 204 | pending |
| `DELETE /api/v1/users/{userId}` | `identity/web/UserController.java`, `identity/UserAnonymizationIT.java`, `identity/application/AnonymizeUserUseCaseTest.java`, ADR 0020 | owner/admin authorization, 204 repeat, 403/404, DEK destruction, sanitized projections/outbox, old event bytes preserved | pending |
| `POST /api/v1/payments` | `payments/web/PaymentController.java`, `payments/PaymentsIT.java`, `IdempotencyAndAccessIT.java`, `FraudScreeningHttpIT.java` | exact decimal/currency canonicalization, fraud clear/decline/outage, 201/422/under-review, idempotency claim/replay/conflict/recovery | pending |
| Payment detail/list/history/review/confirm/cancel | `payments/web/PaymentController.java`, `PaymentsIT.java`, `PaymentsPaginationIT.java`, `PaymentHistoryIT.java`, `IdempotencyAndAccessIT.java` | role and owner behavior, 404 non-disclosure, pagination bounds/sort/tie-break, state transitions, async history | pending |
| `POST /api/v1/webhooks/payments/{provider}` | `payments/web/PaymentWebhookController.java`, `PspWebhookIT.java`, `StripeWebhookSignatureTest.java`, ADR 0019 | raw-body HMAC/timestamp, multiple signatures, dedupe+settlement same transaction, duplicate/ignored outcomes, 400/404 | pending |
| `GET /api/v1/notifications` | `notifications/web/NotificationController.java`, `MessagingNotificationsIT.java`, `ListNotificationsQueryHandlerTest.java` | authenticated user scope, async consumer inbox dedupe, projection only visible after commit | pending |
| `application/problem+json`, auth context, `/actuator/*`, docs/metrics/OpenAPI | `shared/web/GlobalExceptionHandler.java`, `shared/security/SecurityConfig.java`, `ProdSecuritySurfaceIT.java`, `AuthClientAddressIT.java`, `docs/rules/api-auth-context.md` | stable RFC problem fields/statuses, caller identity absent from request schema, proxy trust, health/info public, metrics/docs protected or disabled in prod | pending |
| Event store, outbox, async projections, cache, retention | `EventStoreIT.java`, `AsyncProjectionIT.java`, `ProjectionRebuildIT.java`, `MessagingNotificationsIT.java`, `PaymentCacheIT.java`, `OperationalRetentionIT.java` | expected-version append-only streams, positional rebuild fence, ack/return semantics, at-least-once dedupe, post-commit cache invalidation, bounded cleanup | partial: schema only (append-only `event_store` trigger, unique stream version, outbox/inbox/idempotency/checkpoint tables) proven by `internal/shared/postgres/migrate_integration_test.go`; behavior pending |
| Runtime foundation: CLI, migrations, readiness, Compose | `PaymentsApplication`, Flyway migrations, `application.yml` health groups, `compose.yaml` | `serve`/`migrate`/`rebuild-projection` modes and `APP_MIGRATION_ONLY`; idempotent embedded migrations; readiness checks PostgreSQL and returns 503 without leaking details; liveness independent of DB; isolated Compose project on API port 18080 | done: `cmd/payments/main_test.go`, `migrate_integration_test.go`, `scripts/smoke-foundation.sh` |

Known source behavior that older specs may omit: `UserResponse` contains `roles`; `ADMIN` payment listing is still owner-scoped; another user's payment is hidden as 404; history uses an asynchronous projection; idempotency replay preserves the originally stored creation response even after review.

## Eval

- Documentation gate: `bash scripts/validate-docs.sh`.
- API behavior: pending Go route and integration tests; no parity row is claimed complete in this PR.
