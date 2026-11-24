# Payments Platform (Go)

Repository for an original Go/Gin implementation of the Payments Platform API and its operational guarantees.

The read-only behavioral reference is [`Andersonlimahw/java-clean-arch-sample`](https://github.com/Andersonlimahw/java-clean-arch-sample/tree/6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6) at commit `6f4eb1232cc5d32b3a41dad215d6a1a4b208f6e6`. No Java source, credentials, local data, or worktrees are copied here. The reference checkout has no `LICENSE`, `NOTICE`, or `COPYING` file at that snapshot; this project uses original Go code and records the source only for behavioral parity.

## Current status

The API contract, architecture boundary, parity matrix, and documentation validator are specified. API implementation and runtime validation are pending review and merge of the specification PR.

## Documentation

- [API implementation specification](docs/spec/payments-platform-go.md)
- [Java-to-Go parity matrix](docs/paridade-java-go.md)
- [Architecture](docs/architecture.md)
- [Architecture decisions](docs/adr/README.md)
- [Supported toolchain and broker versions](docs/platform-versions.md)
- [Documentation index for agents](docs/llms.txt)

## Local development

The application will listen on `127.0.0.1:18080` so it can run alongside the Java reference stack, which owns the default local ports. Setup and validation commands will be added with the first executable slice.
