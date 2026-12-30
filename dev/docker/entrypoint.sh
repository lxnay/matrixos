#!/bin/bash
# entrypoint.sh - Match container builder UID/GID to /matrixos, delegate private
# cgroup v2 builder.slice/session.scope, align /dev/kvm group, and drop to builder
# with zero effective/permitted/inheritable caps and CapBnd locked to SETUID/SETGID
# (--bounding-set=-all,+setuid,+setgid) before exec'ing CMD.
set -eu

BUILD_USER="builder"
BUILD_UID="${BUILD_UID:-}"
BUILD_GID="${BUILD_GID:-}"
WORKSPACE="${WORKSPACE:-/matrixos}"
CGROUP_ROOT="${CGROUP_ROOT:-/sys/fs/cgroup}"
KVM_DEVICE="${KVM_DEVICE:-/dev/kvm}"

_resolve_builder_ids() {
    local probe="${WORKSPACE}"
    local cand=""
    for cand in "${WORKSPACE}/.matrixos" "${WORKSPACE}/.git/HEAD" "${WORKSPACE}"; do
        if [ -e "${cand}" ]; then
            probe="${cand}"
            break
        fi
    done

    if [ -z "${BUILD_UID}" ] && [ -e "${probe}" ]; then
        BUILD_UID=$(stat -c '%u' -- "${probe}" 2>/dev/null || true)
    fi
    if [ -z "${BUILD_GID}" ] && [ -e "${probe}" ]; then
        BUILD_GID=$(stat -c '%g' -- "${probe}" 2>/dev/null || true)
    fi

    if ! [[ "${BUILD_UID:-}" =~ ^[0-9]+$ ]] || [ "${BUILD_UID}" -eq 0 ]; then
        BUILD_UID="1000"
    fi
    if ! [[ "${BUILD_GID:-}" =~ ^[0-9]+$ ]] || [ "${BUILD_GID}" -eq 0 ]; then
        BUILD_GID="1000"
    fi
}

_align_builder_user() {
    local uid="${1}"
    local gid="${2}"

    if [ "$(id -g -- "${BUILD_USER}")" != "${gid}" ]; then
        if getent group "${gid}" >/dev/null 2>&1; then
            usermod -g "${gid}" -- "${BUILD_USER}"
        elif getent group "${BUILD_USER}" >/dev/null 2>&1; then
            groupmod -g "${gid}" -- "${BUILD_USER}"
        else
            groupadd -g "${gid}" -- "${BUILD_USER}"
            usermod -g "${gid}" -- "${BUILD_USER}"
        fi
    fi

    if [ "$(id -u -- "${BUILD_USER}")" != "${uid}" ]; then
        if getent passwd "${uid}" >/dev/null 2>&1; then
            usermod -o -u "${uid}" -- "${BUILD_USER}"
        else
            usermod -u "${uid}" -- "${BUILD_USER}"
        fi
    fi

    mkdir -p -- "/home/${BUILD_USER}"
    if [ "$(stat -c '%u:%g' -- "/home/${BUILD_USER}")" != "${uid}:${gid}" ]; then
        chown -h -R -P -- "${uid}:${gid}" "/home/${BUILD_USER}"
    fi
}

