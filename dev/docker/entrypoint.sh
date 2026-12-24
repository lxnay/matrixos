#!/bin/bash
# entrypoint.sh - Initialize private cgroup v2 delegation, workspace runtime
# dirs, and /dev/kvm access, drop permanently to the unprivileged builder user,
# verify reflinks, optionally run `git pull --ff-only`, and exec CMD.
#
# All build configuration lives strictly in conf/matrixos.conf (and
# conf/matrixos.conf.d/*.conf) inside the mounted repository at /matrixos.
set -eu

BUILD_USER="${MATRIXOS_BUILD_USER:-builder}"
BUILD_UID="${MATRIXOS_BUILD_UID:-}"
BUILD_GID="${MATRIXOS_BUILD_GID:-}"
WORKSPACE="${MATRIXOS_WORKSPACE:-/matrixos}"
CGROUP_ROOT="${CGROUP_ROOT:-/sys/fs/cgroup}"
KVM_DEVICE="${KVM_DEVICE:-/dev/kvm}"
GIT_PULL="${MATRIXOS_GIT_PULL:-false}"

_resolve_builder_ids() {
    local fallback_uid=""
    local fallback_gid=""
    fallback_uid=$(id -u -- "${BUILD_USER}" 2>/dev/null || echo "1000")
    fallback_gid=$(id -g -- "${BUILD_USER}" 2>/dev/null || echo "1000")

    # Prefer .matrixos or .git/HEAD over the top-level directory itself so a
    # stale group ID on the repo root directory does not mask the real user group
    # (e.g. host user 1000:100 matching out/seeder/binpkgs and chroots).
    local probe_path="${WORKSPACE}"
    local cand=""
    for cand in "${WORKSPACE}/.matrixos" "${WORKSPACE}/.git/HEAD" "${WORKSPACE}"; do
        if [ -e "${cand}" ]; then
            probe_path="${cand}"
            break
        fi
    done

    if [ -z "${BUILD_UID}" ] && [ -e "${probe_path}" ]; then
        local ws_uid=""
        ws_uid=$(stat -c '%u' -- "${probe_path}" 2>/dev/null || true)
        if [[ "${ws_uid}" =~ ^[0-9]+$ ]] && [ "${ws_uid}" -gt 0 ]; then
            BUILD_UID="${ws_uid}"
        else
            echo "NOTE: ${probe_path} is owned by uid ${ws_uid:-unknown}; defaulting ${BUILD_USER} uid to ${fallback_uid}."
            BUILD_UID="${fallback_uid}"
        fi
    fi
    if [ -z "${BUILD_GID}" ] && [ -e "${probe_path}" ]; then
        local ws_gid=""
        ws_gid=$(stat -c '%g' -- "${probe_path}" 2>/dev/null || true)
        if [[ "${ws_gid}" =~ ^[0-9]+$ ]] && [ "${ws_gid}" -gt 0 ]; then
            BUILD_GID="${ws_gid}"
        else
            echo "NOTE: ${probe_path} is owned by gid ${ws_gid:-unknown}; defaulting ${BUILD_USER} gid to ${fallback_gid}."
            BUILD_GID="${fallback_gid}"
        fi
    fi

    BUILD_UID="${BUILD_UID:-${fallback_uid}}"
    BUILD_GID="${BUILD_GID:-${fallback_gid}}"

    if ! [[ "${BUILD_UID}" =~ ^[0-9]+$ ]] || [ "${BUILD_UID}" -eq 0 ] || \
       ! [[ "${BUILD_GID}" =~ ^[0-9]+$ ]] || [ "${BUILD_GID}" -eq 0 ]; then
        echo "ERROR: invalid non-root BUILD_UID='${BUILD_UID}' or BUILD_GID='${BUILD_GID}'." >&2
        return 1
    fi
}

_align_builder_user() {
    local target_user="${1}"
    local target_uid="${2}"
    local target_gid="${3}"

    local cur_gid=""
    cur_gid=$(id -g -- "${target_user}")
    if [ "${cur_gid}" != "${target_gid}" ]; then
        if getent group "${target_gid}" >/dev/null 2>&1; then
            usermod -g "${target_gid}" -- "${target_user}"
        elif getent group "${target_user}" >/dev/null 2>&1; then
            groupmod -g "${target_gid}" -- "${target_user}"
        else
            groupadd -g "${target_gid}" -- "${target_user}"
            usermod -g "${target_gid}" -- "${target_user}"
        fi
    fi

    local cur_uid=""
    cur_uid=$(id -u -- "${target_user}")
    if [ "${cur_uid}" != "${target_uid}" ]; then
        if getent passwd "${target_uid}" >/dev/null 2>&1; then
            usermod -o -u "${target_uid}" -- "${target_user}"
        else
            usermod -u "${target_uid}" -- "${target_user}"
        fi
    fi

    local build_home=""
    build_home=$(getent passwd "${target_user}" | cut -d: -f6 || true)
    if [ -n "${build_home}" ] && [ "${build_home}" != "/" ] && [ -d "${build_home}" ]; then
        chown -h -R -P -- "${target_uid}:${target_gid}" "${build_home}"
    fi
}

