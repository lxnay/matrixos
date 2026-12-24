#!/bin/bash
# install.sh - Idempotent one-time host setup for rootless matrixOS builds.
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
Usage: dev/install.sh [options]

Idempotent one-time host setup for rootless matrixOS builds.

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
    if ! [[ "${target_user}" =~ ^[a-zA-Z0-9_][a-zA-Z0-9._-]*$ ]]; then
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
    if command -v getcap >/dev/null 2>&1; then
        local caps=""
        caps=$(getcap "${bin_path}" 2>/dev/null || true)
        if [[ "${caps}" == *"${req_cap}"* ]]; then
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
    local spec=""
    for spec in "newuidmap:cap_setuid" "newgidmap:cap_setgid"; do
        local bin="${spec%%:*}"
        local req_cap="${spec#*:}"
        local bin_path=""
        bin_path=$(command -v "${bin}" 2>/dev/null || true)
        if [ -n "${bin_path}" ] && ! _has_file_privilege "${bin_path}" "${req_cap}"; then
            echo "ERROR: '${bin_path}' lacks setuid bit or ${req_cap} file capability." >&2
            echo "Reinstall shadow/uidmap so rootless multi-UID mapping can work." >&2
            ok=1
        fi
    done
    return "${ok}"
}

# Checks ONLY the first matching entry for (user || uid), matching
# util-linux `unshare --user --map-auto` semantics.
# Return codes: 0 = valid, 1 = missing, 2 = first entry too small/malformed.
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
            if ($2 ~ /^[0-9]+$/ && $3 ~ /^[0-9]+$/ && ($3 + 0) >= (min + 0)) {
                status = 0
            } else {
                status = 2
            }
            found = 1
            exit status
        }
        END { if (!found) exit 1 }
    ' "${file}"
}

