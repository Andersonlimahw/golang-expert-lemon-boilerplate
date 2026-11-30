#!/usr/bin/env bash
# Keep the existing repository entry point while making its gate strict.
set -euo pipefail
cd "$(dirname "$0")/.."
exec rtk proxy bash scripts/ci-local.sh "$@"
