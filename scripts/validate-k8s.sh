#!/usr/bin/env bash
# Builds and strictly validates both deployment overlays against Kubernetes 1.35.
set -euo pipefail

cd "$(dirname "$0")/.."
export PATH="$PWD/.tools/bin:$PATH"
for tool in kustomize kubeconform; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "missing $tool; run bash scripts/install-local-tools.sh" >&2
    exit 1
  fi
done
rtk proxy mkdir -p .local/k8s-work
work="$(rtk proxy mktemp -d .local/k8s-work/render.XXXXXX)"
cleanup() { rtk proxy rm -rf "$work"; }
trap cleanup EXIT

for overlay in staging production; do
  echo "== Kustomize $overlay =="
  rtk proxy kustomize build "deploy/k8s/overlays/$overlay" > "$work/$overlay.yaml"
  rtk proxy kubeconform -strict -summary -kubernetes-version 1.35.0 "$work/$overlay.yaml"
done
