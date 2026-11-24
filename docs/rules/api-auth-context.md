---
title: API authentication context rule
status: active
updated: 2026-11-23
related: [../spec/payments-platform-go.md, ../architecture.md]
---

# API authentication context rule

The caller identity and roles must come only from a verified access token. Do not put caller IDs or roles in request DTOs, query parameters, path fields that select authority, OpenAPI schemas, or client-controlled headers. Handlers receive the authenticated principal from middleware and pass it explicitly to the use case.

Resource access must preserve the reference's owner/admin/reviewer rules. Return 404 for an ordinary caller who cannot see another user's payment, to avoid confirming the resource exists.

## Eval

- `bash scripts/validate-docs.sh` checks this guide. Foundation must test forged identity fields, missing/invalid tokens, role checks, and cross-user 404 behavior through real HTTP handlers.
