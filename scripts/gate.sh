#!/usr/bin/env bash
# Local quality gate. GitHub Actions stay disabled; this script is the
# required evidence before commit, PR, and merge.
set -uo pipefail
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

run "gofmt" bash -c 'unformatted=$(gofmt -l cmd internal); if [ -n "$unformatted" ]; then echo "$unformatted"; exit 1; fi'
run "go build" go build ./...
run "go vet" go vet ./...
run "go test" go test ./...

exit $status
