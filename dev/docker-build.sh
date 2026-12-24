#!/bin/bash
# docker-build.sh - Run dev/build.sh inside the rootless Docker build container.
set -eu

if [ -z "${MATRIXOS_DEV_DIR:-}" ]; then
    MATRIXOS_DEV_DIR="$(realpath "$(dirname "${0}")/../")"
fi
COMPOSE_FILE="${MATRIXOS_DEV_DIR}/dev/docker/compose.yml"

if ! command -v docker >/dev/null 2>&1; then
    echo "ERROR: docker is not installed or not in PATH." >&2
    exit 1
fi

exec docker compose -f "${COMPOSE_FILE}" run --rm matrixos-builder ./dev/build.sh "${@}"
