#!/usr/bin/env bash
# Runs a supported Compose profile using whichever v2 command is installed.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: $0 <base|debug|observability|production|production-observability> <compose args...>" >&2
  exit 2
fi
profile="$1"
shift
root="$(rtk proxy git rev-parse --show-toplevel)"
cd "$root"
# shellcheck source=scripts/compose-cmd.sh
. scripts/compose-cmd.sh
files=(-f deploy/compose.yaml)
case "$profile" in
  base) ;;
  debug) files+=(-f deploy/compose.debug.yaml) ;;
  observability) files+=(-f deploy/compose.observability.yaml) ;;
  production) files+=(-f deploy/compose.production.yaml) ;;
  production-observability) files+=(-f deploy/compose.production.yaml -f deploy/compose.observability.yaml) ;;
  *) echo "unknown Compose profile: $profile" >&2; exit 2 ;;
esac
exec "${COMPOSE[@]}" -p "${PAYMENTS_COMPOSE_PROJECT:-golang-payments}" "${files[@]}" "$@"
