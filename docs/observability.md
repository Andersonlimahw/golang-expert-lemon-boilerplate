---
title: Local observability
status: implemented
updated: 2026-11-30
related: [spec/payments-platform-go.md, platform-versions.md, deployment.md]
---

# Local observability

The API exports request latency by HTTP method, route template, and status; process/runtime metrics; PostgreSQL pool and wait metrics; cache hit/miss metrics; unpublished and parked outbox counts and lag; async projection lag; and RabbitMQ ready-message counts. Labels use route templates and fixed queue/projection names, never user, payment, or token identifiers. The Prometheus endpoint uses an ADMIN JWT or the dedicated scrape bearer token.

OpenTelemetry traces are exported through OTLP/HTTP when `OTEL_EXPORTER_OTLP_ENDPOINT` is set. `TRACING_SAMPLING_PROBABILITY` accepts a value from 0 to 1; use a lower production value. The default local Compose profile samples all traces. The included Prometheus rules and Grafana dashboard are local operational starting points, not production SLOs.

## Run locally

1. Run `bash scripts/setup-local-secrets.sh` once. It creates `.local/metrics-scrape-token` with mode 0600 and stores the local LGPD key in ignored `.env`.
2. Run `bash scripts/compose-stack.sh observability up -d --wait api prometheus grafana jaeger` or `make observability-up`.
3. Open Prometheus at `http://127.0.0.1:9090`, Grafana at `http://127.0.0.1:3000`, and Jaeger at `http://127.0.0.1:16686`.
4. Run `bash scripts/smoke-observability.sh` to verify protected metrics, an authenticated Prometheus scrape, identifier-free output, and an exported trace.
5. Stop the stack with `make observability-down`.

API docs are disabled by default. Enabling `API_DOCS_ENABLED` still requires ADMIN authentication. `EXPOSE_PUBLIC_DOCS_AND_METRICS=true` is rejected at startup; do not put the scrape token in a URL or expose the local dashboards directly to the Internet.

## Eval

- `bash scripts/compose-stack.sh observability config --quiet` validates the local stack definition.
- `bash scripts/smoke-observability.sh` verifies the protected endpoint and local Prometheus/Jaeger flow.
- `bash scripts/ci-local.sh` runs both checks along with the complete local release gate.
