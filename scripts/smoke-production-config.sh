#!/usr/bin/env bash
# Starts the production profile on an isolated local Compose project with
# synthetic credentials and internal-only provider URLs. No live gateway is
# contacted; the exercised payment follows the fail-closed review path.
set -euo pipefail

cd "$(dirname "$0")/.."
umask 077
bash scripts/setup-local-secrets.sh >/dev/null

private_key=.local/production-smoke-jwt.pem
public_key=.local/production-smoke-jwt.pub.pem
env_file=.local/production-smoke.env
if [ ! -s "$private_key" ] || [ ! -s "$public_key" ]; then
  rtk proxy openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$private_key" >/dev/null 2>&1
  rtk proxy openssl pkey -in "$private_key" -pubout -out "$public_key" >/dev/null 2>&1
  rtk proxy chmod 600 "$private_key" "$public_key"
fi
private_value="$(rtk proxy python3 -c 'from pathlib import Path; import sys; print(Path(sys.argv[1]).read_text().replace("\n", r"\n"), end="")' "$private_key")"
public_value="$(rtk proxy python3 -c 'from pathlib import Path; import sys; print(Path(sys.argv[1]).read_text().replace("\n", r"\n"), end="")' "$public_key")"
kek_value="$(rtk proxy python3 -c 'from pathlib import Path; import sys; lines=Path(sys.argv[1]).read_text().splitlines(); values=[line.partition("=")[2] for line in lines if line.startswith("LGPD_KEK_BASE64=")]; print(values[0] if len(values)==1 else "")' .env)"
if [ -z "$kek_value" ]; then
  echo "FAIL local KEK is missing"
  exit 1
fi
JWT_PRIVATE_KEY="$private_value" JWT_PUBLIC_KEY="$public_value" LGPD_KEK_BASE64="$kek_value" rtk proxy python3 -c '
from pathlib import Path
import os
p=Path(".local/production-smoke.env")
values={
    "POSTGRES_PASSWORD": "payments-prod-smoke",
    "RABBITMQ_PASSWORD": "payments-prod-smoke",
    "STRIPE_API_KEY": "sk_test_local_only",
    "STRIPE_WEBHOOK_SECRET": "whsec_prod_smoke_only",
    "FRAUD_SCREENING_BASE_URL": "https://wiremock:8443",
    "STRIPE_BASE_URL": "https://wiremock:8443",
    "JWT_PRIVATE_KEY": os.environ["JWT_PRIVATE_KEY"],
    "JWT_PUBLIC_KEY": os.environ["JWT_PUBLIC_KEY"],
    "LGPD_KEK_BASE64": os.environ["LGPD_KEK_BASE64"],
}
tmp=p.with_suffix(".env.tmp")
tmp.write_text("".join(f"{key}={value}\n" for key,value in values.items()))
tmp.chmod(0o600)
tmp.replace(p)
'

# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
project="golang-payments-production-smoke-$$"
port="${SMOKE_PORT:-18085}"
compose=("${COMPOSE[@]}" --env-file .env --env-file "$env_file" -p "$project" -f deploy/compose.yaml -f deploy/compose.production.yaml)
base="http://127.0.0.1:${port}"
work="$(rtk proxy mktemp -d)"
body="$work/body.json"
headers="$work/headers.txt"
failures=0

cleanup() {
  PAYMENTS_HOST_PORT="$port" "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  rtk proxy rm -rf "$work"
}
trap cleanup EXIT

check() {
  local label="$1" want="$2" got="$3"
  if [ "$got" = "$want" ]; then
    echo "PASS ${label}: ${got}"
  else
    echo "FAIL ${label}: ${got} (want ${want})"
    failures=$((failures + 1))
  fi
}
field() { rtk proxy python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], ""))' "$body" "$1" 2>/dev/null || true; }

export PAYMENTS_HOST_PORT="$port"
if rtk proxy curl -fsS --max-time 2 "${base}/" >/dev/null 2>&1; then
  echo "FAIL port ${port} already has a listener; set SMOKE_PORT"
  exit 1
fi
"${compose[@]}" build --quiet migrate
"${compose[@]}" up -d --wait api >/dev/null

ready="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/actuator/health/readiness" || true)"
check "production readiness" 200 "$ready"
docs="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/v3/api-docs" || true)"
check "production docs disabled" 404 "$docs"
metrics="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/actuator/prometheus" || true)"
check "production metrics require bearer" 401 "$metrics"

email="prod-smoke-$(rtk proxy date +%s)-${RANDOM}@example.com"
register="$(rtk proxy printf '{"email":"%s","password":"password123","displayName":"Production Smoke"}' "$email")"
registered="$(rtk proxy curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}/api/v1/auth/register" -H 'Content-Type: application/json' --data-binary "$register" || true)"
check "production registration" 201 "$registered"
login="$(rtk proxy printf '{"email":"%s","password":"password123"}' "$email")"
logged_in="$(rtk proxy curl -s -o "$body" -w '%{http_code}' -X POST "${base}/api/v1/auth/login" -H 'Content-Type: application/json' --data-binary "$login" || true)"
check "production login" 200 "$logged_in"
token="$(field accessToken)"
if [ -z "$token" ]; then
  echo "FAIL production login did not return an access token"
  exit 1
fi
created="$(rtk proxy curl -s -o "$body" -w '%{http_code}' -X POST "${base}/api/v1/payments" \
  -H 'Content-Type: application/json' -H "Authorization: Bearer $token" -H 'Idempotency-Key: production-config-smoke' \
  --data-binary '{"amount":1.25,"currency":"USD","description":"synthetic local production-config smoke"}' || true)"
check "production payment safely held when internal fake TLS endpoint is unavailable" 201 "$created"
check "production payment remains under review" UNDER_REVIEW "$(field status)"

queues="$("${compose[@]}" exec -T rabbitmq rabbitmqctl list_queues name 2>/dev/null || true)"
if [[ "$queues" == *"payments.created.notifications"* && "$queues" == *"payments.created.notifications.dlq"* ]]; then
  echo "PASS RabbitMQ 4.4.1 notification and DLQ topology"
else
  echo "FAIL RabbitMQ production queue topology is incomplete"
  failures=$((failures + 1))
fi

if [ "$failures" -ne 0 ]; then
  echo "smoke-production-config: ${failures} failure(s)"
  exit 1
fi
echo "smoke-production-config: PASS"
