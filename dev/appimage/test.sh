#!/bin/bash
# test.sh - Unit and optional live KVM smoke tests for matrixOS Builder AppImage.
set -eu

SCRIPT_DIR="$(dirname "$(realpath "${0}")")"
REPO_ROOT="$(realpath "${SCRIPT_DIR}/../..")"
APPIMAGE="${REPO_ROOT}/out/appimage/matrixOS-Builder-x86_64.AppImage"
# Keep ephemeral path short so Unix domain sockets (sun_path <= 107 bytes,
# e.g. ${TMP_TEST}/cache/run/stage0-shell.sock and XDG_RUNTIME_DIR) fit comfortably.
TEST_TMP_BASE="${REPO_ROOT}/out/t"
TMP_TEST=""
APPDIR_EXTRACTED=""
APPRUN=""
VERIFY_APPIMAGE="false"
LIVE="false"
UI_TEST="false"
SKIP_UNIT="false"

_cleanup_tmp_test() {
    if [[ -n "${TMP_TEST}" ]]; then
        if ! rm -rf -- "${TMP_TEST}"; then
            echo "WARNING: failed to remove ephemeral test dir: ${TMP_TEST}" >&2
        fi
        rmdir -- "${TEST_TMP_BASE}" 2>/dev/null || true
    fi
}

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
        --ui)
            UI_TEST="true"
            shift
            ;;
        --skip-unit)
            SKIP_UNIT="true"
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
            echo "Usage: ${0} [--verify-appimage] [--live] [--ui] [--skip-unit] [--appimage=<path>]"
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
    mkdir -p -- "${TMP_TEST}/extract"
    local -a extract_args=("usr/share/matrixos-builder/repo")
    if [[ "${LIVE}" == "true" ]] || [[ "${UI_TEST}" == "true" ]]; then
        extract_args=()
    fi
    (
        cd "${TMP_TEST}/extract"
        "${APPIMAGE}" --appimage-extract "${extract_args[@]}" >/dev/null
    )
    if [[ "${LIVE}" == "true" ]] || [[ "${UI_TEST}" == "true" ]]; then
        APPDIR_EXTRACTED="${TMP_TEST}/extract/squashfs-root"
        APPRUN="${APPDIR_EXTRACTED}/AppRun"
        if [[ ! -x "${APPRUN}" ]]; then
            echo "ERROR: extracted AppRun not found or not executable: ${APPRUN}" >&2
            exit 1
        fi
    fi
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

