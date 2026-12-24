#!/bin/bash
# install.sh - Idempotent one-time host setup for rootless matrixOS builds.
#
#   sudo ./dev/install.sh [--user <username>]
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
SELF_CGROUP_FILE="${SELF_CGROUP_FILE:-/proc/self/cgroup}"
CPUINFO_FILE="${CPUINFO_FILE:-/proc/cpuinfo}"
KVM_DEVICE="${KVM_DEVICE:-/dev/kvm}"
TARGET_ARCH="${TARGET_ARCH:-$(uname -m)}"
REFLINK_PROBE_DIR="${REFLINK_PROBE_DIR:-}"
MIN_SUBID_COUNT=65536
MIN_USER_NAMESPACES=1024
RECOMMENDED_USER_NAMESPACES=28633

_usage() {
    cat << 'EOF'
Usage: dev/install.sh [--check] [--user <username>] [-h|--help]

Idempotent one-time host setup for rootless matrixOS builds.
  --check            Verify prerequisites without modifying the system
  --user <username>  Target unprivileged user (default: $SUDO_USER or current user)
EOF
}

_resolve_target_user() {
    if [ -n "${1:-}" ]; then
        printf '%s\n' "${1}"
    elif [ -n "${SUDO_USER:-}" ]; then
        printf '%s\n' "${SUDO_USER}"
    else
        id -un
    fi
}

_validate_target_user() {
    local target_user="${1}"
    if [ -z "${target_user}" ] || ! [[ "${target_user}" =~ ^[a-zA-Z0-9_][a-zA-Z0-9._-]*$ ]]; then
        echo "ERROR: invalid target username '${target_user}'." >&2
        return 1
    fi
    if ! id -- "${target_user}" >/dev/null 2>&1; then
        echo "ERROR: user '${target_user}' does not exist." >&2
        return 1
    fi
    if [ "${target_user}" = "root" ]; then
        echo "ERROR: refusing to check or configure rootless builds for user 'root'." >&2
        echo "Specify an unprivileged user with: ${0} --user <username>" >&2
        return 1
    fi
}

_has_file_privilege() {
    local bin_path="${1}"
    local req_cap="${2}"
    if [ -u "${bin_path}" ]; then
        return 0
    fi
    if command -v getcap >/dev/null 2>&1 && [[ "$(getcap "${bin_path}" 2>/dev/null || true)" == *"${req_cap}"* ]]; then
        return 0
    fi
    return 1
}

_check_required_binaries() {
    local ok=0
    local bin=""
    for bin in unshare newuidmap newgidmap; do
        if ! command -v "${bin}" >/dev/null 2>&1; then
            echo "ERROR: missing required command '${bin}' (install util-linux and shadow/uidmap)." >&2
            ok=1
        fi
    done
    local spec=""
    for spec in "newuidmap:cap_setuid" "newgidmap:cap_setgid"; do
        local name="${spec%%:*}"
        local cap="${spec#*:}"
        local bin_path=""
        bin_path=$(command -v "${name}" 2>/dev/null || true)
        if [ -n "${bin_path}" ] && ! _has_file_privilege "${bin_path}" "${cap}"; then
            echo "ERROR: '${bin_path}' lacks setuid bit or ${cap} capability (reinstall shadow/uidmap)." >&2
            ok=1
        fi
    done
    return "${ok}"
}

