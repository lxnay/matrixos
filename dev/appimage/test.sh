#!/bin/bash
# test.sh - Unit and optional live KVM smoke tests for matrixOS Builder AppImage.
set -eu

SCRIPT_DIR="$(dirname "$(realpath "${0}")")"
REPO_ROOT="$(realpath "${SCRIPT_DIR}/../..")"
APPIMAGE="${REPO_ROOT}/out/appimage/matrixOS-Builder-x86_64.AppImage"
VERIFY_APPIMAGE="false"
LIVE="false"

while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        --verify-appimage)
            VERIFY_APPIMAGE="true"
            shift
            ;;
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
            echo "Usage: ${0} [--verify-appimage] [--live] [--appimage=<path>]"
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${1}" >&2
            exit 1
            ;;
    esac
done

_verify_appimage() {
    if [[ ! -x "${APPIMAGE}" ]]; then
        echo "ERROR: AppImage not found or not executable: ${APPIMAGE}" >&2
        echo "Run ./dev/appimage/build.sh first." >&2
        exit 1
    fi
    APPIMAGE="$(realpath -- "${APPIMAGE}")"
    SHA_FILE="${APPIMAGE}.sha256"
    if [[ ! -f "${SHA_FILE}" ]]; then
        echo "ERROR: expected checksum file missing: ${SHA_FILE}" >&2
        exit 1
    fi
    echo "==> Verifying AppImage SHA-256 checksum"
    local line_count=""
    local expected_hash=""
    local expected_name=""
    local actual_hash=""
    local appimage_base=""
    line_count="$(wc -l < "${SHA_FILE}")"
    if [[ "${line_count}" -ne 1 ]]; then
        echo "ERROR: expected 1 checksum line in ${SHA_FILE}, got ${line_count}" >&2
        exit 1
    fi
    read -r expected_hash expected_name < "${SHA_FILE}"
    expected_name="${expected_name#\*}"
    appimage_base="$(basename -- "${APPIMAGE}")"
    if [[ "${expected_name}" != "${appimage_base}" ]]; then
        echo "ERROR: checksum entry filename '${expected_name}' does not match '${appimage_base}'" >&2
        exit 1
    fi
    actual_hash="$(sha256sum -- "${APPIMAGE}" | awk '{print $1}')"
    if [[ "${actual_hash}" != "${expected_hash}" ]]; then
        echo "ERROR: SHA-256 mismatch for ${appimage_base} (expected ${expected_hash}, got ${actual_hash})" >&2
        exit 1
    fi

    echo "==> Verifying embedded repo snapshot contains no ignored/secret paths"
    mkdir -p "${TMP_TEST}/extract"
    (
        cd "${TMP_TEST}/extract"
        "${APPIMAGE}" --appimage-extract usr/share/matrixos-builder/repo >/dev/null
    )
    EMBED_REPO="${TMP_TEST}/extract/squashfs-root/usr/share/matrixos-builder/repo"
    for req in ".matrixos" "conf/matrixos.conf" "build/seeders"; do
        if [[ ! -e "${EMBED_REPO}/${req}" ]]; then
            echo "ERROR: expected embedded repo path missing: ${req}" >&2
            exit 1
        fi
    done
    for forbidden in private .git .vscode out ostree locks logs dev/docker/.env vector/bin dev/appimage/screenshots; do
        if [[ -e "${EMBED_REPO}/${forbidden}" ]] || [[ -L "${EMBED_REPO}/${forbidden}" ]]; then
            echo "ERROR: forbidden path leaked into AppImage repo snapshot: ${forbidden}" >&2
            exit 1
        fi
    done
    if find "${EMBED_REPO}/conf" -mindepth 1 -maxdepth 1 -name '*.conf.d' 2>/dev/null | grep -q .; then
        echo "ERROR: local conf/*.conf.d leaked into AppImage repo snapshot" >&2
        exit 1
    fi
    if find "${EMBED_REPO}/build/seeders" -mindepth 3 -maxdepth 3 -path '*/portage/savedconfig' 2>/dev/null | grep -q .; then
        echo "ERROR: build/seeders/*/portage/savedconfig leaked into AppImage repo snapshot" >&2
        exit 1
    fi
}

echo "==> Go checks (dev/appimage/gui)"
(
    cd "${SCRIPT_DIR}/gui"
    go vet -tags "desktop,production,webkit2_41" ./...
    go test -race -count=2 ./...
)

echo "==> BATS checks (dev/appimage)"
bats "${SCRIPT_DIR}/build_test.bats" "${SCRIPT_DIR}/stage0/stage0_init_test.bats"

if [[ "${VERIFY_APPIMAGE}" == "true" ]] || [[ "${LIVE}" == "true" ]]; then
    TMP_TEST="$(mktemp -d)"
    trap 'rm -rf -- "${TMP_TEST}"' EXIT
    _verify_appimage
fi

if [[ "${LIVE}" == "true" ]]; then
    mkdir -p "${TMP_TEST}/cache" "${TMP_TEST}/out"

    echo "==> Live headless Stage 0 MicroVM check (base runtime)"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=check \
        --private-keys="" \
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
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} after unsigned local-repo Stage 0 check." >&2
        exit 1
    fi
    if grep -qE '^host_caches=.*binpkgs' "${CHECK_FILE}"; then
        echo "ERROR: host binpkgs must not be mounted without private keys:" >&2
        cat "${CHECK_FILE}" >&2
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
    if [[ -d "${REPO_ROOT}/out/seeder/binpkgs" ]]; then
        if ! grep -qE '^host_caches=.*binpkgs' "${CHECK_FILE}"; then
            echo "ERROR: expected host binpkgs to be mounted when private keys are supplied:" >&2
            cat "${CHECK_FILE}" >&2
            exit 1
        fi
    fi

    echo "==> Live headless Stage 0 list-chroots action check"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=list-chroots \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20

    echo "==> Live headless Stage 0 clean-chroots action check (CLI alias)"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=clean-chroots \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20

    echo "==> Live headless Stage 0 selective clean action check"
    touch \
        "${TMP_TEST}/out/dummy.img.xz" \
        "${TMP_TEST}/out/dummy.img.xz.sha256" \
        "${TMP_TEST}/out/keep.txt" \
        "${TMP_TEST}/out/keep.asc"
    mkdir -p "${TMP_TEST}/cache/logs"
    touch "${TMP_TEST}/cache/logs/old-test.log"
    "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=clean \
        --clean-targets=chroots,releases,ostree,images,logs,host-images,host-logs \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    for gone in "${TMP_TEST}/out/dummy.img.xz" "${TMP_TEST}/out/dummy.img.xz.sha256" "${TMP_TEST}/cache/logs/old-test.log"; do
        if [[ -e "${gone}" ]]; then
            echo "ERROR: expected selective clean to remove ${gone}" >&2
            exit 1
        fi
    done
    for kept in "${TMP_TEST}/out/keep.txt" "${TMP_TEST}/out/keep.asc"; do
        if [[ ! -f "${kept}" ]]; then
            echo "ERROR: selective clean removed unrelated file ${kept}" >&2
            exit 1
        fi
    done
    echo "OK: live AppImage Stage 0 checks passed with host-owned output."
fi