_has_valid_subid_range() {
    _subid_entry_status "${@}"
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
    tmp=$(mktemp "$(dirname "${file}")/.matrixos-subid.XXXXXX") || return 1
    if [ -f "${file}" ]; then
        if ! cp -p -- "${file}" "${tmp}"; then
            rm -f -- "${tmp}"
            return 1
        fi
        # Ensure existing non-empty file ends with a newline before appending.
        if [ -s "${tmp}" ]; then
            local last_byte=""
            last_byte=$(tail -c 1 -- "${tmp}" | od -An -tx1 | tr -d '[:space:]')
            if [ "${last_byte}" != "0a" ]; then
                if ! printf '\n' >> "${tmp}"; then
                    rm -f -- "${tmp}"
                    return 1
                fi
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

_ensure_subid_ranges() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"

    local uid_status=0
    local gid_status=0
    _subid_entry_status "${SUBUID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || uid_status=$?
    _subid_entry_status "${SUBGID_FILE}" "${target_user}" "${target_uid}" "${MIN_SUBID_COUNT}" || gid_status=$?

    local need_uid=0
    local need_gid=0
    if [ "${uid_status}" -ne 0 ]; then
        need_uid=1
    fi
    if [ "${gid_status}" -ne 0 ]; then
        need_gid=1
    fi

    if [ "${need_uid}" -eq 0 ] && [ "${need_gid}" -eq 0 ]; then
        return 0
    fi

    if [ "${uid_status}" -eq 2 ] || [ "${gid_status}" -eq 2 ]; then
        if [ "${uid_status}" -eq 2 ]; then
            echo "ERROR: first entry for '${target_user}' in ${SUBUID_FILE} has fewer than ${MIN_SUBID_COUNT} IDs (unshare --map-auto only uses the first entry); expand or replace it manually." >&2
        fi
        if [ "${gid_status}" -eq 2 ]; then
            echo "ERROR: first entry for '${target_user}' in ${SUBGID_FILE} has fewer than ${MIN_SUBID_COUNT} IDs (unshare --map-auto only uses the first entry); expand or replace it manually." >&2
        fi
        return 1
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
        if ! install -m 0644 /dev/null "${SUBUID_FILE}"; then
            return 1
        fi
    fi
    if [ ! -e "${SUBGID_FILE}" ]; then
        if ! install -m 0644 /dev/null "${SUBGID_FILE}"; then
            return 1
        fi
    fi

    local start=""
    if ! start=$(_find_free_subid_start "${SUBUID_FILE}" "${SUBGID_FILE}" "${MIN_SUBID_COUNT}") || ! [[ "${start}" =~ ^[0-9]+$ ]]; then
        echo "ERROR: failed to find a free subuid/subgid range of ${MIN_SUBID_COUNT} IDs." >&2
        return 1
    fi
    local end=$(( start + MIN_SUBID_COUNT - 1 ))

    if [ "${need_uid}" -eq 1 ] && [ "${need_gid}" -eq 1 ] && \
       [ "${SUBUID_FILE}" = "/etc/subuid" ] && [ "${SUBGID_FILE}" = "/etc/subgid" ] && \
       command -v usermod >/dev/null 2>&1; then
        if usermod --add-subuids "${start}-${end}" --add-subgids "${start}-${end}" -- "${target_user}" 2>/dev/null; then
            echo "Added subuid/subgid range ${start}-${end} for '${target_user}' via usermod."
        else
            _append_subid_line "${SUBUID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}" || return 1
            _append_subid_line "${SUBGID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}" || return 1
            echo "Added subuid/subgid range ${start}-${end} for '${target_user}'."
        fi
    else
        if [ "${need_uid}" -eq 1 ]; then
            if [ "${SUBUID_FILE}" = "/etc/subuid" ] && command -v usermod >/dev/null 2>&1 && \
               usermod --add-subuids "${start}-${end}" -- "${target_user}" 2>/dev/null; then
                echo "Added subuid range ${start}-${end} for '${target_user}' via usermod."
            else
                _append_subid_line "${SUBUID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}" || return 1
                echo "Added subuid range ${start}-${end} for '${target_user}'."
            fi
        fi
        if [ "${need_gid}" -eq 1 ]; then
            if [ "${SUBGID_FILE}" = "/etc/subgid" ] && command -v usermod >/dev/null 2>&1 && \
               usermod --add-subgids "${start}-${end}" -- "${target_user}" 2>/dev/null; then
                echo "Added subgid range ${start}-${end} for '${target_user}' via usermod."
            else
                _append_subid_line "${SUBGID_FILE}" "${target_user}" "${start}" "${MIN_SUBID_COUNT}" || return 1
                echo "Added subgid range ${start}-${end} for '${target_user}'."
            fi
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
            local cur_mode=""
            cur_mode=$(stat -c '%a' -- "${dst}" 2>/dev/null || true)
            local want_mode="${mode#0}"
            if [ -n "${cur_mode}" ] && [ "${cur_mode}" != "${want_mode}" ]; then
                chmod "${mode}" -- "${dst}" || return 2
                return 0
            fi
            return 1
        fi
    fi
    local dir=""
    dir=$(dirname "${dst}")
    mkdir -p -- "${dir}" || return 2
    local tmp=""
    tmp=$(mktemp "${dir}/.matrixos-tmp.XXXXXX") || return 2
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
    local apply_lines=()
    local persist_lines=()

    if [ -r "${clone_sysctl}" ]; then
        local val=""
        val=$(tr -d '[:space:]' < "${clone_sysctl}")
        if [ "${val}" = "0" ]; then
            if [ "${check_only}" = "1" ]; then
                echo "ERROR: kernel.unprivileged_userns_clone is 0 (unprivileged user namespaces disabled)." >&2
                ok=1
            else
                apply_lines+=("kernel.unprivileged_userns_clone = 1")
                persist_lines+=("kernel.unprivileged_userns_clone = 1")
            fi
        elif [ "${check_only}" != "1" ]; then
            persist_lines+=("kernel.unprivileged_userns_clone = 1")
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
                apply_lines+=("user.max_user_namespaces = ${RECOMMENDED_USER_NAMESPACES}")
                persist_lines+=("user.max_user_namespaces = ${RECOMMENDED_USER_NAMESPACES}")
            fi
        elif [ "${check_only}" != "1" ]; then
            persist_lines+=("user.max_user_namespaces = ${RECOMMENDED_USER_NAMESPACES}")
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

    if [ "${check_only}" != "1" ] && [ "${#apply_lines[@]}" -gt 0 ]; then
        local content=""
        content=$(printf '%s\n' "${persist_lines[@]}")
        local wf_rc=0
        _write_file_if_changed "${SYSCTL_FILE}" 0644 "${content}" || wf_rc=$?
        if [ "${wf_rc}" -eq 0 ]; then
            echo "Wrote ${SYSCTL_FILE}."
        elif [ "${wf_rc}" -ne 1 ]; then
            return 1
        fi
        if command -v sysctl >/dev/null 2>&1; then
            local entry=""
            for entry in "${apply_lines[@]}"; do
                local key="${entry%% =*}"
                local value="${entry#*= }"
                if ! sysctl -w "${key}=${value}" >/dev/null; then
                    echo "ERROR: sysctl -w ${key}=${value} failed." >&2
                    return 1
                fi
            done
        else
            local entry=""
            for entry in "${apply_lines[@]}"; do
                local key="${entry%% =*}"
                local value="${entry#*= }"
                local proc_path="${PROC_SYS_DIR}/${key//./\/}"
                if ! printf '%s\n' "${value}" > "${proc_path}"; then
                    echo "ERROR: failed to apply ${key}=${value} (sysctl not installed and write to ${proc_path} failed)." >&2
                    return 1
                fi
            done
        fi
    fi

    return "${ok}"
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
    local caller_dir="${clean_root}${rel}"
    local delegated_base=""
    delegated_base=$(dirname -- "${caller_dir}")
    if [ -z "${delegated_base}" ] || [ "${delegated_base}" = "/" ] || [ "${delegated_base}" = "${clean_root}" ]; then
        return 1
    fi
    case "${delegated_base}" in
        "${clean_root}/"*) ;;
        *) return 1 ;;
    esac
    if [ ! -w "${delegated_base}/cgroup.procs" ] || [ ! -r "${delegated_base}/cgroup.controllers" ]; then
        return 1
    fi
    local ctrls=""
    ctrls=$(cat "${delegated_base}/cgroup.controllers")
    if [[ " ${ctrls} " != *" memory "* ]]; then
        echo "WARNING: memory controller not delegated to ${delegated_base} (soft limits fallback will apply)." >&2
    elif [[ " ${ctrls} " != *" cpuset "* ]]; then
        echo "WARNING: cpuset controller not delegated to ${delegated_base} (cpu.max throttling will be used)." >&2
    fi
    return 0
}