# Checks ONLY the first matching entry for (user || uid), matching unshare --map-auto.
# Return: 0 = valid, 1 = missing, 2 = first entry too small/malformed.
_subid_entry_status() {
    local file="${1}"
    local target_user="${2}"
    local target_uid="${3}"
    local min_count="${4:-${MIN_SUBID_COUNT}}"

    if [ ! -r "${file}" ]; then
        return 1
    fi
    awk -F: -v user="${target_user}" -v uid="${target_uid}" -v min="${min_count}" '
        /^[[:space:]]*(#|$)/ { next }
        ($1 == user || $1 == uid) {
            found = 1
            exit ($2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && ($3 + 0) >= (min + 0)) ? 0 : 2
        }
        END { if (!found) exit 1 }
    ' "${file}"
}

_find_free_subid_start() {
    awk -F: -v count="${3:-${MIN_SUBID_COUNT}}" '
        BEGIN { n = 0 }
        /^[[:space:]]*(#|$)/ { next }
        $2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ {
            s = $2 + 0; e = s + $3 - 1
            if (s <= e) { starts[n] = s; ends[n] = e; n++ }
        }
        END {
            cand = 100000
            for (t = 0; t < 60000; t++) {
                cand_end = cand + count - 1; overlap = 0
                for (i = 0; i < n; i++) {
                    if (cand <= ends[i] && cand_end >= starts[i]) { overlap = 1; break }
                }
                if (!overlap) { print cand; exit 0 }
                cand += count
            }
            exit 1
        }
    ' "${1}" "${2}"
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
    tmp=$(mktemp "$(dirname "${file}")/.matrixos-subid.XXXXXX") || return 1
    if [ -f "${file}" ]; then
        if ! cp -p -- "${file}" "${tmp}"; then
            rm -f -- "${tmp}"
            return 1
        fi
        if [ -s "${tmp}" ] && [ -n "$(tail -c 1 -- "${tmp}")" ]; then
            if ! printf '\n' >> "${tmp}"; then
                rm -f -- "${tmp}"
                return 1
            fi
        fi
    fi
    if ! printf '%s:%s:%s\n' "${target_user}" "${start}" "${count}" >> "${tmp}" || \
       ! chmod 0644 "${tmp}" || \
       ! mv -f -- "${tmp}" "${file}"; then
        rm -f -- "${tmp}"
        return 1
    fi
}

_add_subid_range() {
    local file="${1}"
    local default_path="${2}"
    local usermod_flag="${3}"
    local target_user="${4}"
    local start="${5}"
    local end="${6}"

    if [ "${file}" = "${default_path}" ] && command -v usermod >/dev/null 2>&1 && \
       usermod "${usermod_flag}" "${start}-${end}" -- "${target_user}" 2>/dev/null; then
        echo "Added ${default_path#/etc/} range ${start}-${end} for '${target_user}' via usermod."
        return 0
    fi
    _append_subid_line "${file}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}" || return 1
    echo "Added ${file} range ${start}-${end} for '${target_user}'."
}

_ensure_subid_ranges() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"
    local uid_st=0
    local gid_st=0

    _subid_entry_status "${SUBUID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || uid_st=$?
    _subid_entry_status "${SUBGID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || gid_st=$?
    if [ "${uid_st}" -eq 0 ] && [ "${gid_st}" -eq 0 ]; then
        return 0
    fi

    if [ "${uid_st}" -eq 2 ]; then
        echo "ERROR: first entry for '${target_user}' in ${SUBUID_FILE} has fewer than ${MIN_SUBID_COUNT} IDs; expand it manually." >&2
    fi
    if [ "${gid_st}" -eq 2 ]; then
        echo "ERROR: first entry for '${target_user}' in ${SUBGID_FILE} has fewer than ${MIN_SUBID_COUNT} IDs; expand it manually." >&2
    fi
    if [ "${uid_st}" -eq 2 ] || [ "${gid_st}" -eq 2 ]; then
        return 1
    fi

    if [ "${check_only}" = "1" ]; then
        if [ "${uid_st}" -ne 0 ]; then
            echo "ERROR: ${SUBUID_FILE} lacks a range of >= ${MIN_SUBID_COUNT} IDs for '${target_user}'." >&2
        fi
        if [ "${gid_st}" -ne 0 ]; then
            echo "ERROR: ${SUBGID_FILE} lacks a range of >= ${MIN_SUBID_COUNT} IDs for '${target_user}'." >&2
        fi
        return 1
    fi

    local f=""
    for f in "${SUBUID_FILE}" "${SUBGID_FILE}"; do
        if [ ! -e "${f}" ]; then
            install -m 0644 /dev/null "${f}" || return 1
        fi
    done

    local start=""
    if ! start=$(_find_free_subid_start "${SUBUID_FILE}" "${SUBGID_FILE}" "${MIN_SUBID_COUNT}") || ! [[ "${start}" =~ ^[0-9]+$ ]]; then
        echo "ERROR: failed to find a free subuid/subgid range of ${MIN_SUBID_COUNT} IDs." >&2
        return 1
    fi
    local end=$(( start + MIN_SUBID_COUNT - 1 ))

    if [ "${uid_st}" -ne 0 ]; then
        _add_subid_range "${SUBUID_FILE}" "/etc/subuid" "--add-subuids" "${target_user}" "${start}" "${end}" || return 1
    fi
    if [ "${gid_st}" -ne 0 ]; then
        _add_subid_range "${SUBGID_FILE}" "/etc/subgid" "--add-subgids" "${target_user}" "${start}" "${end}" || return 1
    fi

    if ! _subid_entry_status "${SUBUID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || \
       ! _subid_entry_status "${SUBGID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}"; then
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
    if [ -f "${dst}" ] && [ "$(cat "${dst}")" = "${content}" ]; then
        local cur_mode=""
        cur_mode=$(stat -c '%a' -- "${dst}" 2>/dev/null || true)
        if [ -n "${cur_mode}" ] && [ "${cur_mode}" != "${mode#0}" ]; then
            chmod "${mode}" -- "${dst}" || return 2
            return 0
        fi
        return 1
    fi
    local dir=""
    dir=$(dirname "${dst}")
    mkdir -p -- "${dir}" || return 2
    local tmp=""
    tmp=$(mktemp "${dir}/.matrixos-tmp.XXXXXX") || return 2
    if ! printf '%s\n' "${content}" > "${tmp}" || ! chmod "${mode}" "${tmp}" || ! mv -f -- "${tmp}" "${dst}"; then
        rm -f -- "${tmp}"
        return 2
    fi
    return 0
}

_check_or_configure_sysctls() {
    local check_only="${1}"
    local clone_file="${PROC_SYS_DIR}/kernel/unprivileged_userns_clone"
    local max_ns_file="${PROC_SYS_DIR}/user/max_user_namespaces"
    local apparmor_file="${PROC_SYS_DIR}/kernel/apparmor_restrict_unprivileged_userns"
    local ok=0
    local apply=()
    local persist=()

    if [ -r "${clone_file}" ]; then
        persist+=("kernel.unprivileged_userns_clone = 1")
        if [ "$(tr -d '[:space:]' < "${clone_file}")" = "0" ]; then
            if [ "${check_only}" = "1" ]; then
                echo "ERROR: kernel.unprivileged_userns_clone is 0." >&2
                ok=1
            else
                apply+=("kernel.unprivileged_userns_clone=1")
            fi
        fi
    fi
    if [ -r "${max_ns_file}" ]; then
        persist+=("user.max_user_namespaces = ${RECOMMENDED_USER_NAMESPACES}")
        local max_ns=""
        max_ns=$(tr -d '[:space:]' < "${max_ns_file}")
        if [[ "${max_ns}" =~ ^[0-9]+$ ]] && [ "${max_ns}" -lt "${MIN_USER_NAMESPACES}" ]; then
            if [ "${check_only}" = "1" ]; then
                echo "ERROR: user.max_user_namespaces is ${max_ns} (< ${MIN_USER_NAMESPACES})." >&2
                ok=1
            else
                apply+=("user.max_user_namespaces=${RECOMMENDED_USER_NAMESPACES}")
            fi
        fi
    fi
    if [ -r "${apparmor_file}" ] && [ "$(tr -d '[:space:]' < "${apparmor_file}")" = "1" ]; then
        echo "WARNING: kernel.apparmor_restrict_unprivileged_userns=1 is active (may block userns)." >&2
    fi

    if [ "${check_only}" != "1" ] && [ "${#apply[@]}" -gt 0 ]; then
        local content=""
        content=$(printf '%s\n' "${persist[@]}")
        local rc=0
        _write_file_if_changed "${SYSCTL_FILE}" 0644 "${content}" || rc=$?
        if [ "${rc}" -eq 0 ]; then
            echo "Wrote ${SYSCTL_FILE}."
        elif [ "${rc}" -ne 1 ]; then
            return 1
        fi
        local kv=""
        for kv in "${apply[@]}"; do
            local key="${kv%%=*}"
            local val="${kv#*=}"
            if command -v sysctl >/dev/null 2>&1; then
                sysctl -w "${kv}" >/dev/null || return 1
            else
                printf '%s\n' "${val}" > "${PROC_SYS_DIR}/${key//./\/}" || return 1
            fi
        done
    fi
    return "${ok}"
}

_warn_cgroup_controllers() {
    local ctl_file="${1}"
    local label="${2}"
    local ctrls=""
    ctrls=$(cat "${ctl_file}")
    if [[ " ${ctrls} " != *" memory "* ]]; then
        echo "WARNING: memory controller not delegated to ${label} (soft limits fallback will apply)." >&2
    elif [[ " ${ctrls} " != *" cpuset "* ]]; then
        echo "WARNING: cpuset controller not delegated to ${label} (cpu.max throttling will be used)." >&2
    fi
}

_check_direct_cgroup_delegation() {
    if [ ! -r "${SELF_CGROUP_FILE}" ]; then
        return 1
    fi
    local rel=""
    rel=$(awk -F:: '/^0::/ { sub(/^0::/, ""); print; exit }' "${SELF_CGROUP_FILE}")
    if [ -z "${rel}" ] || [ "${rel}" = "/" ]; then
        return 1
    fi
    local clean_root="${CGROUP_ROOT%/}"
    local base=""
    base=$(dirname -- "${clean_root}${rel}")
    case "${base}" in
        "${clean_root}/"*) ;;
        *) return 1 ;;
    esac
    if [ ! -w "${base}/cgroup.procs" ] || [ ! -r "${base}/cgroup.controllers" ]; then
        return 1
    fi
    _warn_cgroup_controllers "${base}/cgroup.controllers" "${base}"
}

