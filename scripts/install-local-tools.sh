#!/usr/bin/env bash
# Installs the pinned Go validators into the ignored repository-local bin dir.
set -euo pipefail

cd "$(dirname "$0")/.."
rtk proxy mkdir -p .tools/bin
rtk proxy env GOBIN="$PWD/.tools/bin" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
rtk proxy env GOBIN="$PWD/.tools/bin" go install golang.org/x/vuln/cmd/govulncheck@v1.10.0
rtk proxy env GOBIN="$PWD/.tools/bin" go install github.com/yannh/kubeconform/cmd/kubeconform@v0.8.0
rtk proxy env GOBIN="$PWD/.tools/bin" go install sigs.k8s.io/kustomize/kustomize/v5@v5.8.3

export PATH="$PWD/.tools/bin:$PATH"
lint_version="$(rtk proxy golangci-lint version)"
vuln_version="$(rtk proxy govulncheck -version)"
kube_version="$(rtk proxy go version -m "$PWD/.tools/bin/kubeconform")"
kustomize_version="$(rtk proxy kustomize version --short 2>/dev/null || rtk proxy kustomize version)"
case "$lint_version" in *"2.15.0"*) ;; *) echo "unexpected golangci-lint version" >&2; exit 1 ;; esac
case "$vuln_version" in *"v1.10.0"*) ;; *) echo "unexpected govulncheck version" >&2; exit 1 ;; esac
case "$kube_version" in *"github.com/yannh/kubeconform"*"v0.8.0"*) ;; *) echo "unexpected kubeconform module version" >&2; exit 1 ;; esac
case "$kustomize_version" in *"v5.8.3"*) ;; *) echo "unexpected kustomize version" >&2; exit 1 ;; esac
echo "Local validators installed: golangci-lint 2.15.0, govulncheck 1.10.0, kubeconform 0.8.0, kustomize 5.8.3"
