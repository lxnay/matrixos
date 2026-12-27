#!/bin/bash
# screenshots.sh - Capture matrixOS Builder AppImage GUI screenshots under Xvfb.
set -eu

SCRIPT_DIR="$(dirname "$(realpath "${0}")")"
REPO_ROOT="$(realpath "${SCRIPT_DIR}/../..")"
# shellcheck source=dev/appimage/ui_test_lib.sh
source "${SCRIPT_DIR}/ui_test_lib.sh"

APPIMAGE="${REPO_ROOT}/out/appimage/matrixOS-Builder-x86_64.AppImage"
OUTPUT_DIR="${SCRIPT_DIR}/screenshots"
ALL_SHOTS_CSV="build-dark,build-light,boot-test,flash-usb,cleanup"
SHOTS_CSV="${ALL_SHOTS_CSV}"
REBUILD_UI_IMAGE="false"
# Keep ephemeral extraction/runtime paths on disk (not /tmp tmpfs) and short
# enough for Unix domain sockets (sun_path <= 107 bytes).
TMP_BASE="${REPO_ROOT}/out/t"
TMP_WORK=""
STAGED_FILE=""

_usage() {
    cat <<EOF
Usage: ${0} [options]

Options:
  --appimage=<path>     Path to matrixOS Builder AppImage
                        (default: out/appimage/matrixOS-Builder-x86_64.AppImage)
  --output-dir=<dir>    Destination directory for PNG files
                        (default: dev/appimage/screenshots)
  --only=<csv>          Comma-separated subset of shots to capture
                        (valid: ${ALL_SHOTS_CSV})
  --rebuild-ui-image    Force rebuild of the cached Docker UI helper image
  -h, --help            Show this help and exit
EOF
}

_cleanup_tmp() {
    if [[ -n "${STAGED_FILE}" ]]; then
        rm -f -- "${STAGED_FILE}" || true
        STAGED_FILE=""
    fi
    ui_cleanup_tmp "${TMP_WORK}" "${TMP_BASE}"
}

_stage_and_replace() {
    local src="${1}"
    local dst="${2}"
    local dst_dir=""
    dst_dir="$(dirname -- "${dst}")"
    STAGED_FILE="$(mktemp -- "${dst_dir}/.shot-stage.XXXXXX")"
    if ! cp -- "${src}" "${STAGED_FILE}" || ! chmod 0644 -- "${STAGED_FILE}" || ! mv -f -- "${STAGED_FILE}" "${dst}"; then
        rm -f -- "${STAGED_FILE}" || true
        STAGED_FILE=""
        return 1
    fi
    STAGED_FILE=""
}

while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        --appimage)
            if [[ "${#}" -lt 2 ]] || [[ -z "${2}" ]]; then
                echo "ERROR: --appimage requires a non-empty path." >&2
                exit 1
            fi
            APPIMAGE="${2}"
            shift 2
            ;;
        --appimage=*)
            APPIMAGE="${1#--appimage=}"
            if [[ -z "${APPIMAGE}" ]]; then
                echo "ERROR: --appimage requires a non-empty path." >&2
                exit 1
            fi
            shift
            ;;
        --output-dir)
            if [[ "${#}" -lt 2 ]] || [[ -z "${2}" ]]; then
                echo "ERROR: --output-dir requires a non-empty path." >&2
                exit 1
            fi
            OUTPUT_DIR="${2}"
            shift 2
            ;;
        --output-dir=*)
            OUTPUT_DIR="${1#--output-dir=}"
            if [[ -z "${OUTPUT_DIR}" ]]; then
                echo "ERROR: --output-dir requires a non-empty path." >&2
                exit 1
            fi
            shift
            ;;
        --only)
            if [[ "${#}" -lt 2 ]] || [[ -z "${2}" ]]; then
                echo "ERROR: --only requires a non-empty comma-separated shot list." >&2
                exit 1
            fi
            SHOTS_CSV="${2}"
            shift 2
            ;;
        --only=*)
            SHOTS_CSV="${1#--only=}"
            if [[ -z "${SHOTS_CSV}" ]]; then
                echo "ERROR: --only requires a non-empty comma-separated shot list." >&2
                exit 1
            fi
            shift
            ;;
        --rebuild-ui-image)
            REBUILD_UI_IMAGE="true"
            shift
            ;;
        -h|--help)
            _usage
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: ${1}" >&2
            exit 1
            ;;
    esac
done