_setup_cgroup_delegation() {
    local uid="${1}"
    local gid="${2}"
    local root="${CGROUP_ROOT}"

    if [ ! -r "${root}/cgroup.controllers" ]; then
        echo "NOTE: cgroup v2 not detected at ${root}; soft resource limits will apply."
        return 0
    fi
    if [ ! -w "${root}/cgroup.subtree_control" ] && command -v mount >/dev/null 2>&1; then
        mount -o remount,rw -- "${root}" 2>/dev/null || true
    fi
    if [ ! -w "${root}/cgroup.subtree_control" ]; then
        echo "NOTE: ${root} is read-only; soft resource limits will apply."
        return 0
    fi

    if ! mkdir -p -- "${root}/init.scope" "${root}/builder.slice/session.scope"; then
        echo "NOTE: cannot create cgroup directories under ${root}; soft resource limits will apply."
        return 0
    fi
    if ! printf '%s\n' "$$" > "${root}/init.scope/cgroup.procs" 2>/dev/null; then
        echo "NOTE: cannot move PID into ${root}/init.scope; soft resource limits will apply."
        return 0
    fi

    local avail=""
    avail=$(cat "${root}/cgroup.controllers")
    local ctrl=""
    for ctrl in cpu cpuset io memory pids; do
        if [[ " ${avail} " == *" ${ctrl} "* ]]; then
            printf '+%s\n' "${ctrl}" > "${root}/cgroup.subtree_control" 2>/dev/null || true
            printf '+%s\n' "${ctrl}" > "${root}/builder.slice/cgroup.subtree_control" 2>/dev/null || true
        fi
    done

    if ! printf '%s\n' "$$" > "${root}/builder.slice/session.scope/cgroup.procs" 2>/dev/null; then
        echo "NOTE: cannot move PID into ${root}/builder.slice/session.scope; soft resource limits will apply."
        return 0
    fi

    local f=""
    local chown_ok=true
    for f in \
        "${root}/builder.slice" \
        "${root}/builder.slice/cgroup.procs" \
        "${root}/builder.slice/cgroup.subtree_control" \
        "${root}/builder.slice/cgroup.threads" \
        "${root}/builder.slice/session.scope" \
        "${root}/builder.slice/session.scope/cgroup.procs" \
        "${root}/builder.slice/session.scope/cgroup.threads"; do
        if [ -e "${f}" ]; then
            if ! chown "${uid}:${gid}" -- "${f}" 2>/dev/null; then
                if [ "${f}" = "${root}/builder.slice" ] || [ "${f}" = "${root}/builder.slice/cgroup.procs" ]; then
                    chown_ok=false
                fi
            fi
        fi
    done

    if [ "${chown_ok}" = true ]; then
        echo "Delegated cgroup v2 subtree ${root}/builder.slice to ${uid}:${gid}."
    else
        echo "NOTE: failed to chown ${root}/builder.slice for ${uid}:${gid}; soft resource limits will apply."
    fi
}

_align_kvm_group() {
    if [ ! -e "${KVM_DEVICE}" ]; then
        return 0
    fi
    local kvm_gid=""
    kvm_gid=$(stat -c '%g' -- "${KVM_DEVICE}" 2>/dev/null || true)
    if ! [[ "${kvm_gid}" =~ ^[0-9]+$ ]] || [ "${kvm_gid}" -eq 0 ]; then
        return 0
    fi
    local grp=""
    grp=$(getent group "${kvm_gid}" | cut -d: -f1 || true)
    if [ -z "${grp}" ]; then
        if getent group kvm >/dev/null 2>&1; then
            groupmod -g "${kvm_gid}" kvm
        else
            groupadd -g "${kvm_gid}" kvm
        fi
        grp="kvm"
    fi
    usermod -aG "${grp}" -- "${BUILD_USER}"
}

main() {
    cd -- "${WORKSPACE}"
    if [ "$(id -u)" = "0" ]; then
        _resolve_builder_ids
        _align_builder_user "${BUILD_UID}" "${BUILD_GID}"
        _setup_cgroup_delegation "${BUILD_UID}" "${BUILD_GID}"
        _align_kvm_group
        exec env HOME="/home/${BUILD_USER}" USER="${BUILD_USER}" LOGNAME="${BUILD_USER}" \
            setpriv \
            --reuid="${BUILD_UID}" \
            --regid="${BUILD_GID}" \
            --init-groups \
            --inh-caps=-all \
            --bounding-set=-all,+setuid,+setgid \
            -- "${@}"
    fi
    exec "${@}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
