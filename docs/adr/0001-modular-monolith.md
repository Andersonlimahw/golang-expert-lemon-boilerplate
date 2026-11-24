---
title: ADR 0001 — Modular monolith boundaries
status: accepted
updated: 2026-11-23
related: [../architecture.md, ../spec/payments-platform-go.md]
---

# ADR 0001: Modular monolith boundaries

## Context

The target is one executable API with four domain areas. The Java reference preserves domain boundaries inside one deployable; the Go port must keep those boundaries explicit without reproducing framework-specific Spring abstractions.

## Decision

Use one Go module and one deployable. Place the composition root and CLI in `cmd/payments`; keep `shared`, `identity`, `payments`, and `notifications` under `internal`. Organize modules by use-case slices. Keep domain packages independent of transport, persistence, messaging, cache, and provider SDKs. Define small ports beside consumers and inject adapters through explicit constructors. Inter-module dependencies use public contracts/events, not another module's `internal` package or cross-module database foreign keys.

## Alternatives

- Four Go modules/microservices: rejected because the required product is one deployable and separate modules would add network/distribution contracts absent from the reference.
- A shared service locator or generic command/event bus: rejected because it hides dependencies and weakens compile-time boundaries.
- Direct imports between feature internals: rejected because it makes cycles and future module separation difficult to detect.

## Consequences and verification

The implementation must add architecture tests for allowed imports, cycles, and cross-module `internal` references, plus schema checks for forbidden cross-domain foreign keys. The CLI owns explicit adapter wiring. A change to module boundaries requires an ADR and a test demonstrating the new contract.

## Eval

- Executable checks arrive with the foundation PR. This ADR records the required tests but does not claim they exist yet.
