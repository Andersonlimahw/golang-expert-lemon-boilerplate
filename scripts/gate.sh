#!/usr/bin/env bash
# Local quality gate. GitHub Actions stay disabled; this script is the
# required evidence before commit, PR, and merge. Integration tests use
# Testcontainers and need a running Docker daemon; they never skip silently.
set -uo pipefail
cd "$(dirname "$0")/.."
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
status=0

run() {
  label="$1"
  shift
  echo "== $label =="
  "$@"
  rc=$?
  if [ "$rc" -ne 0 ]; then
    status=1
  fi
  echo "exit($rc)"
}

run "shell syntax" bash -c 'for f in scripts/*.sh; do bash -n "$f" || exit 1; done'
run "gofmt" bash -c 'unformatted=$(gofmt -l cmd internal); if [ -n "$unformatted" ]; then echo "$unformatted"; exit 1; fi'
run "go mod verify" go mod verify
run "go build" go build ./...
run "go vet" go vet ./...
run "go test -race" go test -race -count=1 ./...
run "compose render" "${COMPOSE[@]}" -f deploy/compose.yaml -f deploy/compose.debug.yaml config --quiet

exit $status
