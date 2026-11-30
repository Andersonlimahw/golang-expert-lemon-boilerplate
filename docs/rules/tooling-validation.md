---
title: Pinned local validation tools
status: active
updated: 2026-11-30
related: [../spec/payments-platform-go.md, ../platform-versions.md, refactor-and-validation.md]
---

# Pinned local validation tools

- Do not rely on optional host-global validators. Install Go validators with `bash scripts/install-local-tools.sh`; the gate pins Redocly, Gitleaks, Trivy, and k6.
- When a Go-installed CLI reports `development`, verify its embedded module version with `go version -m <binary>` rather than trusting that display string.
- Keep generated secrets and downloaded tools under ignored `.local/` and `.tools/` paths. Never print secret values in gate output or evidence.
- If a validator is missing, install or invoke its pinned version. Do not report an unrun validator as passed or substitute an unpinned version.
- If a local gate fails, record the exact command, exit code, and failure summary; fix the cause and rerun the affected gate plus the complete release gate on the final SHA.
- Keep GitHub Actions disabled. The local release gate is `bash scripts/ci-local.sh`, also exposed by `bash scripts/gate.sh` and `make gate`.

## Eval

- `bash scripts/install-local-tools.sh` asserts pinned Go validator versions.
- `bash scripts/ci-local.sh` runs tests, scanners, deployment validation, HTTP smokes, and all four k6 scenarios.
