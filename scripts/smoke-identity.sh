#!/usr/bin/env bash
# Real local smoke for the identity slice on the Compose stack: builds the
# image, migrates, starts the API with PostgreSQL and Redis, and drives the
# auth contract over HTTP. Uses an isolated Compose project (no fixed host
# containers or ports besides SMOKE_PORT) and removes its volumes on exit.
# Tokens and passwords are never printed.
set -euo pipefail

cd "$(dirname "$0")/.."
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
project="golang-payments-identity-smoke-$$"
port="${SMOKE_PORT:-18083}"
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
    # Problem documents carry no secrets; print title/detail to diagnose.
    echo "FAIL ${label}: ${got} (want ${want}) title=$(field title) detail=$(field detail) invalidParams=$(field invalidParams)"
    failures=$((failures + 1))
  fi
}

# post PATH JSON -> prints the HTTP status; body and headers land in $work.
post() {
  curl -s -o "$body" -D "$headers" -w '%{http_code}' -X POST "${base}$1" \
    -H 'Content-Type: application/json' --data-binary "$2" || true
}

delete_user() {
  curl -s -o "$body" -D "$headers" -w '%{http_code}' -X DELETE "${base}/api/v1/users/$1" \
    -H "Authorization: Bearer $2" || true
}

# JSON bodies are built with printf: an inline "{..,..}" inside "$(...)"
# undergoes brace expansion in bash and silently splits the body.
login_json() { printf '{"email":"%s","password":"%s"}' "$1" "$2"; }
refresh_json() { printf '{"refreshToken":"%s"}' "$1"; }
field() { python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get(sys.argv[2], ""))' "$body" "$1" 2>/dev/null || true; }
header() { tr -d '\r' <"$headers" | awk -v name="$(echo "$1" | tr '[:upper:]' '[:lower:]')" \
  'BEGIN{FS=": "} tolower($1)==name {print $2}'; }

export PAYMENTS_HOST_PORT="$port"
# Colima forwards ports without failing on a host collision, so a stray local
# listener would silently answer instead of the container. Refuse to run.
if curl -s -o /dev/null --max-time 2 "${base}/"; then
  echo "FAIL port ${port} already has a listener; set SMOKE_PORT"
  exit 1
fi
"${compose[@]}" build --quiet migrate
"${compose[@]}" up -d --wait api >/dev/null

email="smoke-$(date +%s)-$RANDOM@example.com"
register_body="$(printf '{"email":"%s","password":"password123","displayName":"Smoke Tester"}' "$email")"
login_body="$(login_json "$email" "password123")"

check "register" 201 "$(post /api/v1/auth/register "$register_body")"
user_id="$(field id)"
check "register Location" "/api/v1/users/${user_id}" "$(header Location)"
check "register roles" "['USER']" "$(field roles)"

check "duplicate register" 409 "$(post /api/v1/auth/register "$register_body")"
check "duplicate content type" "application/problem+json; charset=utf-8" "$(header Content-Type)"

check "login" 200 "$(post /api/v1/auth/login "$login_body")"
check "login tokenType" "Bearer" "$(field tokenType)"
check "login expiresIn" "900" "$(field expiresIn)"
first_refresh="$(field refreshToken)"

first_body="$(refresh_json "$first_refresh")"
check "refresh" 200 "$(post /api/v1/auth/refresh "$first_body")"
rotated_refresh="$(field refreshToken)"
rotated_body="$(refresh_json "$rotated_refresh")"
if [ -n "$rotated_refresh" ] && [ "$rotated_refresh" != "$first_refresh" ]; then
  echo "PASS refresh rotated the token"
else
  echo "FAIL refresh rotated the token"
  failures=$((failures + 1))
fi
check "reuse of consumed token" 401 "$(post /api/v1/auth/refresh "$first_body")"
check "rotated token after reuse (family revoked)" 401 "$(post /api/v1/auth/refresh "$rotated_body")"

check "second login" 200 "$(post /api/v1/auth/login "$login_body")"
session_body="$(refresh_json "$(field refreshToken)")"
check "logout" 204 "$(post /api/v1/auth/logout "$session_body")"
check "refresh after logout" 401 "$(post /api/v1/auth/refresh "$session_body")"
check "logout without body" 204 "$(curl -s -o /dev/null -w '%{http_code}' -X POST "${base}/api/v1/auth/logout" || true)"

bad_body="$(login_json "$email" "wrong-password")"
check "bad credentials" 401 "$(post /api/v1/auth/login "$bad_body")"
check "bad credentials content type" "application/problem+json; charset=utf-8" "$(header Content-Type)"

# Prove the owner can erase the account and repeat the operation safely. The
# access token remains usable for this idempotent retry, while refresh is denied.
check "login before erasure" 200 "$(post /api/v1/auth/login "$login_body")"
erasure_access="$(field accessToken)"
erasure_refresh="$(field refreshToken)"
if [ -z "$erasure_access" ] || [ -z "$erasure_refresh" ]; then
  echo "FAIL erasure login returned tokens"
  failures=$((failures + 1))
fi
check "owner delete" 204 "$(delete_user "$user_id" "$erasure_access")"
check "repeat owner delete" 204 "$(delete_user "$user_id" "$erasure_access")"
check "refresh after erasure" 401 "$(post /api/v1/auth/refresh "$(refresh_json "$erasure_refresh")")"

# Prior auth scenarios consume 11 IP quota calls; the tenth loop request is
# the 21st overall and must be rejected.
limited=""
for attempt in $(seq 1 15); do
  quota_body="$(login_json "quota-${attempt}-${RANDOM}@example.com" "wrong-password")"
  code="$(post /api/v1/auth/login "$quota_body")"
  if [ "$code" = 429 ]; then
    limited="$attempt"
    break
  fi
done
check "IP rate limit" 429 "${code}"
check "IP rate limit after 20 calls" 10 "${limited}"
check "Retry-After" 60 "$(header Retry-After)"
check "rate limit content type" "application/problem+json; charset=utf-8" "$(header Content-Type)"

if [ "$failures" -ne 0 ]; then
  echo "smoke-identity: ${failures} failure(s)"
  exit 1
fi
echo "smoke-identity: PASS"
