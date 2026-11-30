#!/usr/bin/env bash
# Strict local release gate. Remote GitHub Actions remain disabled.
set -uo pipefail

cd "$(dirname "$0")/.."
rtk proxy mkdir -p .local/ci .local/trivy-cache
log_dir="$PWD/.local/ci"
evidence="$log_dir/evidence.txt"
printf 'local gate started %s\n' "$(rtk proxy date -u +%Y-%m-%dT%H:%M:%SZ)" > "$evidence"

failures=0
stage=0
run_stage() {
  local label="$1"
  shift
  stage=$((stage + 1))
  local log="$log_dir/$(printf '%02d' "$stage").log"
  printf '\n== %s ==\nCOMMAND: ' "$label"
  printf '%q ' "$@"
  printf '\n'
  printf '\nSTAGE %02d %s\nCOMMAND: ' "$stage" "$label" >> "$evidence"
  printf '%q ' "$@" >> "$evidence"
  printf '\n' >> "$evidence"
  "$@" > "$log" 2>&1
  local result=$?
  printf 'EXIT: %s\n' "$result" | rtk proxy tee -a "$evidence"
  if [ "$result" -eq 0 ]; then
    echo "PASS ${label}"
  else
    echo "FAIL ${label}; log: .local/ci/$(printf '%02d' "$stage").log"
    failures=$((failures + 1))
  fi
  if [ "$label" = "four k6 scenarios" ]; then
    rtk proxy rg '^(RESULT |CONTAINER_API |OUTBOX )' "$log" | rtk proxy tee -a "$evidence" || true
  fi
  return 0
}

sha="$(rtk proxy git rev-parse HEAD)"
# A host `go` older than go.mod switches toolchains per command; tools that
# shell out to `go` (govulncheck) must see the selected toolchain directly.
go_root="$(rtk proxy go env GOROOT)"
export PATH="$go_root/bin:$PATH"
go_version="$(rtk proxy go version)"
printf 'git_sha=%s\ngo=%s\n' "$sha" "$go_version" | rtk proxy tee -a "$evidence"
case "$go_version" in
  "go version go1.27.4 "*) ;;
  *) echo "FAIL expected Go 1.27.4"; failures=$((failures + 1)) ;;
esac

rtk proxy bash scripts/setup-local-secrets.sh >/dev/null
if [ ! -x .tools/bin/golangci-lint ] || [ ! -x .tools/bin/govulncheck ] || \
   [ ! -x .tools/bin/kubeconform ] || [ ! -x .tools/bin/kustomize ] || \
   ! .tools/bin/govulncheck -version 2>/dev/null | rtk proxy grep -q 'govulncheck@v1.10.0'; then
  run_stage "install pinned Go validators" rtk proxy bash scripts/install-local-tools.sh
fi
export PATH="$PWD/.tools/bin:$PATH"

printf 'images=postgres:16.16-alpine redis:7.4.7-alpine rabbitmq:3.13.7-management-alpine rabbitmq-production:4.4.1-management-alpine wiremock:3.13.2 jaeger:2.23.0 otel-collector:0.166.0 prometheus:v3.16.0 grafana:13.3.2 elasticsearch:9.5.7 kibana:9.5.7 k6:2.4.0 gitleaks:v8.30.1 trivy:0.76.2\n' | rtk proxy tee -a "$evidence"

run_stage "shell syntax" rtk proxy bash -c 'set -e; for file in scripts/*.sh; do rtk proxy bash -n "$file"; done'
run_stage "Go formatting" rtk proxy bash -c 'files="$(rtk proxy gofmt -l cmd internal)"; if [ -n "$files" ]; then printf "%s\n" "$files"; exit 1; fi'
run_stage "module verification" rtk proxy go mod verify
run_stage "golangci-lint 2.15.0" rtk proxy golangci-lint run --timeout=5m ./...
run_stage "go vet" rtk proxy go vet ./...
run_stage "Go build" rtk proxy go build ./...

