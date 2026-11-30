---
title: Supported Go and RabbitMQ versions
status: verified-2026-11-23
updated: 2026-11-29
related: [spec/payments-platform-go.md]
---

# Supported toolchain and broker versions

This matrix was checked on 2026-11-23 against official release pages. Pin patches in the implementation and OCI images; recheck before the runtime foundation PR.

| Component | Chosen version | Reason / evidence |
|---|---|---|
| Go toolchain | `1.27.4` | Latest patch shown on the official Go release history on the verification date. Go supports a major version until two newer major versions exist. [Go release history](https://go.dev/doc/devel/release). |
| RabbitMQ production | `4.4.1` | Latest listed supported patch on the official support timeline; community support through 2027-07-31. [RabbitMQ release information](https://www.rabbitmq.com/release-information). |
| RabbitMQ compatibility | `3.13.7` | Last listed 3.13 patch; required only for local parity testing. The same official timeline lists this series separately from currently community-supported production lines. |

Do not infer support from a tag existing in a registry; retain the resolved patch and primary release evidence below.

## Resolved in the implementation

| Component | Resolved version | Evidence |
|---|---|---|
| Go toolchain (runtime) | `1.27.4` (darwin/arm64) | `go.mod` pins `go 1.27.4`; resolved locally via `GOTOOLCHAIN=auto` download; local gate executed with `go version go1.27.4 darwin/arm64` on 2026-11-23. |
| Gin | `v1.12.0` | Latest GitHub release of `gin-gonic/gin` (tag `v1.12.0`, published 2026-02-28), confirmed via GitHub Releases API on 2026-11-23; resolved in `go.mod` and exercised by the local gate and operational-surface smoke. |
| pgx | `v5.11.0` | Latest GitHub release of `jackc/pgx` (2026-09-07), GitHub Releases API on 2026-11-29. |
| golang-migrate | `v4.20.1` | Latest GitHub release of `golang-migrate/migrate` (2026-09-09), GitHub Releases API on 2026-11-29. |
| WireMock | `3.13.2` | Pinned local stub image; the official Docker project lists the `3.13.2-2` image tag and verifies the image in its build workflow. [WireMock Docker tags](https://github.com/wiremock/wiremock-docker), [build workflow](https://github.com/wiremock/wiremock-docker/blob/main/.github/workflows/main.yml). |
| Stripe Go SDK | `v87.2.0` | Resolved by the Go module proxy for stable API generation `v87`; Stripe's official SDK documents the `/v87` import path and API-version mapping. [Stripe Go SDK](https://github.com/stripe/stripe-go), [v87 migration guide](https://github.com/stripe/stripe-go/wiki). |
| amqp091-go | `v1.17.0` | Latest GitHub release of `rabbitmq/amqp091-go` (2026-11-17), GitHub Releases API on 2026-11-29. Outbox publisher (mandatory + confirms + returns) and inbox consumer. |
| Testcontainers for Go | `v0.45.0` (core, `modules/postgres`, `modules/redis`, `modules/rabbitmq`) | Latest GitHub release of `testcontainers/testcontainers-go` (2026-11-05), GitHub Releases API on 2026-11-29; modules share the core release tag. Integration tests require Docker and fail instead of skipping. |
| go-redis | `v9.24.1` | Latest GitHub release of `redis/go-redis` (2026-11-27), GitHub Releases API on 2026-11-29. Auth rate-limit Lua counter. |
| golang.org/x/crypto | `v0.59.0` | Newest tag of `golang/crypto` (the repository publishes tags, not GitHub releases), GitHub tags API on 2026-11-29. BCrypt password hashing (reference cost 10). |
| PostgreSQL image | `postgres:16.16-alpine` | Compose and Testcontainers; manifest resolved from Docker Hub on 2026-11-29. |
| Redis image | `redis:7.4.7-alpine` | Compose and Testcontainers (`internal/shared/testinfra`); manifest resolved from Docker Hub on 2026-11-29. |
| RabbitMQ image (local) | `rabbitmq:3.13.7-management-alpine` | Compose compatibility line; manifest resolved from Docker Hub on 2026-11-29. |
| Build/runtime images | `golang:1.27.4-alpine`, `alpine:3.24.1` | `deploy/Dockerfile`; manifests resolved from Docker Hub on 2026-11-29. |
| golangci-lint | `v2.15.0` | Pinned Go install in `scripts/install-local-tools.sh`; [official release](https://github.com/golangci/golangci-lint/releases/tag/v2.15.0). |
| govulncheck | `v1.10.0` | Pinned Go install; run with the Go 1.27.4 toolchain first on `PATH` (older releases panic on Go 1.27 types); [official release](https://github.com/golang/vuln/releases/tag/v1.10.0). |
| kubeconform | `v0.8.0` | Pinned Go install; [official release](https://github.com/yannh/kubeconform/releases/tag/v0.8.0). |
| Kustomize | `v5.8.3` | Pinned Go install; [official release](https://github.com/kubernetes-sigs/kustomize/releases/tag/kustomize%2Fv5.8.3). |
| k6 | `v2.4.0` | Pinned local runner image; [official release](https://github.com/grafana/k6/releases/tag/v2.4.0). |
| Gitleaks | `v8.30.1` | Pinned official container in the local gate; [release](https://github.com/gitleaks/gitleaks/releases/tag/v8.30.1), [container package](https://github.com/gitleaks/gitleaks/pkgs/container/gitleaks). |
| Trivy | `v0.76.2` | Pinned scanner container in the local gate; [official release](https://github.com/aquasecurity/trivy/releases/tag/v0.76.2). |
| Redocly CLI | `v2.84.0` | Pinned `npm exec` OpenAPI validator; [official release](https://github.com/Redocly/redocly-cli/releases/tag/v2.84.0). |
| Newman | `v6.2.3` | Pinned installed CLI checked by the API E2E smoke; [official release](https://github.com/postmanlabs/newman/releases/tag/v6.2.3). |


## Eval

- `bash scripts/install-local-tools.sh` asserts the local Go validators' versions. `bash scripts/ci-local.sh` records the release-gate commands and exit codes; run it on the exact final SHA before merge.
