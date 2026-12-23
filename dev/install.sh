#!/bin/bash
# install.sh - Idempotent one-time host setup for rootless matrixOS seeding.
#
# Run as root once per build host/user:
#   sudo ./dev/install.sh [--user <username>]
#
# Or verify prerequisites as an unprivileged user:
#   ./dev/install.sh --check [--user <username>]
set -eu

if [ -z "${MATRIXOS_DEV_DIR:-}" ]; then
    MATRIXOS_DEV_DIR="$(realpath "$(dirname "${0}")/../")"
fi

SUBUID_FILE="${SUBUID_FILE:-/etc/subuid}"
SUBGID_FILE="${SUBGID_FILE:-/etc/subgid}"
SYSCTL_FILE="${SYSCTL_FILE:-/etc/sysctl.d/99-matrixos-rootless.conf}"
SYSTEMD_DELEGATE_FILE="${SYSTEMD_DELEGATE_FILE:-/etc/systemd/system/user@.service.d/delegate.conf}"
PROC_SYS_DIR="${PROC_SYS_DIR:-/proc/sys}"
SYSTEMD_RUN_MARKER="${SYSTEMD_RUN_MARKER:-/run/systemd/system}"
CGROUP_ROOT="${CGROUP_ROOT:-/sys/fs/cgroup}"
MIN_SUBID_COUNT=65536
MIN_USER_NAMESPACES=1024
RECOMMENDED_USER_NAMESPACES=28633

_usage() {
    cat << 'EOF'
Usage: dev/install.sh [options]

Idempotent one-time host setup for rootless matrixOS seeding.

Options:
  --check            Verify prerequisites without modifying the system (no root required)
  --user <username>  Target unprivileged user (default: $SUDO_USER or current user)
  -h, --help         Show this help message
EOF
}

_resolve_target_user() {
    local requested="${1:-}"
    if [ -n "${requested}" ]; then
        printf '%s\n' "${requested}"
        return 0
    fi
    if [ -n "${SUDO_USER:-}" ]; then
        printf '%s\n' "${SUDO_USER}"
        return 0
    fi
    id -un
}

_validate_target_user() {
    local target_user="${1}"
    local check_only="${2}"
    if [ -z "${target_user}" ]; then
        echo "ERROR: target username is empty." >&2
        return 1
    fi
    if ! [[ "${target_user}" =~ ^[a-zA-Z0-9._-]+$ ]]; then
        echo "ERROR: invalid target username '${target_user}'." >&2
        return 1
    fi
    if ! id -- "${target_user}" >/dev/null 2>&1; then
        echo "ERROR: user '${target_user}' does not exist." >&2
        return 1
    fi
    if [ "${check_only}" != "1" ] && [ "${target_user}" = "root" ]; then
        echo "ERROR: refusing to configure rootless seeding for user 'root'." >&2
        echo "Specify an unprivileged user with: sudo ${0} --user <username>" >&2
        return 1
    fi
}

_has_file_privilege() {
    local bin_path="${1}"
    if [ -u "${bin_path}" ]; then
        return 0
    fi
    if command -v getcap >/dev/null 2>&1; then
        local caps=""
        caps=$(getcap "${bin_path}" 2>/dev/null || true)
        if [[ "${caps}" == *"cap_setuid"* ]] || [[ "${caps}" == *"cap_setgid"* ]]; then
            return 0
        fi
    fi
    return 1
}

_check_required_binaries() {
    local ok=0
    local bin=""
    for bin in unshare newuidmap newgidmap; do
        if ! command -v "${bin}" >/dev/null 2>&1; then
            echo "ERROR: missing required command '${bin}'." >&2
            echo "Install util-linux (for unshare) and shadow/uidmap (for newuidmap/newgidmap)." >&2
            ok=1
        fi
    done
    for bin in newuidmap newgidmap; do
        local bin_path=""
        bin_path=$(command -v "${bin}" 2>/dev/null || true)
        if [ -n "${bin_path}" ] && ! _has_file_privilege "${bin_path}"; then
            echo "ERROR: '${bin_path}' lacks setuid bit or cap_setuid/cap_setgid file capabilities." >&2
            echo "Reinstall shadow/uidmap so rootless multi-UID mapping can work." >&2
            ok=1
        fi
    done
    return "${ok}"
}

