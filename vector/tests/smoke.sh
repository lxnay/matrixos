#!/bin/bash
set -eu

if [[ $# -lt 1 ]]; then
    echo "Usage: ${0} <image-path> [vm-args...]" >&2
    exit 1
fi

IMAGE_PATH="$(realpath -- "${1}")"
shift

cd "$(realpath -- "$(dirname -- "${0}")")"
cd ..
./vector dev vm -image "${IMAGE_PATH}" --audio=false --graphical=false --snapshot "${@}"
