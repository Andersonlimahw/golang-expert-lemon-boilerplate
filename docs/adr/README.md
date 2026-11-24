---
title: Architecture decision index
status: active
updated: 2026-11-23
related: [../architecture.md, ../spec/payments-platform-go.md]
---

# Architecture decision records

| ADR | Status | Decision |
|---|---|---|
| [0001 — Modular monolith boundaries](0001-modular-monolith.md) | Accepted | One Go module, explicit composition, consumer-owned ports, isolated domain internals. |

## Eval

- Add one short ADR for each cross-cutting decision that cannot be derived from existing contracts; keep the implementation/test consequence current.
