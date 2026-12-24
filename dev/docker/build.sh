#!/bin/bash
# build.sh - Run dev/build.sh inside the rootless Docker build container.
set -eu

if ! command -v docker >/dev/null 2>&1; then
    echo "ERROR: docker is not installed or not in PATH." >&2
    exit 1
fi

COMPOSE_FILE="$(dirname "$(realpath "${0}")")/compose.yml"
exec docker compose -f "${COMPOSE_FILE}" run --rm matrixos-builder ./dev/build.sh "${@}"