_check_or_configure_systemd_delegation() {
    local target_uid="${2}"
    local check_only="${3}"

    if [ "${check_only}" = "1" ] && _check_direct_cgroup_delegation; then
        return 0
    fi
    if [ ! -d "${SYSTEMD_RUN_MARKER}" ]; then
        if [ "${check_only}" = "1" ]; then
            echo "WARNING: systemd not detected; rootless cgroup v2 delegation skipped (soft limits fallback will apply)." >&2
        fi
        return 0
    fi

    local cg_ctl="${CGROUP_ROOT}/user.slice/user-${target_uid}.slice/user@${target_uid}.service/cgroup.controllers"
    if [ "${check_only}" = "1" ]; then
        if [ -r "${cg_ctl}" ]; then
            _warn_cgroup_controllers "${cg_ctl}" "user@${target_uid}.service"
        else
            echo "WARNING: unable to read ${cg_ctl}; skipping cgroup v2 delegation check." >&2
        fi
        return 0
    fi

    local rc=0
    _write_file_if_changed "${SYSTEMD_DELEGATE_FILE}" 0644 $'[Service]\nDelegate=cpu cpuset io memory pids' || rc=$?
    if [ "${rc}" -eq 0 ]; then
        echo "Wrote ${SYSTEMD_DELEGATE_FILE}."
        if command -v systemctl >/dev/null 2>&1; then
            systemctl daemon-reload || return 1
            echo "Reloaded systemd daemon."
        fi
    elif [ "${rc}" -ne 1 ]; then
        return 1
    fi

    if [ -r "${cg_ctl}" ]; then
        _warn_cgroup_controllers "${cg_ctl}" "user@${target_uid}.service"
    fi
}

