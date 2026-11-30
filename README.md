# Payments Platform (Go)

Repository for an original Go/Gin implementation of the Payments Platform API and its operational guarantees.

The read-only behavioral reference is [`Andersonlimahw/java-clean-arch-sample`](https://github.com/Andersonlimahw/java-clean-arch-sample/tree/6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6) at commit `6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6`. No Java source, credentials, local data, or worktrees are copied here. The reference checkout has no `LICENSE`, `NOTICE`, or `COPYING` file at that snapshot; this project uses original Go code and records the source only for behavioral parity.

## Current status

The implementation now includes identity, payments, signed provider webhooks, asynchronous projections, cache/retention, LGPD erasure, and operational configuration. Consult the [parity matrix](docs/paridade-java-go.md) for behavior and evidence. GitHub Actions are disabled; required quality checks run locally.

## Documentation

- [API implementation specification](docs/spec/payments-platform-go.md)
- [Java-to-Go parity matrix](docs/paridade-java-go.md)
- [Architecture](docs/architecture.md)
- [Architecture decisions](docs/adr/README.md)
- [Supported toolchain and broker versions](docs/platform-versions.md)
- [Observability](docs/observability.md)
- [Deployment templates](docs/deployment.md)
- [Documentation index for agents](docs/llms.txt)

## Local development

The application listens on `127.0.0.1:18080` so it can run alongside the Java reference stack. Run `bash scripts/setup-local-secrets.sh` once before starting Compose; it creates an ignored, mode-0600 `.env` with a persistent local LGPD key and preserves an existing valid key. Keep that file across restarts: losing the key makes protected personal fields unreadable. Run `go run ./cmd/payments serve` with `DATABASE_URL`; local mode can generate ephemeral identity keys, while production requires configured identity and LGPD keys. `go run ./cmd/payments migrate` applies embedded migrations; `go run ./cmd/payments rebuild-projection payment-history` or `notifications` rebuilds one async read model while holding an exclusive maintenance lock. See [messaging and projections](docs/messaging.md) for RabbitMQ and worker behavior.
