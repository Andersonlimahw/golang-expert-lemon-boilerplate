#!/usr/bin/env bash
# Real local HTTP smoke for payment create, replay, read, list, confirm and
# cancel against the isolated Compose stack and local WireMock providers.
set -euo pipefail

cd "$(dirname "$0")/.."
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
project="golang-payments-http-smoke-$$"
port="${SMOKE_PORT:-18084}"
compose=("${COMPOSE[@]}" -p "$project" -f deploy/compose.yaml)
base="http://127.0.0.1:${port}"
failures=0
work="$(mktemp -d)"
body="$work/body.json"
headers="$work/headers.txt"

cleanup() {
  PAYMENTS_HOST_PORT="$port" "${compose[@]}" down -v --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

check() {
  local label="$1" want="$2" got="$3"
  if [ "$got" = "$want" ]; then
    echo "PASS ${label}: ${got}"
  else
    echo "FAIL ${label}: ${got} (want ${want}) title=$(field title) detail=$(field detail)"
    failures=$((failures + 1))
  fi
}

post() {
  local path="$1" payload="$2" key="${3:-}"
  local -a headers_for_request=("-H" "Content-Type: application/json" "-H" "Authorization: Bearer $token")
  if [ -n "$key" ]; then
    headers_for_request+=("-H" "Idempotency-Key: $key")
  fi
  curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}${path}" \
    "${headers_for_request[@]}" --data-binary "$payload" || true
}
get() {
  curl -s -o "$body" -D "$headers" -w '%{http_code}' \
    -H "Authorization: Bearer $token" "${base}$1" || true
}
field() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], ""))' "$body" "$1" 2>/dev/null || true; }
header() { tr -d '\r' <"$headers" | awk -v name="$(echo "$1" | tr '[:upper:]' '[:lower:]')" \
  'BEGIN{FS=": "} tolower($1)==name {print $2}'; }

export PAYMENTS_HOST_PORT="$port"
if curl -s -o /dev/null --max-time 2 "${base}/"; then
  echo "FAIL port ${port} already has a listener; set SMOKE_PORT"
  exit 1
fi
"${compose[@]}" build --quiet migrate
"${compose[@]}" up -d --wait api >/dev/null

email="payments-smoke-$(date +%s)-$RANDOM@example.com"
register_body="$(printf '{"email":"%s","password":"password123","displayName":"Smoke Tester"}' "$email")"
register_code="$(curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}/api/v1/auth/register" \
  -H 'Content-Type: application/json' --data-binary "$register_body" || true)"
check "register" 201 "$register_code"
login_body="$(printf '{"email":"%s","password":"%s"}' "$email" "password123")"
login_code="$(curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}/api/v1/auth/login" \
  -H 'Content-Type: application/json' --data-binary "$login_body" || true)"
check "login" 200 "$login_code"
token="$(field accessToken)"
if [ -z "$token" ]; then
  echo "FAIL login returned no access token"
  exit 1
fi

create_body='{"amount":12.25,"currency":"USD","description":"synthetic local payment"}'
create_key="payments-smoke-create-$(date +%s)-$RANDOM"
create_code="$(post /api/v1/payments "$create_body" "$create_key")"
check "payment create" 201 "$create_code"
payment_id="$(field id)"
check "payment status" PENDING "$(field status)"
check "payment Location" "/api/v1/payments/${payment_id}" "$(header Location)"
replay_code="$(post /api/v1/payments "$create_body" "$create_key")"
check "idempotency replay" 201 "$replay_code"
check "replay header" true "$(header Idempotent-Replayed)"
check "replay Location" "/api/v1/payments/${payment_id}" "$(header Location)"
check "replay stable id" "$payment_id" "$(field id)"

detail_code="$(get "/api/v1/payments/${payment_id}")"
check "payment detail" 200 "$detail_code"
check "payment detail id" "$payment_id" "$(field id)"
list_code="$(get '/api/v1/payments?page=0&size=20')"
check "owner payment list" 200 "$list_code"
check "owner list contains payment" true "$(python3 -c 'import json,sys; data=json.load(open(sys.argv[1])); print(str(any(item.get("id")==sys.argv[2] for item in data.get("items", []))).lower())' "$body" "$payment_id")"

confirm_code="$(post "/api/v1/payments/${payment_id}/confirm" '')"
check "payment confirm" 200 "$confirm_code"
check "confirmed status" COMPLETED "$(field status)"