_setup_fake_seeder_repo() {
    local fake_repo="${1}"
    local fake_priv="${2}"
    mkdir -p "${fake_repo}" "${fake_priv}"

    # Snapshot tracked working-tree files so local uncommitted changes are tested
    # without copying any .gitignore'd host state or secrets.
    git -C "${REPO_ROOT}" ls-files -z \
        | tar --null -C "${REPO_ROOT}" -T - -cf - \
        | tar -C "${fake_repo}" -xf -

    local seeder_dir="${fake_repo}/build/seeders/99-stage0test"
    local skip_dir="${fake_repo}/build/seeders/98-shouldskip"
    mkdir -p "${seeder_dir}" "${skip_dir}" \
        "${fake_repo}/out/seeder/binpkgs" \
        "${fake_repo}/out/seeder/distfiles" \
        "${fake_repo}/out/seeder/downloads"
    printf 'binpkg-sentinel-ok\n' > "${fake_repo}/out/seeder/binpkgs/.stage0-binpkg-sentinel"
    printf 'distfiles-sentinel-ok\n' > "${fake_repo}/out/seeder/distfiles/.stage0-distfiles-sentinel"

    cat > "${skip_dir}/params.sh" <<'EOF'
#!/bin/bash
set -eu
source "${MATRIXOS_DEV_DIR}"/build/seeders/common/params_lib.sh
SEEDER_DEPENDS=""
SEEDER_CHROOT_NAME="shouldskip-$(params_lib.get_chroot_date)"
SEEDER_CHROOTS_DIR="${MATRIXOS_DEV_DIR%/}/out/seeder/chroots"
PREFERRED_SEEDER_CHROOT_DIR="${SEEDER_CHROOTS_DIR%/}/${SEEDER_CHROOT_NAME}"
shouldskip_params.find_latest_chroot_dir() { echo ""; }
shouldskip_params.find_all_chroot_dirs() { echo ""; }
shouldskip_params.find_partial_chroot_dirs() { echo ""; }
EOF
    for phase in prepper.sh chroot.sh poster.sh; do
        cat > "${skip_dir}/${phase}" <<EOF
#!/bin/sh
echo "ERROR: 98-shouldskip/${phase} must never execute when --only-seeders=99-stage0test is set" >&2
exit 1
EOF
    done
    chmod 0755 "${skip_dir}/params.sh" "${skip_dir}/prepper.sh" "${skip_dir}/chroot.sh" "${skip_dir}/poster.sh"

    cat > "${seeder_dir}/params.sh" <<'EOF'
#!/bin/bash
set -eu
source "${MATRIXOS_DEV_DIR}"/build/seeders/common/params_lib.sh

SEEDER_DEPENDS=""
SEEDER_CHROOT_NAME="stage0test-$(params_lib.get_chroot_date)"
SEEDER_CHROOTS_DIR="${MATRIXOS_DEV_DIR%/}/out/seeder/chroots"
PREFERRED_SEEDER_CHROOT_DIR="${SEEDER_CHROOTS_DIR%/}/${SEEDER_CHROOT_NAME}"

stage0test_params.find_latest_chroot_dir() {
    local seeder_name="${1}"
    (
        source "${MATRIXOS_DEV_DIR}"/build/seeders/00-bedrock/params.sh
        bedrock_params.find_latest_chroot_dir_for_derived_seeder "${seeder_name}" "stage0test"
    )
}

stage0test_params.find_all_chroot_dirs() {
    local seeder_name="${1}"
    (
        source "${MATRIXOS_DEV_DIR}"/build/seeders/00-bedrock/params.sh
        bedrock_params._find_select_chroot_dirs_for_derived_seeder "${seeder_name}" "stage0test" "1"
    )
}

stage0test_params.find_partial_chroot_dirs() {
    local seeder_name="${1}"
    (
        source "${MATRIXOS_DEV_DIR}"/build/seeders/00-bedrock/params.sh
        bedrock_params._find_select_chroot_dirs_for_derived_seeder "${seeder_name}" "stage0test" "1" "1"
    )
}
EOF

    cat > "${seeder_dir}/prepper.sh" <<'EOF'
#!/bin/bash
set -eu
source "${MATRIXOS_DEV_DIR}"/build/seeders/lib/preppers_lib.sh

preppers_lib.sanity_check_chroot_dir "${CHROOT_DIR}" "${CHROOT_RESUME}" "99-stage0test"

if preppers_lib.is_prep_phase_done "${CHROOT_DIR}" "fake_rootfs"; then
    exit 0
fi

busybox_bin="$(command -v busybox)"
if [[ -z "${busybox_bin}" ]] || [[ ! -x "${busybox_bin}" ]]; then
    echo "ERROR: busybox binary not found in Stage 0" >&2
    exit 1
fi
mkdir -p \
    "${CHROOT_DIR}/bin" \
    "${CHROOT_DIR}/etc" \
    "${CHROOT_DIR}/dev" \
    "${CHROOT_DIR}/proc" \
    "${CHROOT_DIR}/sys" \
    "${CHROOT_DIR}/run/lock" \
    "${CHROOT_DIR}/tmp" \
    "${CHROOT_DIR}/var/cache/binpkgs" \
    "${CHROOT_DIR}/var/cache/distfiles"
cp -f -- "${busybox_bin}" "${CHROOT_DIR}/bin/busybox"
chmod 0755 "${CHROOT_DIR}/bin/busybox"
for applet in sh ls mkdir touch cat echo true test env dirname basename stat grep; do
    ln -sf busybox "${CHROOT_DIR}/bin/${applet}"
done
preppers_lib.touch_done_prep_phase "${CHROOT_DIR}" "fake_rootfs"
EOF

    cat > "${seeder_dir}/chroot.sh" <<'EOF'
#!/bin/sh
set -eu
test -L /dev/fd
test -d /dev/fd
test -c /dev/null
test -d /var/cache/binpkgs
test -d /var/cache/distfiles
grep -qx 'binpkg-sentinel-ok' /var/cache/binpkgs/.stage0-binpkg-sentinel
grep -qx 'distfiles-sentinel-ok' /var/cache/distfiles/.stage0-distfiles-sentinel
test -d "${DEFAULT_PRIVATE_GIT_REPO_PATH:-/etc/matrixos-private}"
echo "stage0-fake-chroot-ok" > /etc/stage0-fake-chroot-ok
EOF

    cat > "${seeder_dir}/poster.sh" <<'EOF'
#!/bin/sh
set -eu
test -f /etc/stage0-fake-chroot-ok
echo "stage0-fake-poster-ok" > /etc/stage0-fake-poster-ok
EOF

    chmod 0755 "${seeder_dir}/params.sh" "${seeder_dir}/prepper.sh" "${seeder_dir}/chroot.sh" "${seeder_dir}/poster.sh"
    git -C "${fake_repo}" init -q
    git -C "${fake_repo}" add -A
    git -C "${fake_repo}" -c user.name=stage0test -c user.email=stage0test@local commit -q -m "fake seeder repo"

    git -C "${fake_priv}" init -q
    touch "${fake_priv}/.built"
    git -C "${fake_priv}" add .built
    git -C "${fake_priv}" -c user.name=stage0test -c user.email=stage0test@local commit -q -m "dummy private repo"
}

