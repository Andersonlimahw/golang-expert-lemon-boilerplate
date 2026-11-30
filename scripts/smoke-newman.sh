#!/usr/bin/env bash
# Runs the committed Postman API collection against a disposable local stack.
set -euo pipefail

cd "$(dirname "$0")/.."
bash scripts/setup-local-secrets.sh >/dev/null
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh

project="golang-payments-newman-smoke-$$"
port="${SMOKE_PORT:-18087}"
compose=("${COMPOSE[@]}" -p "$project" -f deploy/compose.yaml)
base="http://127.0.0.1:${port}"

cleanup() {
  PAYMENTS_HOST_PORT="$port" "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
}
trap cleanup EXIT

version="$(rtk proxy newman --version)"
if [ "$version" != 6.2.3 ]; then
  echo "FAIL Newman must be 6.2.3; found ${version}"
  exit 1
fi
export PAYMENTS_HOST_PORT="$port"
if rtk proxy curl -fsS --max-time 2 "${base}/" >/dev/null 2>&1; then
  echo "FAIL port ${port} already has a listener; set SMOKE_PORT"
  exit 1
fi
"${compose[@]}" build --quiet migrate
"${compose[@]}" up -d --wait api >/dev/null
rtk proxy newman run postman/payments-platform.local.postman_collection.json \
  --env-var "baseUrl=${base}" \
  --env-var 'password=local-newman-password-123' \
  --delay-request 250 \
  --bail
