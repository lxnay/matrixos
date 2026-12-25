#!/bin/bash
# build.sh - Build matrixOS-Builder-x86_64.AppImage via Docker multi-stage build.
set -eu

SCRIPT_DIR="$(dirname "$(realpath "${0}")")"
REPO_ROOT="$(realpath "${SCRIPT_DIR}/../..")"
OUT_DIR="${REPO_ROOT}/out/appimage"

while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        --output-dir)
            if [[ "${#}" -lt 2 ]]; then
                echo "ERROR: --output-dir requires a path." >&2
                exit 1
            fi
            OUT_DIR="${2}"
            shift 2
            ;;
        --output-dir=*)
            OUT_DIR="${1#--output-dir=}"
            shift
            ;;
        -h|--help)
            echo "Usage: ${0} [--output-dir <dir>]"
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${1}" >&2
            exit 1
            ;;
    esac
done

if [[ -z "${OUT_DIR}" ]]; then
    echo "ERROR: --output-dir cannot be empty." >&2
    exit 1
fi
if [[ "${OUT_DIR}" == *,* ]]; then
    echo "ERROR: --output-dir cannot contain commas: ${OUT_DIR}" >&2
    exit 1
fi
if ! command -v docker >/dev/null 2>&1; then
    echo "ERROR: docker is not installed or not in PATH." >&2
    exit 1
fi

DOCKERIGNORE="${SCRIPT_DIR}/Dockerfile.dockerignore"
if [[ ! -f "${DOCKERIGNORE}" ]] || [[ -L "${DOCKERIGNORE}" ]] || [[ ! -s "${DOCKERIGNORE}" ]] \
    || ! grep -Eq '^[[:space:]]*/?private/?[[:space:]]*$' "${DOCKERIGNORE}" \
    || grep -Eq '^[[:space:]]*!' "${DOCKERIGNORE}"; then
    echo "ERROR: ${DOCKERIGNORE} is missing, a symlink, contains negations, or does not exclude private/." >&2
    exit 1
fi

mkdir -p -- "${OUT_DIR}"
DOCKER_BUILDKIT=1 docker build \
    --target export \
    --output "type=local,dest=${OUT_DIR}" \
    -f "${SCRIPT_DIR}/Dockerfile" \
    "${REPO_ROOT}"

echo "Built AppImage in ${OUT_DIR}:"
ls -lh -- "${OUT_DIR}/matrixOS-Builder-x86_64.AppImage" "${OUT_DIR}/matrixOS-Builder-x86_64.AppImage.sha256"