_assert_chroots_json_contains() {
    local json_file="${1}"
    local needle="${2}"
    if [[ ! -f "${json_file}" ]]; then
        echo "ERROR: expected ${json_file} to exist." >&2
        exit 1
    fi
    if ! grep -qF "${needle}" "${json_file}"; then
        echo "ERROR: expected ${json_file} to contain '${needle}', got:" >&2
        cat "${json_file}" >&2
        exit 1
    fi
}

_write_ui_smoke_script() {
    local dst="${1}"
    cat > "${dst}" <<'EOF'
#!/bin/bash
set -eu
APPRUN_PATH="${1}"
WORK_BASE="${2:-${TMPDIR:-/tmp}}"
mkdir -p -- "${WORK_BASE}"
WORK_DIR=""
trap 'if [[ -n "${WORK_DIR}" ]]; then rm -rf -- "${WORK_DIR}"; fi' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP
WORK_DIR="$(mktemp -d "${WORK_BASE}/ui.XXXXXX")"
ERR_LOG="${WORK_DIR}/gui.err"

mkdir -p "${WORK_DIR}/home" "${WORK_DIR}/config" "${WORK_DIR}/cache" "${WORK_DIR}/data" "${WORK_DIR}/run"
chmod 0700 "${WORK_DIR}/run"

HOME="${WORK_DIR}/home" \
    XDG_CONFIG_HOME="${WORK_DIR}/config" \
    XDG_CACHE_HOME="${WORK_DIR}/cache" \
    XDG_DATA_HOME="${WORK_DIR}/data" \
    XDG_RUNTIME_DIR="${WORK_DIR}/run" \
    WEBKIT_DISABLE_DMABUF_RENDERER=1 \
    xvfb-run -a -s "-screen 0 1280x960x24" \
    dbus-run-session -- bash -c '
        set -eu
        app_run="$1"
        err_log="$2"
        unset JSC_SIGNAL_FOR_GC
        "${app_run}" 2>"${err_log}" &
        pid=$!
        cleanup() {
            kill "${pid}" 2>/dev/null || true
            for _ in $(seq 1 20); do
                if ! kill -0 "${pid}" 2>/dev/null; then
                    break
                fi
                sleep 0.25
            done
            kill -9 "${pid}" 2>/dev/null || true
            wait "${pid}" 2>/dev/null || true
        }
        trap cleanup EXIT

        win=""
        for _ in $(seq 1 60); do
            if ! kill -0 "${pid}" 2>/dev/null; then
                echo "ERROR: matrixOS Builder GUI exited prematurely." >&2
                cat "${err_log}" >&2 || true
                exit 1
            fi
            win="$(xdotool search --name "matrixOS Builder" 2>/dev/null | head -n 1 || true)"
            if [[ -n "${win}" ]]; then
                break
            fi
            sleep 0.25
        done
        if [[ -z "${win}" ]]; then
            echo "ERROR: timed out waiting for matrixOS Builder window." >&2
            cat "${err_log}" >&2 || true
            exit 1
        fi
        xdotool windowmove "${win}" 0 0 windowsize "${win}" 1280 960
        sleep 1.2
        # Navigate every tab and open the Bootable Target GTK3 select menu.
        xdotool mousemove --window "${win}" 740 88 click 1
        sleep 0.5
        xdotool mousemove --window "${win}" 680 275 click 1
        sleep 0.4
        xdotool key --window "${win}" Escape
        sleep 0.2
        xdotool mousemove --window "${win}" 950 88 click 1
        sleep 0.4
        xdotool mousemove --window "${win}" 1160 88 click 1
        sleep 0.4
        xdotool mousemove --window "${win}" 530 88 click 1
        sleep 0.3
        if ! kill -0 "${pid}" 2>/dev/null; then
            echo "ERROR: matrixOS Builder GUI died during tab navigation." >&2
            cat "${err_log}" >&2 || true
            exit 1
        fi
    ' _ "${APPRUN_PATH}" "${ERR_LOG}"

bad_re='(Gtk-WARNING.*(Failed to set text from markup|error parsing markup)|Gtk-CRITICAL|GLib-CRITICAL|GLib-GObject-CRITICAL|Gdk-CRITICAL|WebKit.*CRITICAL|Overriding existing handler for signal|invalid option: JSC_SIGNAL_FOR_GC|panic:|fatal error:|SIGSEGV|SIGABRT)'
if grep -qE "${bad_re}" "${ERR_LOG}"; then
    echo "ERROR: forbidden GUI runtime warning/error detected:" >&2
    grep -nE "${bad_re}" "${ERR_LOG}" >&2
    exit 1
fi
echo "OK: UI loading integration test passed (zero GTK markup/critical or JSC signal warnings)."
EOF
    chmod 0755 "${dst}"
}

