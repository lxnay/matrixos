#!/bin/bash
# build-rootfs.sh - Build vmlinuz, initrd.img, and rootfs.squashfs for skill-eval.
set -eu

SCRIPT_DIR="$(cd "$(dirname "${0}")" && pwd)"
OUT_DIR="${1:-${SCRIPT_DIR}/../out/vm}"
EXTRA_NPM_PACKAGES="${EXTRA_NPM_PACKAGES:-}"

if [[ "${OUT_DIR}" == *,* ]]; then
    echo "ERROR: output directory cannot contain commas: ${OUT_DIR}" >&2
    exit 1
fi

mkdir -p -- "${OUT_DIR}"
docker buildx build \
    --target export \
    --output "type=local,dest=${OUT_DIR}" \
    --build-arg "EXTRA_NPM_PACKAGES=${EXTRA_NPM_PACKAGES}" \
    -f "${SCRIPT_DIR}/Dockerfile" \
    "${SCRIPT_DIR}"

echo "Built skill-eval microVM assets in ${OUT_DIR}:"
ls -lh "${OUT_DIR}/vmlinuz" "${OUT_DIR}/initrd.img" "${OUT_DIR}/rootfs.squashfs"