WANT_BUILD_DARK=0
WANT_BUILD_LIGHT=0
WANT_BOOT_TEST=0
WANT_FLASH_USB=0
WANT_CLEANUP=0

# Reject newlines or leading/trailing/consecutive commas so invalid tokens never slip through.
if [[ "${SHOTS_CSV}" == *$'\n'* ]] || [[ "${SHOTS_CSV}" == ,* ]] || [[ "${SHOTS_CSV}" == *, ]] || [[ "${SHOTS_CSV}" == *,,* ]]; then
    echo "ERROR: --only contains an empty or multiline shot name: ${SHOTS_CSV}" >&2
    exit 1
fi

IFS=, read -r -a _raw_shots <<< "${SHOTS_CSV}"
if [[ "${#_raw_shots[@]}" -eq 0 ]]; then
    echo "ERROR: --only requires at least one shot name." >&2
    exit 1
fi

for _shot in "${_raw_shots[@]}"; do
    case "${_shot}" in
        build-dark)  WANT_BUILD_DARK=1 ;;
        build-light) WANT_BUILD_LIGHT=1 ;;
        boot-test)   WANT_BOOT_TEST=1 ;;
        flash-usb)   WANT_FLASH_USB=1 ;;
        cleanup)     WANT_CLEANUP=1 ;;
        *)
            echo "ERROR: unknown shot '${_shot}' (valid: ${ALL_SHOTS_CSV})." >&2
            exit 1
            ;;
    esac
done

DARK_SHOTS=()
LIGHT_SHOTS=()
REQUESTED_SHOTS=()

if [[ "${WANT_BUILD_DARK}" -eq 1 ]]; then
    DARK_SHOTS+=("build-dark")
    REQUESTED_SHOTS+=("build-dark")
fi
if [[ "${WANT_BOOT_TEST}" -eq 1 ]]; then
    DARK_SHOTS+=("boot-test")
    REQUESTED_SHOTS+=("boot-test")
fi
if [[ "${WANT_FLASH_USB}" -eq 1 ]]; then
    DARK_SHOTS+=("flash-usb")
    REQUESTED_SHOTS+=("flash-usb")
fi
if [[ "${WANT_CLEANUP}" -eq 1 ]]; then
    DARK_SHOTS+=("cleanup")
    REQUESTED_SHOTS+=("cleanup")
fi
if [[ "${WANT_BUILD_LIGHT}" -eq 1 ]]; then
    LIGHT_SHOTS+=("build-light")
    REQUESTED_SHOTS+=("build-light")
fi

DARK_CSV="$(IFS=,; printf '%s' "${DARK_SHOTS[*]-}")"
LIGHT_CSV="$(IFS=,; printf '%s' "${LIGHT_SHOTS[*]-}")"

if [[ ! -f "${APPIMAGE}" ]] || [[ ! -x "${APPIMAGE}" ]]; then
    echo "ERROR: AppImage not found or not executable: ${APPIMAGE}" >&2
    echo "Run ./dev/appimage/build.sh first." >&2
    exit 1
fi
APPIMAGE="$(realpath -- "${APPIMAGE}")"

CAPTURE_MODE=""
if [[ "${REBUILD_UI_IMAGE}" != "true" ]] && ui_have_native_tools scrot; then
    CAPTURE_MODE="native"
elif ui_have_docker; then
    CAPTURE_MODE="docker"
elif [[ "${REBUILD_UI_IMAGE}" == "true" ]]; then
    echo "ERROR: --rebuild-ui-image requires a reachable Docker daemon." >&2
    exit 1
else
    echo "ERROR: screenshot capture requires xvfb-run+xdotool+dbus-run-session+scrot or a reachable Docker daemon." >&2
    exit 1
fi

_write_capture_action() {
    local dst="${1}"
    cat > "${dst}" <<'EOF'
# Sourced by _ui_gui_inner in ui_test_lib.sh with win, pid, err_log, and UI_TAB_* set.
out_dir="${1}"
shift
for shot in "${@}"; do
    case "${shot}" in
        build-dark|build-light)
            sleep 0.3
            scrot -o -- "${out_dir}/${shot}.png"
            ;;
        boot-test)
            xdotool mousemove --window "${win}" "${UI_TAB_BOOT_X}" "${UI_TAB_Y}" click 1
            sleep 0.8
            scrot -o -- "${out_dir}/boot-test.png"
            ;;
        flash-usb)
            xdotool mousemove --window "${win}" "${UI_TAB_FLASH_X}" "${UI_TAB_Y}" click 1
            sleep 0.8
            scrot -o -- "${out_dir}/flash-usb.png"
            ;;
        cleanup)
            xdotool mousemove --window "${win}" "${UI_TAB_CLEANUP_X}" "${UI_TAB_Y}" click 1
            sleep 0.8
            scrot -o -- "${out_dir}/cleanup.png"
            ;;
        *)
            echo "ERROR: unexpected shot in capture action: ${shot}" >&2
            exit 1
            ;;
    esac
