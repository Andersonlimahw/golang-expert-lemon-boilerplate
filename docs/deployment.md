---
title: Deployment templates and local production checks
status: template-only
updated: 2026-11-30
related: [spec/payments-platform-go.md, platform-versions.md, observability.md]
---

# Deployment templates and local production checks

`deploy/k8s/overlays/staging`, `deploy/k8s/overlays/production`, `deploy/cloudrun/service.yaml`, `railway.json`, and `render.yaml` are templates. No cloud resources, public images, or live payments are used by the local checks. Replace the image and secret references in an authorized deployment environment before applying any template.

The Kubernetes manifests include probes, bounded resources, rolling update, HPA, PDB, a dedicated migration Job, non-root/read-only container settings, and an ingress restricted to the API service. `payments-secret` must be created from operator-managed secrets; `secret.example.yaml` contains placeholders and is not a production credential source. The NetworkPolicy denies general Internet egress and uses `192.0.2.0/24` only as a documentation placeholder for managed endpoints. Replace it with exact database, cache, broker, provider, and fraud-service CIDRs in the environment overlay before deployment; the placeholder policy cannot reach production services.

The local `production` Compose profile exercises startup checks, health/readiness, disabled docs, protected metrics, signed configuration requirements, and RabbitMQ 4.4.1 topology using synthetic credentials. Its fake provider URLs stay inside the isolated Compose network; the payment is expected to remain `UNDER_REVIEW`. This does not verify a live provider, cloud secret manager, ingress, cluster policy enforcement, backup, restore, or production rollout.

## Rollout order (Kubernetes)

`kubectl apply -k` would create the migration Job and the Deployment together, so apply them in two steps. Replace `<env>` with `staging` or `production`; namespaces are `payments-staging` and `payments-production`.

1. Create the namespace and `payments-secret` from the operator's secret manager. Never apply `secret.example.yaml`.
2. Delete the previous release's Job, because its pod template is immutable: `kubectl -n payments-<env> delete job payments-migration --ignore-not-found`.
3. Run only the migration: `kubectl apply -k deploy/k8s/overlays/<env> -l app.kubernetes.io/component=migration`, then `kubectl -n payments-<env> wait --for=condition=complete job/payments-migration --timeout=600s`. Stop if the Job fails; the running Deployment is untouched.
4. Roll out the API: `kubectl apply -k deploy/k8s/overlays/<env>`, then `kubectl -n payments-<env> rollout status deploy/payments-api --timeout=300s`. `maxUnavailable: 0` and readiness keep old pods serving until new pods are ready.

## Rollback

Migrations are forward-only and must stay backward-compatible with the previous release (expand first, contract in a later release). Roll back code with `kubectl -n payments-<env> rollout undo deploy/payments-api`; do not run down migrations. A release that needs a breaking schema change must ship in two steps so the previous image keeps working on the expanded schema.

## Restore runbook

1. Scale the API to zero (`kubectl -n payments-<env> scale deploy/payments-api --replicas=0`) so no writes reach the damaged database.
2. Restore the managed PostgreSQL backup or point-in-time copy into a new instance; keep the damaged instance for analysis.
3. Run the migration Job against the restored instance (step 3 above) after updating `DATABASE_URL` in `payments-secret`.
4. LGPD: a backup taken before an erasure still contains that user's encrypted data key in `user_crypto_keys`. Re-run every erasure request processed after the restore point before reopening traffic.
5. Scale the API back up and watch readiness, outbox backlog, and DLQ metrics. Consumers deduplicate redelivered outbox messages through the `processed_events` inbox.

This runbook has not been executed against a real cluster or managed database.

## Local checks

- `bash scripts/validate-k8s.sh` renders both overlays and validates their Kubernetes 1.35 schemas.
- `bash scripts/smoke-production-config.sh` exercises the local production Compose profile with generated local-only credentials.
- `bash scripts/ci-local.sh` runs these checks as part of the release gate.

## Eval

- Kustomize and kubeconform validate manifest output locally; no cluster was contacted.
- The production Compose smoke verifies only the synthetic local path described above; cloud deployment and live-provider behavior remain unverified.