_has_valid_subid_range() {
    local file="${1}"
    local target_user="${2}"
    local target_uid="${3}"
    local min_count="${4:-${MIN_SUBID_COUNT}}"

    if [ ! -r "${file}" ]; then
        return 1
    fi
    awk -F: -v user="${target_user}" -v uid="${target_uid}" -v min="${min_count}" '
        /^[[:space:]]*(#|$)/ { next }
        ($1 == user || $1 == uid) && $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && ($3 + 0) >= (min + 0) {
            found = 1
            exit 0
        }
        END { exit found ? 0 : 1 }
    ' "${file}"
}

_find_free_subid_start() {
    local subuid_file="${1}"
    local subgid_file="${2}"
    local count="${3:-${MIN_SUBID_COUNT}}"

    awk -F: -v count="${count}" '
        BEGIN { n = 0 }
        /^[[:space:]]*(#|$)/ { next }
        $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ {
            s = $2 + 0
            e = s + $3 - 1
            if (s <= e) {
                starts[n] = s
                ends[n] = e
                n++
            }
        }
        END {
            cand = 100000
            for (tries = 0; tries < 60000; tries++) {
                cand_end = cand + count - 1
                overlap = 0
                for (i = 0; i < n; i++) {
                    if (cand <= ends[i] && cand_end >= starts[i]) {
                        overlap = 1
                        break
                    }
                }
                if (!overlap) {
                    print cand
                    exit 0
                }
                cand += count
            }
            exit 1
        }
    ' "${subuid_file}" "${subgid_file}"
}

_append_subid_line() {
    local file="${1}"
    local target_user="${2}"
    local start="${3}"
    local count="${4}"
    if [ -L "${file}" ]; then
        echo "ERROR: refusing to modify symlink '${file}'." >&2
        return 1
    fi
    local tmp=""
    tmp=$(mktemp "$(dirname "${file}")/.matrixos-subid.XXXXXX")
    if [ -f "${file}" ]; then
        if ! cp -p -- "${file}" "${tmp}"; then
            rm -f -- "${tmp}"
            return 1
        fi
    fi
    if ! printf '%s:%s:%s\n' "${target_user}" "${start}" "${count}" >> "${tmp}" || \
       ! chmod 0644 "${tmp}" || \
       ! mv -f -- "${tmp}" "${file}"; then
        rm -f -- "${tmp}"
        return 1
    fi
}

_ensure_subid_ranges() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"

    local need_uid=0
    local need_gid=0
    if ! _has_valid_subid_range "${SUBUID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}"; then
        need_uid=1
    fi
    if ! _has_valid_subid_range "${SUBGID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}"; then
        need_gid=1
    fi

    if [ "${need_uid}" -eq 0 ] && [ "${need_gid}" -eq 0 ]; then
        return 0
    fi

    if [ "${check_only}" = "1" ]; then
        if [ "${need_uid}" -eq 1 ]; then
            echo "ERROR: ${SUBUID_FILE} lacks a range of >= ${MIN_SUBID_COUNT} IDs for user '${target_user}'." >&2
        fi
        if [ "${need_gid}" -eq 1 ]; then
            echo "ERROR: ${SUBGID_FILE} lacks a range of >= ${MIN_SUBID_COUNT} IDs for user '${target_user}'." >&2
        fi
        return 1
    fi

    if [ ! -e "${SUBUID_FILE}" ]; then
        install -m 0644 /dev/null "${SUBUID_FILE}"
    fi
    if [ ! -e "${SUBGID_FILE}" ]; then
        install -m 0644 /dev/null "${SUBGID_FILE}"
    fi

    local start=""
    start=$(_find_free_subid_start "${SUBUID_FILE}" "${SUBGID_FILE}" "${MIN_SUBID_COUNT}")
    local end=$(( start + MIN_SUBID_COUNT - 1 ))

    if [ "${need_uid}" -eq 1 ] && [ "${need_gid}" -eq 1 ] && \
       [ "${SUBUID_FILE}" = "/etc/subuid" ] && [ "${SUBGID_FILE}" = "/etc/subgid" ] && \
       command -v usermod >/dev/null 2>&1; then
        if usermod --add-subuids "${start}-${end}" --add-subgids "${start}-${end}" -- "${target_user}" 2>/dev/null; then
            echo "Added subuid/subgid range ${start}-${end} for '${target_user}' via usermod."
        else
            _append_subid_line "${SUBUID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}"
            _append_subid_line "${SUBGID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}"
            echo "Added subuid/subgid range ${start}-${end} for '${target_user}'."
        fi
    else
        if [ "${need_uid}" -eq 1 ]; then
            _append_subid_line "${SUBUID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}"
            echo "Added subuid range ${start}-${end} for '${target_user}'."
        fi
        if [ "${need_gid}" -eq 1 ]; then
            _append_subid_line "${SUBGID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}"
            echo "Added subgid range ${start}-${end} for '${target_user}'."
        fi
    fi

    if ! _has_valid_subid_range "${SUBUID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || \
       ! _has_valid_subid_range "${SUBGID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}"; then
        echo "ERROR: failed to configure valid subuid/subgid ranges for '${target_user}'." >&2
        return 1
    fi
}

_write_file_if_changed() {
    local dst="${1}"
    local mode="${2}"
    local content="${3}"

    if [ -L "${dst}" ]; then
        echo "ERROR: refusing to overwrite symlink '${dst}'." >&2
        return 2
    fi
    if [ -f "${dst}" ]; then
        local existing=""
        existing=$(cat "${dst}")
        if [ "${existing}" = "${content}" ]; then
            return 1
        fi
    fi
    local dir=""
    dir=$(dirname "${dst}")
    mkdir -p -- "${dir}"
    local tmp=""
    tmp=$(mktemp "${dir}/.matrixos-tmp.XXXXXX")
    if ! printf '%s\n' "${content}" > "${tmp}" || \
       ! chmod "${mode}" "${tmp}" || \
       ! mv -f -- "${tmp}" "${dst}"; then
        rm -f -- "${tmp}"
        return 2
    fi
    return 0
}

_check_or_configure_sysctls() {
    local check_only="${1}"
    local clone_sysctl="${PROC_SYS_DIR}/kernel/unprivileged_userns_clone"
    local max_ns_sysctl="${PROC_SYS_DIR}/user/max_user_namespaces"
    local apparmor_sysctl="${PROC_SYS_DIR}/kernel/apparmor_restrict_unprivileged_userns"
    local ok=0
    local lines=()

    if [ -r "${clone_sysctl}" ]; then
        local val=""
        val=$(tr -d '[:space:]' < "${clone_sysctl}")
        if [ "${val}" = "0" ]; then
            if [ "${check_only}" = "1" ]; then
                echo "ERROR: kernel.unprivileged_userns_clone is 0 (unprivileged user namespaces disabled)." >&2
                ok=1
            else
                lines+=("kernel.unprivileged_userns_clone = 1")
            fi
        fi
    fi

    if [ -r "${max_ns_sysctl}" ]; then
        local max_ns=""
        max_ns=$(tr -d '[:space:]' < "${max_ns_sysctl}")
        if [[ "${max_ns}" =~ ^[0-9]+$ ]] && [ "${max_ns}" -lt "${MIN_USER_NAMESPACES}" ]; then
            if [ "${check_only}" = "1" ]; then
                echo "ERROR: user.max_user_namespaces is ${max_ns} (< ${MIN_USER_NAMESPACES})." >&2
                ok=1
            else
                lines+=("user.max_user_namespaces = ${RECOMMENDED_USER_NAMESPACES}")
            fi
        fi
    fi

    if [ -r "${apparmor_sysctl}" ]; then
        local aa_val=""
        aa_val=$(tr -d '[:space:]' < "${apparmor_sysctl}")
        if [ "${aa_val}" = "1" ]; then
            echo "WARNING: kernel.apparmor_restrict_unprivileged_userns=1 is active." >&2
            echo "WARNING: Ubuntu AppArmor may block unprivileged user namespaces unless allowed by profile." >&2
        fi
    fi

    if [ "${check_only}" != "1" ] && [ "${#lines[@]}" -gt 0 ]; then
        local content=""
        content=$(printf '%s\n' "${lines[@]}")
        local wf_rc=0
        _write_file_if_changed "${SYSCTL_FILE}" 0644 "${content}" || wf_rc=$?
        if [ "${wf_rc}" -eq 0 ]; then
            echo "Wrote ${SYSCTL_FILE}."
        elif [ "${wf_rc}" -ne 1 ]; then
            return 1
        fi
        if command -v sysctl >/dev/null 2>&1; then
            local entry=""
            for entry in "${lines[@]}"; do
                local key="${entry%% =*}"
                local value="${entry#*= }"
                sysctl -w "${key}=${value}" >/dev/null
            done
        fi
    fi

    return "${ok}"
}

_check_or_configure_systemd_delegation() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"

    if [ ! -d "${SYSTEMD_RUN_MARKER}" ]; then
        if [ "${check_only}" = "1" ]; then
            echo "WARNING: systemd not detected; rootless cgroup v2 delegation skipped (soft limits fallback will apply)." >&2
        fi
        return 0
    fi

    local cg_ctl="${CGROUP_ROOT}/user.slice/user-${target_uid}.slice/user@${target_uid}.service/cgroup.controllers"
    if [ "${check_only}" = "1" ]; then
        if [ -r "${cg_ctl}" ]; then
            local ctrls=""
            ctrls=$(cat "${cg_ctl}")
            if [[ " ${ctrls} " != *" memory "* ]]; then
                echo "WARNING: memory controller not delegated to user@${target_uid}.service (soft limits fallback will apply)." >&2
            elif [[ " ${ctrls} " != *" cpuset "* ]]; then
                echo "WARNING: cpuset controller not delegated to user@${target_uid}.service (cpu.max throttling will be used)." >&2
            fi
        fi
        return 0
    fi

    local delegate_content="[Service]
Delegate=cpu cpuset io memory pids"
    local wf_rc=0
    _write_file_if_changed "${SYSTEMD_DELEGATE_FILE}" 0644 "${delegate_content}" || wf_rc=$?
    if [ "${wf_rc}" -eq 0 ]; then
        echo "Wrote ${SYSTEMD_DELEGATE_FILE}."
        if command -v systemctl >/dev/null 2>&1; then
            systemctl daemon-reload
            echo "Reloaded systemd daemon."
        fi
    elif [ "${wf_rc}" -ne 1 ]; then
        return 1
    fi

    if [ -r "${cg_ctl}" ]; then
        local ctrls=""
        ctrls=$(cat "${cg_ctl}")
        if [[ " ${ctrls} " != *" cpuset "* ]]; then
            echo "NOTE: user@${target_uid}.service does not yet have cpuset delegated (${ctrls})."
            echo "NOTE: cpu.max throttling works immediately; re-login (or restart user@${target_uid}.service) to activate cpuset."
        fi
    fi
}

