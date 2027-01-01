#!/bin/bash
# test.sh - Run all tests in the matrixOS repository.
set -eu

REPO_ROOT="$(cd "$(dirname "${0}")/.." && pwd)"
BATS="${BATS:-bats}"
APPIMAGE="${REPO_ROOT}/out/appimage/matrixOS-Builder-x86_64.AppImage"
LIVE_MODE="auto" # auto | require | off

while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        --live)
            LIVE_MODE="require"
            shift
            ;;
        --no-live)
            LIVE_MODE="off"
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
            echo "Usage: ${0} [--live | --no-live] [--appimage=<path>]"
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${1}" >&2
            exit 1
            ;;
    esac
done

if [[ "${LIVE_MODE}" == "require" ]] && [[ ! -x "${APPIMAGE}" ]]; then
    echo "ERROR: AppImage not found or not executable: ${APPIMAGE} (run ./dev/appimage/build.sh first)" >&2
    exit 1
fi

failed=0

# --- Go tests (vector/, dev/docker/, dev/appimage/stage0/, and dev/appimage/gui/) ---
echo "=== Go tests ==="
if command -v go &>/dev/null; then
    (cd "${REPO_ROOT}/vector" && go test ./...)
    (cd "${REPO_ROOT}" && go test ./dev/docker/... ./dev/appimage/stage0/...)
    (cd "${REPO_ROOT}/dev/appimage/gui" && go test ./...)
    echo

    if [[ "$(id -u)" -ne 0 ]]; then
        echo "=== Go userns integration tests (unshare -Urm) ==="
        if command -v unshare &>/dev/null && unshare -Urm true 2>/dev/null; then
            (cd "${REPO_ROOT}/vector" && unshare -Urm go test ./lib/filesystems -run '^Test(RemountReadWriteIntegration|Move_(File|Dir)CrossDeviceReal)$')
            (cd "${REPO_ROOT}/vector" && unshare -Urm go test ./lib/ostree -run '^Test(DeployIntegration|PatchGpgHomeDir)$')
        else
            echo "SKIP: unshare -Urm unavailable; skipping uid=0/mount integration tests"
        fi
        echo
    fi
else
    echo "SKIP: go not found in PATH"
    echo
fi

# --- Bats tests (shell libraries) ---
echo "=== Bats tests ==="
if command -v "${BATS}" &>/dev/null; then
    bats_files=()
    while IFS= read -r -d '' f; do
        bats_files+=("${f}")
    done < <(find "${REPO_ROOT}/build" "${REPO_ROOT}/vector" "${REPO_ROOT}/dev" \
        -name '*_test.bats' -print0 2>/dev/null | sort -z)

    if [[ ${#bats_files[@]} -eq 0 ]]; then
        echo "No .bats test files found."
    else
        "${BATS}" "${bats_files[@]}"
    fi
    echo
else
    echo "SKIP: ${BATS} not found in PATH (set BATS env var to override)"
    echo
fi

# --- AppImage live integration tests (Stage 0 MicroVM + fake chroot build) ---
echo "=== AppImage live integration tests ==="
if [[ "${LIVE_MODE}" == "off" ]]; then
    echo "SKIP: AppImage live tests disabled via --no-live"
elif [[ -x "${APPIMAGE}" ]]; then
    "${REPO_ROOT}/dev/appimage/test.sh" --live --skip-unit --appimage="${APPIMAGE}"
else
    echo "SKIP: AppImage not built at ${APPIMAGE} (run ./dev/appimage/build.sh first, or pass --live to require it)"
fi
echo

exit "${failed}"
