#!/usr/bin/env bash
# Exercises the protected metrics route, Prometheus scrape, OTLP trace export,
# and local payment flow on an isolated Compose observability stack.
set -euo pipefail

cd "$(dirname "$0")/.."
bash scripts/setup-local-secrets.sh >/dev/null
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
project="golang-payments-observability-smoke-$$"
port="${SMOKE_PORT:-18086}"
compose=("${COMPOSE[@]}" -p "$project" -f deploy/compose.yaml -f deploy/compose.observability.yaml)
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
"${compose[@]}" up -d --wait api prometheus grafana jaeger >/dev/null

unauthenticated="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/actuator/prometheus" || true)"
check "metrics without bearer" 401 "$unauthenticated"
docs="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/v3/api-docs" || true)"
check "API docs disabled by default" 404 "$docs"

metrics_token="$(rtk proxy cat .local/metrics-scrape-token)"
authorized="$(rtk proxy curl -s -o "$body" -D "$headers" -w '%{http_code}' "${base}/actuator/prometheus" -H "Authorization: Bearer $metrics_token" || true)"
check "metrics with generated scrape token" 200 "$authorized"
# Broker and database series are read at scrape time and omitted on a
# transient failure, so allow a few scrapes right after startup.
operational_seen=false
for attempt in $(seq 1 10); do
  if [ "$attempt" -gt 1 ]; then
    rtk proxy sleep 1
    rtk proxy curl -s -o "$body" "${base}/actuator/prometheus" -H "Authorization: Bearer $metrics_token" >/dev/null || true
  fi
  if rtk proxy rg -q '^payments_outbox_pending ' "$body" && rtk proxy rg -q '^payments_queue_messages' "$body"; then
    operational_seen=true
    break
  fi
done
if [ "$operational_seen" != true ]; then
  echo "FAIL operational outbox and queue metrics missing"
  failures=$((failures + 1))
else
  echo "PASS operational outbox and queue metrics present"
fi

email="observability-smoke-$(rtk proxy date +%s)-${RANDOM}@example.com"
register="$(rtk proxy printf '{"email":"%s","password":"password123","displayName":"Observability Smoke"}' "$email")"
registered="$(rtk proxy curl -s -o "$body" -w '%{http_code}' -X POST "${base}/api/v1/auth/register" -H 'Content-Type: application/json' --data-binary "$register" || true)"
check "synthetic registration" 201 "$registered"
login="$(rtk proxy printf '{"email":"%s","password":"password123"}' "$email")"
logged_in="$(rtk proxy curl -s -o "$body" -w '%{http_code}' -X POST "${base}/api/v1/auth/login" -H 'Content-Type: application/json' --data-binary "$login" || true)"
check "synthetic login" 200 "$logged_in"
token="$(field accessToken)"
if [ -z "$token" ]; then
  echo "FAIL login did not return an access token"
  exit 1
fi
created="$(rtk proxy curl -s -o "$body" -w '%{http_code}' -X POST "${base}/api/v1/payments" \
  -H 'Content-Type: application/json' -H "Authorization: Bearer $token" -H 'Idempotency-Key: observability-smoke-payment' \
  --data-binary '{"amount":1.25,"currency":"USD","description":"synthetic local observability smoke"}' || true)"
check "synthetic payment create" 201 "$created"
payment_id="$(field id)"

scrape="$(rtk proxy curl -s -o "$body" -w '%{http_code}' "${base}/actuator/prometheus" -H "Authorization: Bearer $metrics_token" || true)"
check "metrics after API traffic" 200 "$scrape"
if rtk proxy rg -F -q "$email" "$body" || { [ -n "$payment_id" ] && rtk proxy rg -F -q "$payment_id" "$body"; }; then
  echo "FAIL Prometheus output includes a user or payment identifier"
  failures=$((failures + 1))
else
  echo "PASS Prometheus output has no tested user or payment identifiers"
fi

prometheus_up=false
for _ in $(seq 1 40); do
  query="$(rtk proxy curl -sG "http://127.0.0.1:9090/api/v1/query" --data-urlencode 'query=up{job="payments-platform"}' || true)"
  if [ "$(rtk proxy python3 -c 'import json,sys; data=json.loads(sys.argv[1]); print(str(bool(data.get("data",{}).get("result")) and data["data"]["result"][0].get("value",[None,None])[1]=="1").lower())' "$query" 2>/dev/null || true)" = true ]; then
    prometheus_up=true
    break
  fi
  rtk proxy sleep 1
done
check "Prometheus authenticated scrape" true "$prometheus_up"

trace_seen=false
for _ in $(seq 1 20); do
  # Jaeger 2.x removed the legacy /api/services route; use the api_v3 query API.
  services="$(rtk proxy curl -s 'http://127.0.0.1:16686/api/v3/services' || true)"
  if [[ "$services" == *payments-platform* ]]; then
    trace_seen=true
    break
  fi
  rtk proxy sleep 1
done
check "OTLP trace visible in local Jaeger" true "$trace_seen"

if [ "$failures" -ne 0 ]; then
  echo "smoke-observability: ${failures} failure(s)"
  exit 1
fi
echo "smoke-observability: PASS"