_check_or_configure_workspace_dirs() {
    local target_user="${1}"
    local target_group="${2}"
    local check_only="${3}"

    # Top-level dirs we create and chown non-recursively.
    # NEVER chown -R out/seeder/chroots, distfiles, or binpkgs because they
    # may contain mapped subuid-owned files created inside user namespaces.
    local top_dirs=(
        "${MATRIXOS_DEV_DIR}/locks"
        "${MATRIXOS_DEV_DIR}/locks/seeder"
        "${MATRIXOS_DEV_DIR}/locks/releaser"
        "${MATRIXOS_DEV_DIR}/locks/imager"
        "${MATRIXOS_DEV_DIR}/logs"
        "${MATRIXOS_DEV_DIR}/ostree"
        "${MATRIXOS_DEV_DIR}/out"
        "${MATRIXOS_DEV_DIR}/out/images"
        "${MATRIXOS_DEV_DIR}/out/mounts"
        "${MATRIXOS_DEV_DIR}/out/seeder"
        "${MATRIXOS_DEV_DIR}/out/seeder/downloads"
        "${MATRIXOS_DEV_DIR}/out/seeder/distfiles"
        "${MATRIXOS_DEV_DIR}/out/seeder/binpkgs"
        "${MATRIXOS_DEV_DIR}/out/seeder/gpg-keys"
        "${MATRIXOS_DEV_DIR}/out/seeder/chroots"
    )
    local optional_check_dirs=(
        "${MATRIXOS_DEV_DIR}/ostree/repo"
        "${MATRIXOS_DEV_DIR}/out/ostree-gpg-private"
    )
    # Safe to chown recursively (no symlinks followed): none of these hold
    # mapped subuid chroot/staging trees. ostree/repo uses --mode=archive.
    # NEVER chown -R out/mounts or out/seeder/{chroots,distfiles,binpkgs}.
    local recursive_dirs=(
        "${MATRIXOS_DEV_DIR}/locks"
        "${MATRIXOS_DEV_DIR}/logs"
        "${MATRIXOS_DEV_DIR}/ostree"
        "${MATRIXOS_DEV_DIR}/out/images"
        "${MATRIXOS_DEV_DIR}/out/ostree-gpg-private"
        "${MATRIXOS_DEV_DIR}/out/seeder/downloads"
        "${MATRIXOS_DEV_DIR}/out/seeder/gpg-keys"
    )

    if [ "${check_only}" = "1" ]; then
        local ok=0
        local dir=""
        for dir in "${top_dirs[@]}" "${optional_check_dirs[@]}"; do
            if [ -d "${dir}" ] && [ ! -w "${dir}" ]; then
                echo "ERROR: directory '${dir}' is not writable by '${target_user}'." >&2
                ok=1
            fi
        done
        return "${ok}"
    fi

    local dir=""
    for dir in "${top_dirs[@]}"; do
        if [ -L "${dir}" ]; then
            echo "ERROR: refusing to chown symlink '${dir}'." >&2
            return 1
        fi
        mkdir -p -- "${dir}"
        chown -h -- "${target_user}:${target_group}" "${dir}"
    done
    for dir in "${recursive_dirs[@]}"; do
        if [ -d "${dir}" ] && [ ! -L "${dir}" ]; then
            chown -R -P -- "${target_user}:${target_group}" "${dir}"
        fi
    done
    echo "Configured workspace directory ownership for '${target_user}:${target_group}'."
}