test_log="$log_dir/go-test-race.jsonl"
stage=$((stage + 1))
printf '\n== Go race and integration tests ==\nCOMMAND: rtk proxy go test -race -json -count=1 ./...\n'
printf '\nSTAGE %02d Go race and integration tests\nCOMMAND: rtk proxy go test -race -json -count=1 ./...\n' "$stage" >> "$evidence"
rtk proxy go test -race -json -count=1 ./... > "$test_log" 2>&1
test_result=$?
printf 'EXIT: %s\n' "$test_result" | rtk proxy tee -a "$evidence"
if [ "$test_result" -ne 0 ]; then
  echo "FAIL Go race and integration tests; log: .local/ci/go-test-race.jsonl"
  failures=$((failures + 1))
else
  audit_log="$log_dir/integration-test-audit.log"
  rtk proxy python3 scripts/check-test-results.py "$test_log" > "$audit_log" 2>&1
  audit_result=$?
  rtk proxy cat "$audit_log" | rtk proxy tee -a "$evidence"
  if [ "$audit_result" -ne 0 ]; then failures=$((failures + 1)); fi
fi

run_stage "govulncheck 1.10.0" rtk proxy govulncheck ./...
run_stage "deployment YAML and JSON syntax" rtk proxy ruby scripts/validate-configs.rb
run_stage "documentation structure and links" rtk proxy bash scripts/validate-docs.sh
run_stage "Redocly CLI 2.84.0 OpenAPI lint" rtk proxy npm exec --yes --package=@redocly/cli@2.84.0 -- redocly lint --config .redocly.yaml api/openapi.yaml
run_stage "strict Kubernetes overlays" rtk proxy bash scripts/validate-k8s.sh
run_stage "base Compose render" rtk proxy bash scripts/compose-stack.sh base config --quiet
run_stage "debug Compose render" rtk proxy bash scripts/compose-stack.sh debug config --quiet
run_stage "observability Compose render" rtk proxy bash scripts/compose-stack.sh observability config --quiet
run_stage "local OCI image build" rtk proxy docker build --tag golang-payments-api:local --file deploy/Dockerfile .

run_stage "Gitleaks 8.30.1 source scan" rtk proxy docker run --rm --network none \
  --mount "type=bind,src=$PWD,dst=/repo,readonly" \
  ghcr.io/gitleaks/gitleaks:v8.30.1 --config /repo/.gitleaks.toml --redact --no-banner dir /repo
run_stage "Trivy 0.76.2 local image scan" rtk proxy docker run --rm \
  --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock \
  --mount "type=bind,src=$PWD/.local/trivy-cache,dst=/root/.cache" \
  aquasec/trivy:0.76.2 image --no-progress --scanners vuln --exit-code 1 --severity HIGH,CRITICAL golang-payments-api:local

run_stage "foundation HTTP smoke" rtk proxy bash scripts/smoke-foundation.sh
run_stage "identity, rate-limit and LGPD smoke" rtk proxy bash scripts/smoke-identity.sh
run_stage "payments, webhook, history and notification smoke" rtk proxy bash scripts/smoke-payments.sh
run_stage "Newman API E2E" rtk proxy bash scripts/smoke-newman.sh
run_stage "observability local smoke" rtk proxy bash scripts/smoke-observability.sh
run_stage "production configuration smoke" rtk proxy bash scripts/smoke-production-config.sh
run_stage "four k6 scenarios" rtk proxy bash scripts/run-k6.sh

printf 'finished %s\n' "$(rtk proxy date -u +%Y-%m-%dT%H:%M:%SZ)" | rtk proxy tee -a "$evidence"
if [ "$failures" -ne 0 ]; then
  echo "ci-local: FAIL (${failures} stage(s)); evidence: .local/ci/evidence.txt"
  exit 1
fi
echo "ci-local: PASS; evidence: .local/ci/evidence.txt"