_user_can() {
    local mode="${1}"
    local path="${2}"
    local target_user="${3}"
    local target_uid="${4}"
    local expr='test -w "$1"'
    if [ "${mode}" = "rw" ]; then
        expr='test -r "$1" && test -w "$1"'
    fi

    if [ "$(id -u)" = "${target_uid}" ]; then
        sh -c "${expr}" _ "${path}"
    elif command -v runuser >/dev/null 2>&1; then
        runuser -u "${target_user}" -- sh -c "${expr}" _ "${path}" 2>/dev/null
    elif command -v su >/dev/null 2>&1; then
        su -s /bin/sh "${target_user}" -c "${expr}" _ "${path}" 2>/dev/null
    else
        echo "ERROR: cannot verify access to '${path}' for '${target_user}' (missing runuser/su)." >&2
        return 1
    fi
}

_check_reflink_support() {
    local probe_dir="${REFLINK_PROBE_DIR}"
    if [ -z "${probe_dir}" ]; then
        probe_dir="${MATRIXOS_DEV_DIR}"
        if [ -d "${MATRIXOS_DEV_DIR}/out" ]; then
            probe_dir="${MATRIXOS_DEV_DIR}/out"
        fi
    fi
    if [ -z "${probe_dir}" ] || [ "${probe_dir}" = "/" ] || [ ! -d "${probe_dir}" ]; then
        echo "ERROR: invalid reflink probe directory '${probe_dir}'." >&2
        return 1
    fi

    local tmp=""
    tmp=$(mktemp -d "${probe_dir}/.matrixos-reflink-check.XXXXXX") || return 1
    local rc=0
    if ! dd if=/dev/urandom of="${tmp}/src" bs=4096 count=1 status=none; then
        rm -rf -- "${tmp}"
        return 1
    fi
    cp --reflink=always -- "${tmp}/src" "${tmp}/dst" 2>/dev/null || rc=$?
    rm -rf -- "${tmp}"

    if [ "${rc}" -ne 0 ]; then
        local fs_type=""
        fs_type=$(stat -f -c '%T' -- "${probe_dir}" 2>/dev/null || echo "unknown")
        echo "ERROR: filesystem '${fs_type}' at '${probe_dir}' does not support reflinks (cp --reflink=always failed)." >&2
        echo "ERROR: use a reflink-capable filesystem (btrfs, XFS with reflink=1, or bcachefs)." >&2
        return 1
    fi
}