# History and notifications are asynchronous read models. Poll the real Compose
# stack rather than assuming the workers have caught up when the command returns.
history_code=""
history_has_completed=false
for _ in $(seq 1 20); do
  history_code="$(get "/api/v1/payments/${payment_id}/history")"
  history_has_completed="$(python3 -c 'import json,sys; data=json.load(open(sys.argv[1])); print(str(any(item.get("status")=="COMPLETED" for item in data.get("items", []))).lower())' "$body")"
  if [ "$history_code" = 200 ] && [ "$history_has_completed" = true ]; then break; fi
  sleep 1
done
check "async payment history" 200 "$history_code"
check "history contains completed event" true "$history_has_completed"

notifications_code=""
has_completed_notification=false
for _ in $(seq 1 20); do
  notifications_code="$(get '/api/v1/notifications')"
  has_completed_notification="$(python3 -c 'import json,sys; data=json.load(open(sys.argv[1])); print(str(any(item.get("paymentId")==sys.argv[2] and item.get("type")=="PAYMENT_COMPLETED" for item in data)).lower())' "$body" "$payment_id")"
  if [ "$notifications_code" = 200 ] && [ "$has_completed_notification" = true ]; then break; fi
  sleep 1
done
check "async notifications" 200 "$notifications_code"
check "notification consumer delivered completed event" true "$has_completed_notification"

cancel_key="payments-smoke-cancel-$(date +%s)-$RANDOM"
cancel_create="$(post /api/v1/payments '{"amount":7.00,"currency":"USD"}' "$cancel_key")"
check "cancel seed" 201 "$cancel_create"
cancel_id="$(field id)"
cancel_code="$(post "/api/v1/payments/${cancel_id}/cancel" '')"
check "payment cancel" 200 "$cancel_code"
check "cancelled status" CANCELLED "$(field status)"

# A signature-only callback can settle a synthetic local Stripe payment without
# bearer auth. The body bytes sent here are the bytes signed below.
webhook_key="payments-smoke-webhook-$(date +%s)-$RANDOM"
webhook_create="$(post /api/v1/payments '{"amount":9.50,"currency":"USD","description":"synthetic webhook payment"}' "$webhook_key")"
check "webhook seed" 201 "$webhook_create"
webhook_payment_id="$(field id)"
webhook_reference="$("${compose[@]}" exec -T postgres psql -U payments -d payments -Atc \
  "SELECT provider_reference FROM payments WHERE id='${webhook_payment_id}'::uuid")"
if [ -z "$webhook_reference" ]; then
  echo "FAIL webhook seed has no Stripe provider reference"
  failures=$((failures + 1))
else
  webhook_event_id="evt_smoke_$(date +%s)_$RANDOM"
  webhook_timestamp="$(date +%s)"
  webhook_secret="${STRIPE_WEBHOOK_SECRET:-whsec_local_dev}"
  signed_event="$(python3 -c 'import hashlib,hmac,json,sys; event={"id":sys.argv[1],"type":"payment_intent.succeeded","created":int(sys.argv[2]),"data":{"object":{"id":sys.argv[3],"metadata":{"payment_id":sys.argv[4]}}}}; body=json.dumps(event,separators=(",",":")); signature=hmac.new(sys.argv[5].encode(),(sys.argv[2]+"."+body).encode(),hashlib.sha256).hexdigest(); print(body+"\t"+"t="+sys.argv[2]+",v1="+signature)' \
    "$webhook_event_id" "$webhook_timestamp" "$webhook_reference" "$webhook_payment_id" "$webhook_secret")"
  webhook_body="${signed_event%%$'\t'*}"
  webhook_signature="${signed_event#*$'\t'}"
  webhook_code="$(curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}/api/v1/webhooks/payments/stripe" \
    -H 'Content-Type: application/json' -H "Stripe-Signature: $webhook_signature" --data-binary "$webhook_body" || true)"
  check "signature-only webhook settlement" 200 "$webhook_code"
  check "webhook outcome" COMPLETED "$(field outcome)"
  webhook_duplicate_code="$(curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}/api/v1/webhooks/payments/stripe" \
    -H 'Content-Type: application/json' -H "Stripe-Signature: $webhook_signature" --data-binary "$webhook_body" || true)"
  check "webhook duplicate delivery" 200 "$webhook_duplicate_code"
  check "duplicate webhook outcome" DUPLICATE "$(field outcome)"
fi

if [ "$failures" -ne 0 ]; then
  echo "smoke-payments: ${failures} failure(s)"
  exit 1
fi
echo "smoke-payments: PASS"