_check_or_configure_systemd_delegation() {
    local target_user="${1}"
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
            local ctrls=""
            ctrls=$(cat "${cg_ctl}")
            if [[ " ${ctrls} " != *" memory "* ]]; then
                echo "WARNING: memory controller not delegated to user@${target_uid}.service (soft limits fallback will apply)." >&2
            elif [[ " ${ctrls} " != *" cpuset "* ]]; then
                echo "WARNING: cpuset controller not delegated to user@${target_uid}.service (cpu.max throttling will be used)." >&2
            fi
        else
            echo "WARNING: unable to read ${cg_ctl}; skipping cgroup v2 delegation check." >&2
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
            if ! systemctl daemon-reload; then
                echo "ERROR: systemctl daemon-reload failed." >&2
                return 1
            fi
            echo "Reloaded systemd daemon."
        fi
    elif [ "${wf_rc}" -ne 1 ]; then
        return 1
    fi

    if [ -r "${cg_ctl}" ]; then
        local ctrls=""
        ctrls=$(cat "${cg_ctl}")
        if [[ " ${ctrls} " != *" memory "* ]]; then
            echo "NOTE: user@${target_uid}.service does not yet have memory delegated (${ctrls})."
            echo "NOTE: soft resource limits will apply until you re-login."
        elif [[ " ${ctrls} " != *" cpuset "* ]]; then
            echo "NOTE: user@${target_uid}.service does not yet have cpuset delegated (${ctrls})."
            echo "NOTE: cpu.max throttling works immediately; re-login to activate cpuset."
        fi
    fi
}