_check_virtualization() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"

    if [ "${TARGET_ARCH}" != "x86_64" ] && [ "${TARGET_ARCH}" != "amd64" ]; then
        return 0
    fi
    if [ ! -r "${CPUINFO_FILE}" ] || ! grep -qE '\b(vmx|svm)\b' "${CPUINFO_FILE}"; then
        echo "WARNING: CPU virtualization (vmx/svm) not exposed in ${CPUINFO_FILE}; VM tests require KVM (e.g. kvm_amd.nested=1 or Imager.ImageTests=false)." >&2
        return 0
    fi
    if [ ! -e "${KVM_DEVICE}" ]; then
        echo "WARNING: ${KVM_DEVICE} is missing despite CPU virtualization flags." >&2
        return 0
    fi
    if ! _user_can rw "${KVM_DEVICE}" "${target_user}" "${target_uid}"; then
        if [ "${check_only}" != "1" ] && getent group kvm >/dev/null 2>&1 && command -v usermod >/dev/null 2>&1; then
            if usermod -aG kvm -- "${target_user}"; then
                echo "Added '${target_user}' to group 'kvm' for ${KVM_DEVICE} (re-login to take effect)."
                return 0
            fi
        fi
        echo "WARNING: user '${target_user}' lacks read/write access to ${KVM_DEVICE}." >&2
    fi
}

