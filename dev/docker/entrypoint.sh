#!/bin/bash
# entrypoint.sh - Initialize private cgroup v2 delegation, /data layout, and
# /dev/kvm access, drop permanently to the unprivileged builder user, verify
# reflinks, optionally sync matrixos.git, write 99-docker.conf, and exec CMD.
set -eu

BUILD_USER="${MATRIXOS_BUILD_USER:-builder}"
BUILD_UID="${MATRIXOS_BUILD_UID:-1000}"
BUILD_GID="${MATRIXOS_BUILD_GID:-1000}"
DATA_ROOT="${MATRIXOS_DATA_ROOT:-/data}"
REPO_DIR="${MATRIXOS_REPO_DIR:-${DATA_ROOT}/repo}"
CGROUP_ROOT="${CGROUP_ROOT:-/sys/fs/cgroup}"
KVM_DEVICE="${KVM_DEVICE:-/dev/kvm}"
GIT_SYNC="${MATRIXOS_GIT_SYNC:-true}"
GIT_REPO="${MATRIXOS_GIT_REPO:-https://github.com/lxnay/matrixos.git}"
GIT_BRANCH="${MATRIXOS_GIT_BRANCH:-main}"

_setup_cgroup_delegation() {
    local uid="${1}"
    local gid="${2}"
    local cg_root="${CGROUP_ROOT}"

    if [ ! -r "${cg_root}/cgroup.controllers" ]; then
        echo "NOTE: cgroup v2 not detected at ${cg_root}; soft resource limits will apply."
        return 0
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

_ensure_data_dirs() {
    local uid="${1}"
    local gid="${2}"
    local root="${DATA_ROOT}"

    if [ -z "${root}" ] || [ "${root}" = "/" ]; then
        echo "ERROR: refusing to manage invalid MATRIXOS_DATA_ROOT='${root}'." >&2
        return 1
    fi

    # Create and chown top-level directories non-recursively ONLY.
    # NEVER chown -R chroots, distfiles, binpkgs, or mounts because they can
    # contain mapped subuid-owned files created inside user namespaces.
    local dirs=(
        "${root}"
        "${root}/repo"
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
    local probe_dir="${DATA_ROOT}/out"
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
        echo "ERROR: mount a reflink-capable filesystem (btrfs, XFS with reflink=1, or bcachefs) at ${DATA_ROOT}." >&2
        return 1
    fi
    return 0
}

_sync_git_repo() {
    if [ "${GIT_SYNC}" != "true" ]; then
        return 0
    fi
    if [ -z "${REPO_DIR}" ] || [ "${REPO_DIR}" = "/" ]; then
        echo "ERROR: invalid MATRIXOS_REPO_DIR='${REPO_DIR}'." >&2
        return 1
    fi
    if [ -z "${GIT_REPO}" ] || [ -z "${GIT_BRANCH}" ]; then
        echo "ERROR: MATRIXOS_GIT_REPO and MATRIXOS_GIT_BRANCH must be non-empty when MATRIXOS_GIT_SYNC=true." >&2
        return 1
    fi
    if [[ "${GIT_REPO}" == -* ]] || [[ "${GIT_BRANCH}" == -* ]]; then
        echo "ERROR: MATRIXOS_GIT_REPO and MATRIXOS_GIT_BRANCH must not start with '-'." >&2
        return 1
    fi

    if [ ! -d "${REPO_DIR}/.git" ]; then
        if [ -d "${REPO_DIR}" ] && [ -n "$(ls -A -- "${REPO_DIR}")" ]; then
            echo "ERROR: ${REPO_DIR} exists and is non-empty without a .git directory; set MATRIXOS_GIT_SYNC=false or clean it." >&2
            return 1
        fi
        echo "Cloning ${GIT_REPO} (branch ${GIT_BRANCH}) into ${REPO_DIR} ..."
        git clone --branch "${GIT_BRANCH}" -- "${GIT_REPO}" "${REPO_DIR}"
        return 0
    fi

    if [ -n "$(git -C "${REPO_DIR}" status --porcelain)" ]; then
        echo "ERROR: ${REPO_DIR} has uncommitted changes; commit/stash them or set MATRIXOS_GIT_SYNC=false." >&2
        return 1
    fi
    echo "Updating ${REPO_DIR} from origin/${GIT_BRANCH} ..."
    git -C "${REPO_DIR}" fetch --prune origin
    git -C "${REPO_DIR}" checkout -- "${GIT_BRANCH}"
    git -C "${REPO_DIR}" pull --ff-only origin "${GIT_BRANCH}"
}

_write_docker_conf() {
    if [ ! -e "${REPO_DIR}/.matrixos" ]; then
        return 0
    fi
    local conf_dir="${REPO_DIR}/conf/matrixos.conf.d"
    local conf_file="${conf_dir}/99-docker.conf"
    if [ -L "${conf_file}" ]; then
        echo "ERROR: refusing to overwrite symlink '${conf_file}'." >&2
        return 1
    fi
    mkdir -p -- "${conf_dir}"
    local tmp=""
    tmp=$(mktemp "${conf_dir}/.matrixos-docker.XXXXXX")
    {
        cat << EOF
# Auto-generated by dev/docker/entrypoint.sh (gitignored local override).
[matrixOS]
ArtifactsRoot=${DATA_ROOT}/out
LogsDir=${DATA_ROOT}/logs
LocksDir=${DATA_ROOT}/locks
PrivateGitRepoPath=${DATA_ROOT}/private

[Ostree]
RepoDir=${DATA_ROOT}/ostree/repo
EOF
        if [ -n "${MATRIXOS_SEEDER_PARALLELISM:-}" ]; then
            printf '\n[Seeder]\nParallelism=%s\n' "${MATRIXOS_SEEDER_PARALLELISM}"
        fi
        if [ -n "${MATRIXOS_IMAGER_ENCRYPTION:-}" ] || [ -n "${MATRIXOS_IMAGER_TESTS:-}" ]; then
            printf '\n[Imager]\n'
            if [ -n "${MATRIXOS_IMAGER_ENCRYPTION:-}" ]; then
                printf 'Encryption=%s\n' "${MATRIXOS_IMAGER_ENCRYPTION}"
            fi
            if [ -n "${MATRIXOS_IMAGER_TESTS:-}" ]; then
                printf 'ImageTests=%s\n' "${MATRIXOS_IMAGER_TESTS}"
            fi
        fi
    } > "${tmp}"
    chmod 0644 "${tmp}"
    mv -f -- "${tmp}" "${conf_file}"
}

main() {
    if [ "$(id -u)" = "0" ]; then
        _setup_cgroup_delegation "${BUILD_UID}" "${BUILD_GID}"
        _ensure_data_dirs "${BUILD_UID}" "${BUILD_GID}"
        _align_kvm_group "${BUILD_USER}"
        exec setpriv \
            --reuid="${BUILD_UID}" \
            --regid="${BUILD_GID}" \
            --init-groups \
            --inh-caps=-all \
            -- "${0}" "${@}"
    fi

    _check_reflink_support
    _sync_git_repo
    _write_docker_conf

    cd -- "${REPO_DIR}"
    exec "${@}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
