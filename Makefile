.PHONY: setup-local up down migrate gate ci-local smoke benchmark observability-up observability-down k8s-validate install-tools

setup-local:
	bash scripts/setup-local-secrets.sh

up: setup-local
	bash scripts/compose-stack.sh base up -d --wait api

down:
	bash scripts/compose-stack.sh base down

migrate: setup-local
	bash scripts/compose-stack.sh base build --quiet migrate
	bash scripts/compose-stack.sh base run --rm migrate

gate:
	bash scripts/ci-local.sh

ci-local:
	bash scripts/ci-local.sh

smoke:
	bash scripts/smoke-foundation.sh
	bash scripts/smoke-identity.sh
	bash scripts/smoke-payments.sh
	bash scripts/smoke-newman.sh
	bash scripts/smoke-observability.sh
	bash scripts/smoke-production-config.sh

benchmark:
	bash scripts/run-k6.sh

observability-up: setup-local
	bash scripts/compose-stack.sh observability up -d --wait api prometheus grafana jaeger

observability-down:
	bash scripts/compose-stack.sh observability down

k8s-validate:
	bash scripts/validate-k8s.sh

install-tools:
	bash scripts/install-local-tools.sh