_test_ui_load() {
    local smoke_script="${TMP_TEST}/ui-smoke.sh"
    _write_ui_smoke_script "${smoke_script}"

    if command -v xvfb-run >/dev/null 2>&1 \
        && command -v xdotool >/dev/null 2>&1 \
        && command -v dbus-run-session >/dev/null 2>&1; then
        echo "==> UI loading integration test (native Xvfb)"
        bash "${smoke_script}" "${APPRUN}" "${TMP_TEST}"
        return 0
    fi

    if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
        local ui_img="matrixos-appimage-ui-test:trixie"
        if ! docker image inspect "${ui_img}" >/dev/null 2>&1; then
            echo "==> Building cached UI test helper image (${ui_img})"
            docker build -t "${ui_img}" - <<'EOF'
FROM debian:trixie-slim
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        xvfb xauth xdotool dbus-x11 \
        libgtk-3-0 libwebkit2gtk-4.1-0 fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/*
EOF
        fi
        echo "==> UI loading integration test (Docker Xvfb)"
        docker run --rm \
            -v "${APPDIR_EXTRACTED}:/appdir:ro" \
            -v "${smoke_script}:/ui-smoke.sh:ro" \
            "${ui_img}" bash /ui-smoke.sh /appdir/AppRun
        return 0
    fi

    if [[ "${UI_TEST}" == "true" ]]; then
        echo "ERROR: UI test requires xvfb-run+xdotool+dbus-run-session or a reachable Docker daemon." >&2
        exit 1
    fi
    echo "SKIP: UI loading integration test (neither Xvfb+xdotool+dbus-run-session nor Docker available)."
}

if [[ "${SKIP_UNIT}" != "true" ]]; then
    echo "==> Go checks (dev/appimage/gui)"
    (
        cd "${SCRIPT_DIR}/gui"
        go vet -tags "desktop,production,webkit2_41" ./...
        go test -race -count=2 ./...
    )

    echo "==> Go checks (dev/appimage/stage0)"
    (
        cd "${REPO_ROOT}"
        go test -race -count=1 ./dev/appimage/stage0/...
    )

    echo "==> BATS checks (dev/appimage)"
    bats "${SCRIPT_DIR}/build_test.bats" "${SCRIPT_DIR}/stage0/stage0_init_test.bats"
fi

if [[ "${VERIFY_APPIMAGE}" == "true" ]] || [[ "${LIVE}" == "true" ]] || [[ "${UI_TEST}" == "true" ]]; then
    trap _cleanup_tmp_test EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    trap 'exit 129' HUP
    mkdir -p -- "${TEST_TMP_BASE}"
    TMP_TEST="$(mktemp -d "${TEST_TMP_BASE}/XXXXXX")"
    # Isolate TMP_TEST from the parent repo's .matrixos marker:
    # findCacheRepoRoot() walks up via config.FindMarkerDir and requires a
    # regular .matrixos file, so a directory here stops the walk and keeps
    # --cache="${TMP_TEST}/cache" standalone instead of auto-mounting the
    # host checkout's out/seeder/{distfiles,downloads}. Fake repos created
    # under ${TMP_TEST}/fake-repo* have their own regular .matrixos file.
    mkdir -p -- "${TMP_TEST}/tmp" "${TMP_TEST}/.matrixos"
    export TMPDIR="${TMP_TEST}/tmp"
    _verify_appimage
fi

if [[ "${UI_TEST}" == "true" ]] || [[ "${LIVE}" == "true" ]]; then
    _test_ui_load
fi

if [[ "${LIVE}" == "true" ]]; then
    mkdir -p "${TMP_TEST}/cache" "${TMP_TEST}/out"

    echo "==> Live headless Stage 0 MicroVM check (base runtime)"
    mkdir -p -- "${TMP_TEST}/runtime-tmp"
    TMPDIR="${TMP_TEST}/runtime-tmp" "${APPIMAGE}" --appimage-extract-and-run --headless \
        --action=check \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    rm -rf -- "${TMP_TEST}/runtime-tmp"

    CHECK_FILE="${TMP_TEST}/out/stage0-check-ok.txt"
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} to be created by Stage 0 check." >&2
        exit 1
    fi
    echo "==> Stage 0 base check output:"
    cat "${CHECK_FILE}"
    if ! grep -qx 'host_caches=none' "${CHECK_FILE}"; then
        echo "ERROR: expected base Stage 0 check to keep host_caches=none (isolated from parent repo):" >&2
        cat "${CHECK_FILE}" >&2
        exit 1
    fi
    MY_UID="$(id -u)"
    FILE_UID="$(stat -c %u "${CHECK_FILE}")"
    if [[ "${FILE_UID}" != "${MY_UID}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} owner uid ${MY_UID}, got ${FILE_UID}" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 MicroVM check (unsigned local repo -> vector dev check)"
    rm -f -- "${CHECK_FILE}"
    "${APPRUN}" --headless \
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
    "${APPRUN}" --headless \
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

    echo "==> Live headless Stage 0 initialization & fake chroot build integration test"
    FAKE_REPO="${TMP_TEST}/fake-repo"
    FAKE_PRIV="${TMP_TEST}/fake-private"
    FAKE_CFG="${TMP_TEST}/fake-build.ini"
    CHROOTS_JSON="${TMP_TEST}/cache/chroots.json"
    _setup_fake_seeder_repo "${FAKE_REPO}" "${FAKE_PRIV}"
    cat > "${FAKE_CFG}" <<'EOF'
[AppImage]
Subcommand=seeds
Flavors=99-stage0test
EOF
    rm -f -- "${CHROOTS_JSON}"
    "${APPRUN}" --headless \
        --action=build \
        --config="${FAKE_CFG}" \
        --local-repo="${FAKE_REPO}" \
        --private-keys="${FAKE_PRIV}" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${CHROOTS_JSON}" '"name":"stage0test-'
    _assert_chroots_json_contains "${CHROOTS_JSON}" '"status":"done"'

    echo "==> Live headless Stage 0 check auto-shares checkout seeder caches without --local-repo"
    # Snapshot FAKE_REPO before AUTO_CACHE creates a 20 GiB sparse workspace.img inside it.
    FAKE_REPO_MAIN="${TMP_TEST}/fake-repo-main"
    cp -a -- "${FAKE_REPO}" "${FAKE_REPO_MAIN}"
    rm -f -- "${CHECK_FILE}"
    AUTO_CACHE="${FAKE_REPO}/out/appimage/cache"
    mkdir -p "${AUTO_CACHE}"
    rm -f -- "${AUTO_CACHE}/logs"/check-*.log
    "${APPRUN}" --headless \
        --action=check \
        --local-repo="" \
        --private-keys="${FAKE_PRIV}" \
        --cache="${AUTO_CACHE}" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    if [[ ! -f "${CHECK_FILE}" ]]; then
        echo "ERROR: expected ${CHECK_FILE} after auto-shared checkout cache check." >&2
        exit 1
    fi
    if ! grep -qx 'host_caches=binpkgs,distfiles,downloads' "${CHECK_FILE}"; then
        echo "ERROR: expected auto-shared host_caches=binpkgs,distfiles,downloads:" >&2
        cat "${CHECK_FILE}" >&2
        exit 1
    fi
    AUTO_LOG="$(find "${AUTO_CACHE}/logs" -maxdepth 1 -type f -name 'check-*.log' -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -n 1 | cut -d' ' -f2-)"
    if [[ -z "${AUTO_LOG}" ]] || ! grep -qxF "[host] Host seeder caches: binpkgs=${FAKE_REPO}/out/seeder/binpkgs, distfiles=${FAKE_REPO}/out/seeder/distfiles, downloads=${FAKE_REPO}/out/seeder/downloads" "${AUTO_LOG}"; then
        echo "ERROR: expected host log to report checkout seeder caches under ${FAKE_REPO}/out/seeder" >&2
        [[ -n "${AUTO_LOG}" ]] && cat "${AUTO_LOG}" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 Subcommand=all against main-style dev/build.sh (no shift) skips 98-shouldskip"
    cat > "${FAKE_REPO_MAIN}/dev/build.sh" <<'EOF'
#!/bin/bash
set -eu
exec "$(dirname "${0}")/../vector/vector" build all --on-build-server --disable-send-mail "${@}"
EOF
    chmod 0755 "${FAKE_REPO_MAIN}/dev/build.sh"
    git -C "${FAKE_REPO_MAIN}" add dev/build.sh
    git -C "${FAKE_REPO_MAIN}" -c user.name=stage0test -c user.email=stage0test@local commit -q -m "main-style dev/build.sh"
    cat > "${FAKE_CFG}" <<'EOF'
[AppImage]
Subcommand=all
Flavors=99-stage0test
SkipImages=true
EOF
    rm -f -- "${TMP_TEST}/cache/logs"/build-*.log
    ALL_OUT="${TMP_TEST}/all-subcmd.out"
    # vector build all is expected to exit non-zero in releases (no release config for fake 99-stage0test);
    # assertions below verify Stage 1 args, detector filtering, and 99-stage0test selection.
    "${APPRUN}" --headless \
        --action=build \
        --config="${FAKE_CFG}" \
        --local-repo="${FAKE_REPO_MAIN}" \
        --private-keys="${FAKE_PRIV}" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20 >"${ALL_OUT}" 2>&1 || true
    ALL_LOG="$(find "${TMP_TEST}/cache/logs" -maxdepth 1 -type f -name 'build-*.log' -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -n 1 | cut -d' ' -f2-)"
    if [[ -z "${ALL_LOG}" ]]; then
        echo "ERROR: expected fresh build log for Subcommand=all check; stdout/stderr:" >&2
        cat "${ALL_OUT}" >&2
        exit 1
    fi
    if ! grep -qF 'Starting Stage 1: ./dev/build.sh --only-seeders=99-stage0test --skip-images' "${ALL_LOG}"; then
        echo "ERROR: expected Stage 1 to omit positional 'all':" >&2
        cat "${ALL_LOG}" >&2
        exit 1
    fi
    if grep -qF 'unexpected positional arguments' "${ALL_LOG}"; then
        echo "ERROR: Stage 1 passed unexpected positional arguments:" >&2
        cat "${ALL_LOG}" >&2
        exit 1
    fi
    if ! grep -qF 'Skipping seeder: 98-shouldskip not in list of seeders to execute.' "${ALL_LOG}"; then
        echo "ERROR: expected detector to report skipping 98-shouldskip:" >&2
        cat "${ALL_LOG}" >&2
        exit 1
    fi
    if grep -qE '\[seeds:98-shouldskip\]|98-shouldskip/.*must never execute' "${ALL_LOG}"; then
        echo "ERROR: 98-shouldskip executed despite --only-seeders=99-stage0test:" >&2
        cat "${ALL_LOG}" >&2
        exit 1
    fi
    if ! grep -qE 'Found seeder at: .*/99-stage0test/|\[seeds:99-stage0test\]' "${ALL_LOG}"; then
        echo "ERROR: expected 99-stage0test to be detected/executed in Subcommand=all build log:" >&2
        cat "${ALL_LOG}" >&2
        exit 1
    fi

    SPACE_JSON="${TMP_TEST}/cache/workspace-space.json"
    (
        cd "${REPO_ROOT}"
        MATRIXOS_LIVE_SPACE_JSON="${SPACE_JSON}" go test -v -count=1 -run '^TestLiveStage0WorkspaceSpace$' ./dev/appimage/stage0
    )

    echo "==> Live headless Stage 0 list-chroots action check (populated workspace)"
    rm -f -- "${CHROOTS_JSON}" "${SPACE_JSON}"
    "${APPRUN}" --headless \
        --action=list-chroots \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${CHROOTS_JSON}" '"name":"stage0test-'
    _assert_chroots_json_contains "${CHROOTS_JSON}" '"status":"done"'

    echo "==> Live headless Stage 0 grow-workspace rejects missing flag and --disk-gib=0"
    if "${APPRUN}" --headless \
        --action=grow-workspace \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" >/dev/null 2>&1; then
        echo "ERROR: expected grow-workspace without --disk-gib/--config to fail" >&2
        exit 1
    fi
    if "${APPRUN}" --headless \
        --action=grow-workspace \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --disk-gib=0 >/dev/null 2>&1; then
        echo "ERROR: expected grow-workspace with --disk-gib=0 to fail" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 grow-workspace action check (20G -> 24G + strict btrfs resize)"
    rm -f -- "${SPACE_JSON}"
    "${APPRUN}" --headless \
        --action=grow-workspace \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=24
    WS_SIZE="$(stat -c '%s' -- "${TMP_TEST}/cache/workspace.img")"
    if [[ "${WS_SIZE}" -ne $((24 * 1024 * 1024 * 1024)) ]]; then
        echo "ERROR: expected workspace.img grown to 24 GiB, got ${WS_SIZE} bytes" >&2
        exit 1
    fi
    (
        cd "${REPO_ROOT}"
        MATRIXOS_LIVE_SPACE_JSON="${SPACE_JSON}" \
            MATRIXOS_LIVE_SPACE_MIN_TOTAL="$((23 * 1024 * 1024 * 1024))" \
            go test -v -count=1 -run '^TestLiveStage0WorkspaceSpace$' ./dev/appimage/stage0
    )

    echo "==> Live headless Stage 0 grow-workspace rejects shrink (24G -> 20G)"
    if shrink_out="$("${APPRUN}" --headless \
        --action=grow-workspace \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20 2>&1)"; then
        echo "ERROR: expected grow-workspace shrink 24G -> 20G to fail" >&2
        exit 1
    fi
    if [[ "${shrink_out}" != *"shrink"* ]]; then
        echo "ERROR: expected shrink error message, got: ${shrink_out}" >&2
        exit 1
    fi

    BUILT_CHROOT="$(grep -oE '"name":"[^"]+"' "${CHROOTS_JSON}" | head -n 1 | cut -d'"' -f4)"
    if [[ -z "${BUILT_CHROOT}" ]]; then
        echo "ERROR: could not extract built chroot name from ${CHROOTS_JSON}" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 selective clean chroots (non-matching leaves built chroot intact)"
    "${APPRUN}" --headless \
        --action=clean \
        --clean-targets=chroots \
        --clean-chroots=nonexistent-chroot \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${CHROOTS_JSON}" "\"name\":\"${BUILT_CHROOT}\""

    echo "==> Live headless Stage 0 selective clean chroots (removes ${BUILT_CHROOT})"
    "${APPRUN}" --headless \
        --action=clean \
        --clean-targets=chroots \
        --clean-chroots="${BUILT_CHROOT}" \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${CHROOTS_JSON}" '[]'

    echo "==> Live headless Stage 0 interactive shell smoke check"
    (
        cd "${REPO_ROOT}"
        MATRIXOS_LIVE_SHELL_APPRUN="${APPRUN}" \
            MATRIXOS_LIVE_SHELL_CACHE="${TMP_TEST}/cache" \
            MATRIXOS_LIVE_SHELL_OUT="${TMP_TEST}/out" \
            go test -v -count=1 -run '^TestLiveStage0InteractiveShell$' ./dev/appimage/stage0
    )

    echo "==> Live headless Stage 0 selective clean staged images check"
    STAGE0_IMAGES_JSON="${TMP_TEST}/cache/stage0-images.json"
    rm -f -- "${STAGE0_IMAGES_JSON}"
    "${APPRUN}" --headless \
        --action=list-chroots \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${STAGE0_IMAGES_JSON}" '"name":"keep-20261221.img.xz"'
    _assert_chroots_json_contains "${STAGE0_IMAGES_JSON}" '"name":"drop-20261221.img.xz"'
    "${APPRUN}" --headless \
        --action=clean \
        --clean-targets=images \
        --clean-images=drop-20261221.img.xz \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20
    _assert_chroots_json_contains "${STAGE0_IMAGES_JSON}" '"name":"keep-20261221.img.xz"'
    if grep -qF 'drop-20261221.img.xz' "${STAGE0_IMAGES_JSON}"; then
        echo "ERROR: expected drop-20261221.img.xz to be removed from ${STAGE0_IMAGES_JSON}" >&2
        cat "${STAGE0_IMAGES_JSON}" >&2
        exit 1
    fi

    echo "==> Live headless Stage 0 clean-chroots action check (CLI alias)"
    "${APPRUN}" --headless \
        --action=clean-chroots \
        --private-keys="" \
        --cache="${TMP_TEST}/cache" \
        --out="${TMP_TEST}/out" \
        --mem=2 \
        --cpus=2 \
        --disk-gib=20

    echo "==> Live headless convert-qcow2 check (bundled matrixos-qemu-img)"
    CONV_SRC="${TMP_TEST}/out/qcow-smoke.img.xz"
    CONV_RAW="${TMP_TEST}/qcow-smoke.img"
    CONV_DST="${TMP_TEST}/out/qcow-smoke.img.qcow2"
    truncate -s 1M "${CONV_RAW}"
    xz -c "${CONV_RAW}" > "${CONV_SRC}"
    rm -f -- "${CONV_RAW}"
    "${APPRUN}" --headless \
        --action=convert-qcow2 \
        --image="${CONV_SRC}" \
        --out="${TMP_TEST}/out" \
        --cache="${TMP_TEST}/cache"
    if [[ ! -f "${CONV_DST}" ]] || [[ ! -f "${CONV_DST}.sha256" ]]; then
        echo "ERROR: expected ${CONV_DST} and .sha256 after convert-qcow2" >&2
        exit 1
    fi
    (cd "${TMP_TEST}/out" && sha256sum -c qcow-smoke.img.qcow2.sha256)
    if "${APPRUN}" --headless \
        --action=convert-qcow2 \
        --image="${CONV_SRC}" \
        --out="${TMP_TEST}/out" \
        --cache="${TMP_TEST}/cache" >/dev/null 2>&1; then
        echo "ERROR: expected convert-qcow2 without --overwrite to fail" >&2
        exit 1
    fi
    "${APPRUN}" --headless \
        --action=convert-qcow2 \
        --image="${CONV_SRC}" \
        --out="${TMP_TEST}/out" \
        --cache="${TMP_TEST}/cache" \
        --overwrite
    rm -f -- "${CONV_SRC}" "${CONV_DST}" "${CONV_DST}.sha256"

    echo "==> Live headless Stage 0 selective clean action check"
    touch \
        "${TMP_TEST}/out/dummy.img.xz" \
        "${TMP_TEST}/out/dummy.img.xz.sha256" \
        "${TMP_TEST}/out/keep.txt" \
        "${TMP_TEST}/out/keep.asc"
    mkdir -p "${TMP_TEST}/cache/logs"
    touch "${TMP_TEST}/cache/logs/old-test.log"
    "${APPRUN}" --headless \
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
