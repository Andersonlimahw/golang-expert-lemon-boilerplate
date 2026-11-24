---
title: Supported Go and RabbitMQ versions
status: verified-2026-11-23
updated: 2026-11-23
related: [spec/payments-platform-go.md]
---

# Supported toolchain and broker versions

This matrix was checked on 2026-11-23 against official release pages. Pin patches in the implementation and OCI images; recheck before the runtime foundation PR.

| Component | Chosen version | Reason / evidence |
|---|---|---|
| Go toolchain | `1.27.4` | Latest patch shown on the official Go release history on the verification date. Go supports a major version until two newer major versions exist. [Go release history](https://go.dev/doc/devel/release). |
| RabbitMQ production | `4.4.1` | Latest listed supported patch on the official support timeline; community support through 2027-07-31. [RabbitMQ release information](https://www.rabbitmq.com/release-information). |
| RabbitMQ compatibility | `3.13.7` | Last listed 3.13 patch; required only for local parity testing. The same official timeline lists this series separately from currently community-supported production lines. |

The exact PostgreSQL, Redis, WireMock, Gin, pgx, Redis client, AMQP client, Testcontainers, migration, observability, linter, scanner, and OpenAPI-tool patches must be verified against their primary release/docs sources and recorded here before adding dependencies/images. Do not infer support from a tag existing in a registry.

## Eval

- Re-run the official release checks when the dependency and image lock files are created; include the resolved versions and digest/lock evidence in that PR.