_check_or_configure_workspace_dirs() {
    local target_user="${1}"
    local target_group="${2}"
    local target_uid="${3}"
    local check_only="${4}"

    if [ -z "${MATRIXOS_DEV_DIR}" ] || [ "${MATRIXOS_DEV_DIR}" = "/" ] || [ ! -e "${MATRIXOS_DEV_DIR}/.matrixos" ]; then
        echo "ERROR: MATRIXOS_DEV_DIR='${MATRIXOS_DEV_DIR}' is invalid or missing .matrixos marker." >&2
        return 1
    fi

    # Top-level dirs created and chowned non-recursively. NEVER chown -R
    # out/mounts or out/seeder/{chroots,distfiles,binpkgs} (mapped subuid files).
    local top_dirs=(
        "${MATRIXOS_DEV_DIR}/locks"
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
        for dir in "${top_dirs[@]}" "${MATRIXOS_DEV_DIR}/ostree/repo" "${MATRIXOS_DEV_DIR}/out/ostree-gpg-private"; do
            if [ -d "${dir}" ] && ! _user_can w "${dir}" "${target_user}" "${target_uid}"; then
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
        mkdir -p -- "${dir}" || return 1
        chown -h -- "${target_user}:${target_group}" "${dir}" || return 1
    done
    for dir in "${recursive_dirs[@]}"; do
        if [ -L "${dir}" ]; then
            echo "ERROR: refusing to recursively chown symlink '${dir}'." >&2
            return 1
        fi
        if [ -d "${dir}" ]; then
            chown -h -R -P -- "${target_user}:${target_group}" "${dir}" || return 1
        fi
    done
    echo "Configured workspace directory ownership for '${target_user}:${target_group}'."
}

main() {
    local check_only="0"
    local requested_user=""

    while [ "$#" -gt 0 ]; do
        case "${1}" in
            --check) check_only="1"; shift ;;
            --user)
                if [ "$#" -lt 2 ]; then
                    echo "ERROR: --user requires a username argument." >&2
                    return 1
                fi
                requested_user="${2}"; shift 2 ;;
            -h|--help) _usage; return 0 ;;
            *) echo "ERROR: unknown option '${1}'." >&2; _usage >&2; return 1 ;;
        esac
    done

    local target_user=""
    target_user=$(_resolve_target_user "${requested_user}")
    _validate_target_user "${target_user}"

    if [ "${check_only}" != "1" ] && [ "$(id -u)" != "0" ]; then
        echo "ERROR: ${0} must be run as root (use --check for verification)." >&2
        echo "Run: sudo ${0} --user ${target_user}" >&2
        return 1
    fi

    local target_uid=""
    local target_group=""
    target_uid=$(id -u -- "${target_user}")
    target_group=$(id -gn -- "${target_user}")

    local ok=0
    _check_required_binaries || ok=1
    _ensure_subid_ranges "${target_user}" "${target_uid}" "${check_only}" || ok=1
    _check_or_configure_sysctls "${check_only}" || ok=1
    _check_or_configure_systemd_delegation "${target_user}" "${target_uid}" "${check_only}" || ok=1
    _check_or_configure_workspace_dirs "${target_user}" "${target_group}" "${target_uid}" "${check_only}" || ok=1
    _check_reflink_support || ok=1
    _check_virtualization "${target_user}" "${target_uid}" "${check_only}"

    if [ "${ok}" -ne 0 ]; then
        if [ "${check_only}" = "1" ]; then
            echo "Rootless build prerequisites are missing. Run: sudo ${0} --user ${target_user}" >&2
        fi
        return 1
    fi
    if [ "${check_only}" = "1" ]; then
        echo "OK: rootless build prerequisites satisfied for '${target_user}'."
    else
        echo "OK: rootless build host setup complete for '${target_user}'."
    fi
}

main "${@}"
