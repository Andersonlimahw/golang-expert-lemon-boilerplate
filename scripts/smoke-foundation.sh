#!/usr/bin/env bash
# Real local smoke for the runtime foundation: builds the image, runs the
# migration job, starts the API on the Compose stack and probes the
# operational surface, including readiness turning DOWN without PostgreSQL.
# Uses an isolated Compose project and removes its volumes on exit.
set -euo pipefail

cd "$(dirname "$0")/.."
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
project="golang-payments-smoke-$$"
port="${SMOKE_PORT:-18081}"
compose=("${COMPOSE[@]}" -p "$project" -f deploy/compose.yaml)
base="http://127.0.0.1:${port}"
failures=0

cleanup() { PAYMENTS_HOST_PORT="$port" "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true; }
trap cleanup EXIT

expect() {
  local label="$1" want="$2" path="$3" got
  got=$(curl -s -o /dev/null -w '%{http_code}' "${base}${path}" || true)
  if [ "$got" = "$want" ]; then
    echo "PASS ${label}: ${path} -> ${got}"
  else
    echo "FAIL ${label}: ${path} -> ${got} (want ${want})"
    failures=$((failures + 1))
  fi
}

export PAYMENTS_HOST_PORT="$port"
# Colima forwards ports without failing on a host collision, so a stray local
# listener would silently answer instead of the container. Refuse to run.
if curl -s -o /dev/null --max-time 2 "${base}/"; then
  echo "FAIL port ${port} already has a listener; set SMOKE_PORT"
  exit 1
fi
"${compose[@]}" build --quiet migrate
"${compose[@]}" up -d --wait api >/dev/null

expect "health" 200 /actuator/health
expect "readiness" 200 /actuator/health/readiness
expect "liveness" 200 /actuator/health/liveness
expect "info" 200 /actuator/info
expect "unknown" 404 /actuator/unknown

# Migrations are idempotent: a second run on a current schema must succeed.
if "${compose[@]}" run --rm --no-deps migrate >/dev/null 2>&1; then
  echo "PASS migrate re-run: exit 0"
else
  echo "FAIL migrate re-run: non-zero exit"
  failures=$((failures + 1))
fi

"${compose[@]}" stop postgres >/dev/null
# Pooled connections notice the shutdown asynchronously; poll up to 20 s.
for _ in $(seq 1 20); do
  [ "$(curl -s -o /dev/null -w '%{http_code}' "${base}/actuator/health/readiness" || true)" = 503 ] && break
  sleep 1
done
expect "readiness without db" 503 /actuator/health/readiness
expect "liveness without db" 200 /actuator/health/liveness

if [ "$failures" -ne 0 ]; then
  echo "smoke-foundation: ${failures} failure(s)"
  exit 1
fi
echo "smoke-foundation: PASS"