done
EOF
    chmod 0644 -- "${dst}"
}

trap _cleanup_tmp EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

mkdir -p -- "${TMP_BASE}"
TMP_WORK="$(mktemp -d "${TMP_BASE}/shot.XXXXXX")"
mkdir -p -- "${TMP_WORK}/extract" "${TMP_WORK}/out" "${TMP_WORK}/tmp"
export TMPDIR="${TMP_WORK}/tmp"

echo "==> Extracting AppImage into ephemeral workspace"
(
    cd -- "${TMP_WORK}/extract"
    "${APPIMAGE}" --appimage-extract >/dev/null
)
APPDIR_EXTRACTED="${TMP_WORK}/extract/squashfs-root"
APPRUN="${APPDIR_EXTRACTED}/AppRun"
if [[ ! -x "${APPRUN}" ]]; then
    echo "ERROR: extracted AppRun not found or not executable: ${APPRUN}" >&2
    exit 1
fi

ACTION_SCRIPT="${TMP_WORK}/capture-action.sh"
_write_capture_action "${ACTION_SCRIPT}"

if [[ "${CAPTURE_MODE}" == "native" ]]; then
    echo "==> Capturing screenshots (native Xvfb): ${SHOTS_CSV}"
    if [[ "${#DARK_SHOTS[@]}" -gt 0 ]]; then
        ui_run_gui_action "${APPRUN}" "Adwaita:dark" "${TMP_WORK}/tmp" "${ACTION_SCRIPT}" "${TMP_WORK}/out" "${DARK_SHOTS[@]}"
    fi
    if [[ "${#LIGHT_SHOTS[@]}" -gt 0 ]]; then
        ui_run_gui_action "${APPRUN}" "Adwaita:light" "${TMP_WORK}/tmp" "${ACTION_SCRIPT}" "${TMP_WORK}/out" "${LIGHT_SHOTS[@]}"
    fi
else
    ui_ensure_helper_image "${REBUILD_UI_IMAGE}"
    echo "==> Capturing screenshots (Docker Xvfb): ${SHOTS_CSV}"
    docker run --rm --init \
        --user "$(id -u):$(id -g)" \
        -v "${APPDIR_EXTRACTED}:/appdir:ro" \
        -v "${UI_TEST_LIB_PATH}:/ui_test_lib.sh:ro" \
        -v "${ACTION_SCRIPT}:/capture-action.sh:ro" \
        -v "${TMP_WORK}/out:/out" \
        "${UI_HELPER_IMAGE}" \
        bash -c '
            set -eu
            dark_csv="${1}"
            light_csv="${2}"
            # shellcheck source=/dev/null
            source /ui_test_lib.sh
            if [[ -n "${dark_csv}" ]]; then
                IFS=, read -r -a _dark <<< "${dark_csv}"
                ui_run_gui_action /appdir/AppRun "Adwaita:dark" /tmp /capture-action.sh /out "${_dark[@]}"
            fi
            if [[ -n "${light_csv}" ]]; then
                IFS=, read -r -a _light <<< "${light_csv}"
                ui_run_gui_action /appdir/AppRun "Adwaita:light" /tmp /capture-action.sh /out "${_light[@]}"
            fi
        ' _ "${DARK_CSV}" "${LIGHT_CSV}"
fi

# Validate every expected file before modifying OUTPUT_DIR.
for _shot in "${REQUESTED_SHOTS[@]}"; do
    src="${TMP_WORK}/out/${_shot}.png"
    if [[ ! -s "${src}" ]]; then
        echo "ERROR: expected captured file missing or empty: ${src}" >&2
        exit 1
    fi
done

mkdir -p -- "${OUTPUT_DIR}"
echo "==> Saved screenshots:"
for _shot in "${REQUESTED_SHOTS[@]}"; do
    src="${TMP_WORK}/out/${_shot}.png"
    dst="${OUTPUT_DIR}/${_shot}.png"
    _stage_and_replace "${src}" "${dst}"
    size="$(stat -c '%s' -- "${dst}")"
    printf '  %s (%s bytes)\n' "${dst}" "${size}"
done