_is_dir_writable_by_user() {
    local dir="${1}"
    local target_user="${2}"
    local target_uid="${3}"
    if [ "$(id -u)" = "${target_uid}" ]; then
        [ -w "${dir}" ]
        return $?
    fi
    if command -v runuser >/dev/null 2>&1; then
        runuser -u "${target_user}" -- test -w "${dir}" 2>/dev/null
        return $?
    fi
    if command -v su >/dev/null 2>&1; then
        su -s /bin/sh "${target_user}" -c 'test -w "$1"' _ "${dir}" 2>/dev/null
        return $?
    fi
    echo "ERROR: cannot verify writability of '${dir}' for '${target_user}' (missing runuser/su)." >&2
    return 1
}

_is_path_rw_by_user() {
    local path="${1}"
    local target_user="${2}"
    local target_uid="${3}"
    if [ "$(id -u)" = "${target_uid}" ]; then
        [ -r "${path}" ] && [ -w "${path}" ]
        return $?
    fi
    if command -v runuser >/dev/null 2>&1; then
        runuser -u "${target_user}" -- sh -c 'test -r "$1" && test -w "$1"' _ "${path}" 2>/dev/null
        return $?
    fi
    if command -v su >/dev/null 2>&1; then
        su -s /bin/sh "${target_user}" -c 'test -r "$1" && test -w "$1"' _ "${path}" 2>/dev/null
        return $?
    fi
    return 1
}

_check_reflink_support() {
    local probe_dir="${REFLINK_PROBE_DIR}"
    if [ -z "${probe_dir}" ]; then
        if [ -d "${MATRIXOS_DEV_DIR}/out" ]; then
            probe_dir="${MATRIXOS_DEV_DIR}/out"
        else
            probe_dir="${MATRIXOS_DEV_DIR}"
        fi
    fi

    if [ -z "${probe_dir}" ] || [ "${probe_dir}" = "/" ] || [ ! -d "${probe_dir}" ]; then
        echo "ERROR: invalid reflink probe directory '${probe_dir}'." >&2
        return 1
    fi

    local probe_tmp=""
    if ! probe_tmp=$(mktemp -d "${probe_dir}/.matrixos-reflink-check.XXXXXX"); then
        echo "ERROR: failed to create temporary reflink probe directory under '${probe_dir}'." >&2
        return 1
    fi

    local rc=0
    if ! dd if=/dev/urandom of="${probe_tmp}/src" bs=4096 count=1 status=none; then
        rm -rf -- "${probe_tmp}"
        echo "ERROR: failed to write reflink probe file under '${probe_dir}'." >&2
        return 1
    fi
    cp --reflink=always -- "${probe_tmp}/src" "${probe_tmp}/dst" 2>/dev/null || rc=$?
    rm -rf -- "${probe_tmp}"

    if [ "${rc}" -ne 0 ]; then
        local fs_type="unknown"
        fs_type=$(stat -f -c '%T' -- "${probe_dir}" 2>/dev/null || echo "unknown")
        echo "ERROR: filesystem '${fs_type}' at '${probe_dir}' does not support reflinks (cp --reflink=always failed)." >&2
        echo "ERROR: matrixOS rootless builds require a reflink-capable filesystem such as btrfs, XFS (formatted with reflink=1), or bcachefs." >&2
        echo "ERROR: move your workspace or configure matrixOS.ArtifactsRoot (and Ostree.RepoDir) onto a reflink-capable filesystem." >&2
        return 1
    fi
    return 0
}

