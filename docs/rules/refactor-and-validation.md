---
title: Refactor and validation rules
status: active
updated: 2026-11-23
related: [../spec/payments-platform-go.md, ../paridade-java-go.md]
---

# Refactor and validation rules

- Preserve every row in the parity matrix or record an explicit, tested behavioral difference.
- Keep domain rules deterministic and testable without infrastructure. Exercise SQL, Redis, AMQP, HTTP and cryptography adapters against their real local/container implementation where semantics require it.
- Do not disable tests or allow a missing integration prerequisite to count as success. The strict local gate reports prerequisite failures and integration-test count.
- Inspect the full diff against the PR base. Resolve all blocking review findings, run the gate and applicable smokes on the exact final commit, and record exit codes and SHA in the PR.
- Use a unique Compose project and named volumes; never reset or remove shared Java containers, databases, queues, or worktrees.
- Keep documentation front matter, the `docs/llms.txt` index, and an `## Eval` section on each operational or feature guide aligned with implemented commands.

## Eval

- `bash scripts/validate-docs.sh` enforces documentation structure. `scripts/ci-local.sh` and executable architecture/schema checks will enforce the remaining rules once the foundation slice is implemented.