main() {
    local check_only="0"
    local requested_user=""

    while [ "$#" -gt 0 ]; do
        case "${1}" in
            --check)
                check_only="1"
                shift
                ;;
            --user)
                if [ "$#" -lt 2 ]; then
                    echo "ERROR: --user requires a username argument." >&2
                    return 1
                fi
                requested_user="${2}"
                shift 2
                ;;
            -h|--help)
                _usage
                return 0
                ;;
            *)
                echo "ERROR: unknown option '${1}'." >&2
                _usage >&2
                return 1
                ;;
        esac
    done

    local target_user=""
    target_user=$(_resolve_target_user "${requested_user}")
    _validate_target_user "${target_user}" "${check_only}"

    if [ "${check_only}" != "1" ] && [ "$(id -u)" != "0" ]; then
        echo "ERROR: ${0} must be run as root (use --check for read-only verification)." >&2
        echo "Run: sudo ${0} --user ${target_user}" >&2
        return 1
    fi

    local target_uid=""
    local target_group=""
    target_uid=$(id -u -- "${target_user}")
    target_group=$(id -gn -- "${target_user}")

    local ok=0
    if ! _check_required_binaries; then
        ok=1
    fi
    if ! _ensure_subid_ranges "${target_user}" "${target_uid}" "${check_only}"; then
        ok=1
    fi
    if ! _check_or_configure_sysctls "${check_only}"; then
        ok=1
    fi
    if ! _check_or_configure_systemd_delegation "${target_user}" "${target_uid}" "${check_only}"; then
        ok=1
    fi
    if ! _check_or_configure_workspace_dirs "${target_user}" "${target_group}" "${check_only}"; then
        ok=1
    fi

    if [ "${ok}" -ne 0 ]; then
        if [ "${check_only}" = "1" ]; then
            echo "Rootless seeding prerequisites are missing. Run: sudo ${0} --user ${target_user}" >&2
        fi
        return 1
    fi

    if [ "${check_only}" = "1" ]; then
        echo "OK: rootless seeding prerequisites satisfied for '${target_user}'."
    else
        echo "OK: rootless seeding host setup complete for '${target_user}'."
    fi
}

main "${@}"