_setup_cgroup_delegation() {
    local uid="${1}"
    local gid="${2}"
    local cg_root="${CGROUP_ROOT}"

    if [ ! -r "${cg_root}/cgroup.controllers" ]; then
        echo "NOTE: cgroup v2 not detected at ${cg_root}; soft resource limits will apply."
        return 0
    fi
    if [ ! -w "${cg_root}/cgroup.subtree_control" ] && command -v mount >/dev/null 2>&1; then
        # Docker mounts private cgroupns read-only by default; remount rw inside
        # this container's private namespace (never touches host cgroups).
        mount -o remount,rw -- "${cg_root}" 2>/dev/null || true
    fi
    if [ ! -w "${cg_root}/cgroup.subtree_control" ]; then
        echo "NOTE: ${cg_root} is read-only; soft resource limits will apply."
        return 0
    fi

    mkdir -p -- "${cg_root}/init.scope" "${cg_root}/builder.slice" "${cg_root}/builder.slice/session.scope" || return 0
    # Move current PID out of root cgroup before enabling subtree_control
    # (cgroup v2 internal-process constraint).
    if ! printf '%s\n' "$$" > "${cg_root}/init.scope/cgroup.procs" 2>/dev/null; then
        echo "NOTE: unable to move PID into ${cg_root}/init.scope; soft resource limits will apply."
        return 0
    fi

    local avail=""
    avail=$(cat "${cg_root}/cgroup.controllers")
    local ctrl=""
    for ctrl in cpu cpuset io memory pids; do
        if [[ " ${avail} " == *" ${ctrl} "* ]]; then
            printf '+%s\n' "${ctrl}" > "${cg_root}/cgroup.subtree_control" 2>/dev/null || true
        fi
    done

    # Enable controllers on builder.slice too so builder can create sibling
    # vector-seeds-<pid>-<seq>/worker-<N> sub-cgroups directly while living in
    # builder.slice/session.scope (no systemd-run required inside container).
    for ctrl in cpu cpuset io memory pids; do
        if [[ " ${avail} " == *" ${ctrl} "* ]]; then
            printf '+%s\n' "${ctrl}" > "${cg_root}/builder.slice/cgroup.subtree_control" 2>/dev/null || true
        fi
    done

    local delegate_files=(
        "${cg_root}/builder.slice"
        "${cg_root}/builder.slice/cgroup.procs"
        "${cg_root}/builder.slice/cgroup.subtree_control"
        "${cg_root}/builder.slice/cgroup.threads"
        "${cg_root}/builder.slice/session.scope"
        "${cg_root}/builder.slice/session.scope/cgroup.procs"
        "${cg_root}/builder.slice/session.scope/cgroup.threads"
    )
    local f=""
    for f in "${delegate_files[@]}"; do
        if [ -e "${f}" ]; then
            chown "${uid}:${gid}" -- "${f}" 2>/dev/null || true
        fi
    done

    if printf '%s\n' "$$" > "${cg_root}/builder.slice/session.scope/cgroup.procs" 2>/dev/null; then
        echo "Delegated cgroup v2 subtree ${cg_root}/builder.slice to ${uid}:${gid}."
    else
        echo "NOTE: unable to enter ${cg_root}/builder.slice/session.scope; soft resource limits will apply."
    fi
}

_ensure_workspace_dirs() {
    local uid="${1}"
    local gid="${2}"
    local root="${WORKSPACE}"

    if [ -z "${root}" ] || [ "${root}" = "/" ]; then
        echo "ERROR: refusing to manage invalid MATRIXOS_WORKSPACE='${root}'." >&2
        return 1
    fi
    if [ ! -e "${root}/.matrixos" ]; then
        echo "ERROR: ${root} does not contain a .matrixos marker file." >&2
        return 1
    fi

    # Create and chown top-level runtime directories non-recursively ONLY.
    # NEVER touch .git/ or private/, and NEVER chown -R chroots, distfiles,
    # binpkgs, or mounts because they can contain mapped subuid-owned files.
    local dirs=(
        "${root}/out"
        "${root}/out/images"
        "${root}/out/mounts"
        "${root}/out/seeder"
        "${root}/out/seeder/downloads"
        "${root}/out/seeder/distfiles"
        "${root}/out/seeder/binpkgs"
        "${root}/out/seeder/repos"
        "${root}/out/seeder/gpg-keys"
        "${root}/out/seeder/chroots"
        "${root}/ostree"
        "${root}/locks"
        "${root}/locks/seeder"
        "${root}/locks/releaser"
        "${root}/locks/imager"
        "${root}/logs"
    )
    local dir=""
    for dir in "${dirs[@]}"; do
        if [ -L "${dir}" ]; then
            echo "ERROR: refusing to chown symlink '${dir}'." >&2
            return 1
        fi
        mkdir -p -- "${dir}"
        chown -h -- "${uid}:${gid}" "${dir}"
    done
}

