---
title: Go Payments Platform architecture
status: approved-for-implementation
updated: 2026-11-23
related: [spec/payments-platform-go.md, paridade-java-go.md, adr/0001-modular-monolith.md]
---

# Architecture

## Shape

Build one deployable modular monolith in module `github.com/Andersonlimahw/golang-expert-lemon-boilerplate`. `cmd/payments` is the explicit composition root and CLI. Domain packages are `internal/shared`, `internal/identity`, `internal/payments`, and `internal/notifications`, each organized into vertical use-case slices. A slice owns its domain logic, request/response contracts, application service, and adapters; shared contracts live under `internal/shared` only when more than one consumer needs them.

Pure domain code depends only on Go domain types and the standard library. Gin, pgx, Redis, AMQP, JWT, PSP SDKs, telemetry, and migration tools stay in outer adapters. Define small ports beside their consumers and inject concrete adapters through constructors. A domain module must not import another module's `internal` package. Cross-module communication uses published contracts/events, never cross-module foreign keys.

## Runtime flow

HTTP middleware validates authentication, correlation and trusted-proxy context; handlers validate transport DTOs and invoke application use cases. Use cases orchestrate domain logic and consumer-owned ports. PostgreSQL transactions append aggregate events, update synchronous projections, and write outbox/idempotency state atomically. External fraud/PSP calls happen outside database transactions. The outbox relay publishes after commit; consumers commit inbox dedupe and asynchronous read models before acknowledging. Cache invalidation happens after commit.

## Data model

Event-sourced streams are `User`, `Payment`, `RefreshTokenFamily`, and `Notification`; synchronous projections serve current user/payment/token state. Asynchronous `payment_history` and notification projections consume durable outbox messages. Rebuild a single asynchronous projection offline with a stable position horizon and no provider, broker, credential, or sibling-projection side effects. LGPD erasure destroys a per-user DEK, sanitizes derived personal data and preserves immutable historical event bytes.

## Validation of boundaries

`cmd/payments` owns wiring. Architecture tests and schema checks must reject imports into outer adapters, cross-module internal imports, dependency cycles, and foreign keys across identity/payments/notifications. Integration tests use PostgreSQL 16 and Redis 7 containers; RabbitMQ runs with compatibility and supported production images. No service locator or generic command bus.

## Eval

- `bash scripts/validate-docs.sh` checks documentation; architecture tests will be added with the foundation PR. The doc check does not claim architectural code exists.
