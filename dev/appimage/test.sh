#!/bin/bash
# test.sh - Unit and optional live KVM smoke tests for matrixOS Builder AppImage.
set -eu

SCRIPT_DIR="$(dirname "$(realpath "${0}")")"
REPO_ROOT="$(realpath "${SCRIPT_DIR}/../..")"
APPIMAGE="${REPO_ROOT}/out/appimage/matrixOS-Builder-x86_64.AppImage"
LIVE="false"

while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        --live)
            LIVE="true"
            shift
            ;;
        --appimage)
            if [[ "${#}" -lt 2 ]]; then
                echo "ERROR: --appimage requires a path." >&2
                exit 1
            fi
            APPIMAGE="${2}"
            shift 2
            ;;
        --appimage=*)
            APPIMAGE="${1#--appimage=}"
            shift
            ;;
        -h|--help)
            echo "Usage: ${0} [--live] [--appimage=<path>]"
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${1}" >&2
            exit 1
            ;;
    esac
done

echo "==> Go checks (dev/appimage/gui)"
(
    cd "${SCRIPT_DIR}/gui"
    go vet -tags "desktop,production,webkit2_41" ./...
    go test -race -count=2 ./...
)

echo "==> BATS checks (dev/appimage)"
bats "${SCRIPT_DIR}/build_test.bats" "${SCRIPT_DIR}/stage0/stage0_init_test.bats"

if [[ "${LIVE}" == "true" ]]; then
    if [[ ! -x "${APPIMAGE}" ]]; then
        echo "ERROR: AppImage not found or not executable: ${APPIMAGE}" >&2
        echo "Run ./dev/appimage/build.sh first." >&2
        exit 1
    fi
    TMP_TEST="$(mktemp -d)"
    trap 'rm -rf -- "${TMP_TEST}"' EXIT
    mkdir -p "${TMP_TEST}/cache" "${TMP_TEST}/out"

    echo "==> Live headless Stage 0 MicroVM check (base runtime)"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=check \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20

    CHECK_FILE="${TMP_TEST}/out/stage0-check-ok.txt"
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} to be created by Stage 0 check." >&2
        exit 1
    fi
    echo "==> Stage 0 base check output:"
    cat "${CHECK_FILE}"
    MY_UID="$(id -u)"
    FILE_UID="$(stat -c %u "${CHECK_FILE}")"
    if [[ "${FILE_UID}" != "${MY_UID}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} owner uid ${MY_UID}, got ${FILE_UID}" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 MicroVM check (unsigned local repo -> vector dev check)"
    rm -f -- "${CHECK_FILE}"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=check \
        --local-repo="${REPO_ROOT}" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} after unsigned local-repo Stage 0 check." >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 MicroVM check (with local repo + dummy private -> vector dev check)"
    rm -f -- "${CHECK_FILE}"
    mkdir -p "${TMP_TEST}/dummy-private"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=check \
        --local-repo="${REPO_ROOT}" \
        --private-keys="${TMP_TEST}/dummy-private" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} after local-repo Stage 0 check." >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 clean-chroots action check"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=clean-chroots \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    echo "OK: live AppImage Stage 0 checks passed with host-owned output."
fi
