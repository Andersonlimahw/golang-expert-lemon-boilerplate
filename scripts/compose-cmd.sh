#!/usr/bin/env bash
# Sourced helper: sets COMPOSE to the available Compose v2 command, preferring
# the Docker CLI plugin and falling back to the standalone binary.
if docker compose version >/dev/null 2>&1; then
  COMPOSE=(docker compose)
elif command -v docker-compose >/dev/null 2>&1; then
  COMPOSE=(docker-compose)
else
  echo "Docker Compose v2 is required (docker compose or docker-compose)" >&2
  return 1 2>/dev/null || exit 1
fi