_check_virtualization() {
    local target_user="${1}"
    local target_uid="${2}"
    local check_only="${3}"

    if [ "${TARGET_ARCH}" != "x86_64" ] && [ "${TARGET_ARCH}" != "amd64" ]; then
        return 0
    fi

    if [ ! -r "${CPUINFO_FILE}" ] || ! grep -qE '\b(vmx|svm)\b' "${CPUINFO_FILE}"; then
        echo "WARNING: CPU hardware virtualization (vmx/svm) is not exposed in ${CPUINFO_FILE}." >&2
        echo "WARNING: VM smoke tests (vector dev vm / Imager.ImageTests=true) will fail without KVM." >&2
        echo "WARNING: On a VM host (nested virt), enable kvm_amd.nested=1 (AMD Ryzen) or kvm_intel.nested=1 (Intel) and use host-passthrough/-cpu host on the L0 hypervisor." >&2
        echo "WARNING: Seeder, Releaser, and Imager builds still work with Imager.ImageTests=false." >&2
        return 0
    fi

    if [ ! -e "${KVM_DEVICE}" ]; then
        echo "WARNING: ${KVM_DEVICE} is missing despite CPU virtualization flags." >&2
        echo "WARNING: load kvm_amd/kvm_intel on the host (and pass --device /dev/kvm in Docker) to enable VM smoke tests." >&2
        return 0
    fi

    if ! _is_path_rw_by_user "${KVM_DEVICE}" "${target_user}" "${target_uid}"; then
        if [ "${check_only}" != "1" ] && command -v getent >/dev/null 2>&1 && getent group kvm >/dev/null 2>&1 && command -v usermod >/dev/null 2>&1; then
            if usermod -aG kvm -- "${target_user}"; then
                echo "Added '${target_user}' to group 'kvm' for ${KVM_DEVICE} access (re-login to take effect)."
                return 0
            fi
        fi
        echo "WARNING: user '${target_user}' lacks read/write access to ${KVM_DEVICE}." >&2
        echo "WARNING: run 'sudo ${0} --user ${target_user}' (or 'sudo usermod -aG kvm ${target_user}' and re-login) for VM smoke tests." >&2
    fi
    return 0
}

_validate_workspace_root() {
    if [ -z "${MATRIXOS_DEV_DIR}" ] || [ "${MATRIXOS_DEV_DIR}" = "/" ]; then
        echo "ERROR: refusing to operate on invalid MATRIXOS_DEV_DIR='${MATRIXOS_DEV_DIR}'." >&2
        return 1
    fi
    if [ ! -e "${MATRIXOS_DEV_DIR}/.matrixos" ]; then
        echo "ERROR: MATRIXOS_DEV_DIR='${MATRIXOS_DEV_DIR}' does not contain a .matrixos marker file." >&2
        return 1
    fi
}

_check_or_configure_workspace_dirs() {
    local target_user="${1}"
    local target_group="${2}"
    local target_uid="${3}"
    local check_only="${4}"

    if ! _validate_workspace_root; then
        return 1
    fi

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
            if [ -d "${dir}" ] && ! _is_dir_writable_by_user "${dir}" "${target_user}" "${target_uid}"; then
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
        if ! mkdir -p -- "${dir}"; then
            echo "ERROR: failed to create directory '${dir}'." >&2
            return 1
        fi
        if ! chown -h -- "${target_user}:${target_group}" "${dir}"; then
            echo "ERROR: failed to chown '${dir}' to '${target_user}:${target_group}'." >&2
            return 1
        fi
    done
    for dir in "${recursive_dirs[@]}"; do
        if [ -L "${dir}" ]; then
            echo "ERROR: refusing to recursively chown symlink '${dir}'." >&2
            return 1
        fi
        if [ -d "${dir}" ]; then
            if ! chown -h -R -P -- "${target_user}:${target_group}" "${dir}"; then
                echo "ERROR: failed to recursively chown '${dir}' to '${target_user}:${target_group}'." >&2
                return 1
            fi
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
    if ! _check_or_configure_workspace_dirs "${target_user}" "${target_group}" "${target_uid}" "${check_only}"; then
        ok=1
    fi
    if ! _check_reflink_support; then
        ok=1
    fi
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
