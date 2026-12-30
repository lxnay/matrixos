# shellcheck shell=bash
# ui_test_lib.sh - Shared Xvfb UI helper image, layout constants, and session
# runner for dev/appimage/test.sh and dev/appimage/screenshots.sh.
# Sourced by Bash scripts; do not execute directly or toggle shell options here.

UI_TEST_LIB_PATH="$(realpath -- "${BASH_SOURCE[0]}")"
UI_HELPER_IMAGE="matrixos-appimage-ui-test:trixie"
UI_HELPER_REV="2"
UI_WIN_WIDTH="1480"
UI_WIN_HEIGHT="1000"
UI_TAB_Y="88"
UI_TAB_BUILD_X="555"
UI_TAB_BOOT_X="815"
UI_TAB_FLASH_X="1075"
UI_TAB_CLEANUP_X="1335"

ui_cleanup_tmp() {
    local tmp_dir="${1:-}"
    local base_dir="${2:-}"
    if [[ -n "${tmp_dir}" ]]; then
        if ! rm -rf -- "${tmp_dir}"; then
            echo "WARNING: failed to remove ephemeral dir: ${tmp_dir}" >&2
        fi
        if [[ -n "${base_dir}" ]]; then
            rmdir -- "${base_dir}" 2>/dev/null || true
        fi
    fi
}

ui_have_native_tools() {
    local tool=""
    for tool in xvfb-run xdotool dbus-run-session "${@}"; do
        if ! command -v "${tool}" >/dev/null 2>&1; then
            return 1
        fi
    done
    return 0
}

ui_have_docker() {
    command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1
}

ui_ensure_helper_image() {
    local rebuild="${1:-false}"
    local current_rev=""
    if [[ "${rebuild}" != "true" ]]; then
        current_rev="$(docker image inspect --format '{{index .Config.Labels "matrixos.ui_helper_rev"}}' "${UI_HELPER_IMAGE}" 2>/dev/null || true)"
    fi
    if [[ "${rebuild}" == "true" ]] || [[ "${current_rev}" != "${UI_HELPER_REV}" ]]; then
        echo "==> Building cached UI helper image (${UI_HELPER_IMAGE}, rev=${UI_HELPER_REV})"
        local -a build_args=(--label "matrixos.ui_helper_rev=${UI_HELPER_REV}" -t "${UI_HELPER_IMAGE}")
        if [[ "${rebuild}" == "true" ]]; then
            build_args+=(--no-cache)
        fi
        docker build "${build_args[@]}" - <<'EOF'
FROM debian:trixie-slim
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        xvfb xauth xdotool dbus-x11 scrot \
        libgtk-3-0 libwebkit2gtk-4.1-0 fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/*
EOF
    fi
}

_ui_gui_inner() {
    local app_run="${1}"
    local err_log="${2}"
    local action_script="${3}"
    shift 3

    unset JSC_SIGNAL_FOR_GC
    _UI_GUI_PID=""
    _ui_stop_gui() {
        if [[ -z "${_UI_GUI_PID:-}" ]]; then
            return 0
        fi
        kill "${_UI_GUI_PID}" 2>/dev/null || true
        for _ in $(seq 1 20); do
            if ! kill -0 "${_UI_GUI_PID}" 2>/dev/null; then
                break
            fi
            sleep 0.25
        done
        kill -9 "${_UI_GUI_PID}" 2>/dev/null || true
        wait "${_UI_GUI_PID}" 2>/dev/null || true
        _UI_GUI_PID=""
    }
    trap _ui_stop_gui EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    trap 'exit 129' HUP

    "${app_run}" 2>"${err_log}" &
    _UI_GUI_PID=$!
    local pid="${_UI_GUI_PID}"

    local win=""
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
    xdotool windowmove "${win}" 0 0 windowsize "${win}" "${UI_WIN_WIDTH}" "${UI_WIN_HEIGHT}"
    sleep 1.5

    # shellcheck source=/dev/null
    source "${action_script}"

    if ! kill -0 "${pid}" 2>/dev/null; then
        echo "ERROR: matrixOS Builder GUI died during UI action." >&2
        cat "${err_log}" >&2 || true
        exit 1
    fi
}

ui_run_gui_action() {
    local app_run="${1}"
    local gtk_theme="${2}"
    local work_base="${3}"
    local action_script="${4}"
    shift 4

    (
        set -eu
        mkdir -p -- "${work_base}"
        _UI_WORK_DIR=""
        trap 'if [[ -n "${_UI_WORK_DIR:-}" ]]; then rm -rf -- "${_UI_WORK_DIR}"; fi' EXIT
        trap 'exit 130' INT
        trap 'exit 143' TERM
        trap 'exit 129' HUP
        _UI_WORK_DIR="$(mktemp -d "${work_base}/ui.XXXXXX")"
        local err_log="${_UI_WORK_DIR}/gui.err"

        mkdir -p -- "${_UI_WORK_DIR}/home" "${_UI_WORK_DIR}/config" "${_UI_WORK_DIR}/cache" "${_UI_WORK_DIR}/data" "${_UI_WORK_DIR}/run"
        chmod 0700 -- "${_UI_WORK_DIR}/run"

        local -a env_args=(
            "HOME=${_UI_WORK_DIR}/home"
            "XDG_CONFIG_HOME=${_UI_WORK_DIR}/config"
            "XDG_CACHE_HOME=${_UI_WORK_DIR}/cache"
            "XDG_DATA_HOME=${_UI_WORK_DIR}/data"
            "XDG_RUNTIME_DIR=${_UI_WORK_DIR}/run"
            "WEBKIT_DISABLE_DMABUF_RENDERER=1"
        )
        if [[ -n "${gtk_theme}" ]]; then
            env_args+=("GTK_THEME=${gtk_theme}")
        fi

        env "${env_args[@]}" \
            xvfb-run -a -s "-screen 0 ${UI_WIN_WIDTH}x${UI_WIN_HEIGHT}x24" \
            dbus-run-session -- bash -c '
                set -eu
                lib_path="${1}"
                shift
                # shellcheck source=/dev/null
                source "${lib_path}"
                _ui_gui_inner "${@}"
            ' _ "${UI_TEST_LIB_PATH}" "${app_run}" "${err_log}" "${action_script}" "${@}"
    )
}