_align_kvm_group() {
    local target_user="${1}"
    if [ ! -e "${KVM_DEVICE}" ]; then
        return 0
    fi
    local kvm_gid=""
    kvm_gid=$(stat -c '%g' -- "${KVM_DEVICE}" 2>/dev/null || true)
    if ! [[ "${kvm_gid}" =~ ^[0-9]+$ ]] || [ "${kvm_gid}" -eq 0 ]; then
        return 0
    fi
    local existing_group=""
    existing_group=$(getent group "${kvm_gid}" | cut -d: -f1 || true)
    if [ -z "${existing_group}" ]; then
        if getent group kvm >/dev/null 2>&1; then
            groupmod -g "${kvm_gid}" kvm
        else
            groupadd -g "${kvm_gid}" kvm
        fi
        existing_group="kvm"
    fi
    usermod -aG "${existing_group}" -- "${target_user}"
}

_check_reflink_support() {
    local probe_dir="${WORKSPACE}/out"
    if [ -z "${probe_dir}" ] || [ "${probe_dir}" = "/" ] || [ ! -d "${probe_dir}" ]; then
        echo "ERROR: reflink probe directory '${probe_dir}' does not exist." >&2
        return 1
    fi
    local probe_tmp=""
    probe_tmp=$(mktemp -d "${probe_dir}/.matrixos-reflink-check.XXXXXX")
    local rc=0
    if ! dd if=/dev/urandom of="${probe_tmp}/src" bs=4096 count=1 status=none; then
        rm -rf -- "${probe_tmp}"
        echo "ERROR: failed to write reflink probe file in '${probe_dir}'." >&2
        return 1
    fi
    cp --reflink=always -- "${probe_tmp}/src" "${probe_tmp}/dst" 2>/dev/null || rc=$?
    rm -rf -- "${probe_tmp}"

    if [ "${rc}" -ne 0 ]; then
        local fs_type="unknown"
        fs_type=$(stat -f -c '%T' -- "${probe_dir}" 2>/dev/null || echo "unknown")
        echo "ERROR: filesystem '${fs_type}' at '${probe_dir}' does not support reflinks (cp --reflink=always failed)." >&2
        echo "ERROR: keep the repository on a reflink-capable filesystem (btrfs, XFS with reflink=1, or bcachefs)." >&2
        return 1
    fi
    return 0
}

_maybe_git_pull() {
    if [ "${GIT_PULL}" != "true" ]; then
        return 0
    fi
    if [ ! -d "${WORKSPACE}/.git" ]; then
        echo "ERROR: MATRIXOS_GIT_PULL=true but ${WORKSPACE}/.git does not exist." >&2
        return 1
    fi
    if [ -n "$(git -C "${WORKSPACE}" status --porcelain)" ]; then
        echo "ERROR: ${WORKSPACE} has uncommitted changes; commit/stash them or set MATRIXOS_GIT_PULL=false." >&2
        return 1
    fi
    echo "Updating ${WORKSPACE} via git pull --ff-only ..."
    git -C "${WORKSPACE}" pull --ff-only
}

main() {
    if [ "$(id -u)" = "0" ]; then
        _resolve_builder_ids
        _align_builder_user "${BUILD_USER}" "${BUILD_UID}" "${BUILD_GID}"
        _setup_cgroup_delegation "${BUILD_UID}" "${BUILD_GID}"
        _ensure_workspace_dirs "${BUILD_UID}" "${BUILD_GID}"
        _align_kvm_group "${BUILD_USER}"
        local build_home=""
        build_home=$(getent passwd "${BUILD_USER}" | cut -d: -f6 || true)
        if [ -z "${build_home}" ]; then
            build_home="/home/${BUILD_USER}"
        fi
        exec env HOME="${build_home}" USER="${BUILD_USER}" LOGNAME="${BUILD_USER}" \
            setpriv \
            --reuid="${BUILD_UID}" \
            --regid="${BUILD_GID}" \
            --init-groups \
            --inh-caps=-all \
            -- "${0}" "${@}"
    fi

    _check_reflink_support
    _maybe_git_pull

    cd -- "${WORKSPACE}"
    exec "${@}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
