#!/bin/bash
# stage0-init.sh - PID 1 runner inside the Stage 0 matrixOS builder MicroVM.
set -eu

export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export HOME=/root
export LANG=C.UTF-8

CFG_DIR=/mnt/host-cfg
OUT_DIR=/mnt/host-out
REPO_SHARE=/mnt/host-repo
PRIV_SHARE=/mnt/host-priv
WORKSPACE=/workspace
MATRIXOS_DIR="${WORKSPACE}/matrixos"

# Parsed run.env values (strict allowlist; never sourced/evaled).
ACTION=""
SUBCMD="all"
ONLY_SEEDERS=""
RESUME="false"
FORCE_RELEASE="false"
FORCE_IMAGES="false"
SKIP_IMAGES="false"
VERBOSE="false"
GIT_REPO=""
GIT_BRANCH=""

_log() {
    echo "[stage0] ${*}"
}

_die() {
    echo "[stage0] ERROR: ${*}" >&2
    exit 1
}

_poweroff() {
    sync || true
    if command -v poweroff >/dev/null 2>&1; then
        poweroff -f || true
    fi
    if [[ -w /proc/sysrq-trigger ]]; then
        echo o > /proc/sysrq-trigger || true
    fi
    # Pure bash builtin wait so we never read from squashfs after device_shutdown().
    while true; do
        read -r -t 1 _ < /dev/null || true
    done
}

_cleanup_and_exit() {
    local rc="${?}"
    trap - EXIT
    echo "__MATRIXOS_STAGE0_EXIT=${rc}__"
    cd / || true
    # Remove any injected drop-in (may contain EncryptionKey) before unmounting.
    rm -f -- "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf" 2>/dev/null || true
    sync || true
    local mp=""
    for mp in "${MATRIXOS_DIR}/private" "${WORKSPACE}" "${OUT_DIR}"; do
        if mountpoint -q "${mp}" 2>/dev/null; then
            if ! umount "${mp}" 2>/dev/null && [[ "${mp}" == "${WORKSPACE}" ]]; then
                mount -o remount,ro "${mp}" 2>/dev/null || true
            fi
        fi
    done
    sync || true
    _poweroff
}

_mount_base_fs() {
    mkdir -p /proc /sys /dev /dev/pts /dev/shm /run /tmp
    mountpoint -q /proc 2>/dev/null || mount -t proc proc /proc
    mountpoint -q /sys 2>/dev/null || mount -t sysfs sysfs /sys
    mountpoint -q /dev 2>/dev/null || mount -t devtmpfs devtmpfs /dev
    mountpoint -q /dev/pts 2>/dev/null || mount -t devpts -o gid=5,mode=620 devpts /dev/pts
    mountpoint -q /dev/shm 2>/dev/null || mount -t tmpfs -o mode=1777 tmpfs /dev/shm
    mountpoint -q /run 2>/dev/null || mount -t tmpfs -o mode=0755 tmpfs /run
    chmod 1777 /tmp || true
}

_setup_cgroups() {
    mkdir -p /sys/fs/cgroup
    if ! mountpoint -q /sys/fs/cgroup 2>/dev/null; then
        mount -t cgroup2 none /sys/fs/cgroup || {
            _log "WARNING: unable to mount cgroup2; continuing without cgroup isolation."
            return 0
        }
    fi
    # Move PID 1 into init.scope before enabling subtree_control to avoid EBUSY.
    mkdir -p /sys/fs/cgroup/init.scope
    if [[ -w /sys/fs/cgroup/init.scope/cgroup.procs ]]; then
        echo "${$}" > /sys/fs/cgroup/init.scope/cgroup.procs || true
    fi
    local ctrl=""
    for ctrl in cpu cpuset memory pids; do
        if grep -qw "${ctrl}" /sys/fs/cgroup/cgroup.controllers 2>/dev/null; then
            echo "+${ctrl}" > /sys/fs/cgroup/cgroup.subtree_control 2>/dev/null || true
        fi
    done
}

_setup_network() {
    if ! command -v ip >/dev/null 2>&1; then
        _log "WARNING: ip command missing; skipping network setup."
        return 0
    fi
    ip link set lo up || true
    if ip link show eth0 >/dev/null 2>&1; then
        ip link set eth0 up || true
        ip addr replace 10.0.2.15/24 dev eth0 || true
        ip route replace default via 10.0.2.2 dev eth0 || true
    fi
    printf 'nameserver 10.0.2.3\n' > /etc/resolv.conf
}

_mount_9p() {
    local tag="${1}"
    local target="${2}"
    local mode="${3}"
    mkdir -p "${target}"
    if mount -t 9p -o "trans=virtio,version=9p2000.L,msize=1048576,${mode}" "${tag}" "${target}" 2>/dev/null; then
        return 0
    fi
    if mount -t 9p -o "trans=virtio,version=9p2000.L,${mode}" "${tag}" "${target}" 2>/dev/null; then
        return 0
    fi
    return 1
}

_has_9p_tag() {
    local want="${1}"
    local tag_file=""
    for tag_file in /sys/bus/virtio/devices/*/mount_tag; do
        if [[ -r "${tag_file}" ]] && [[ "$(tr -d '\0' < "${tag_file}")" == "${want}" ]]; then
            return 0
        fi
    done
    return 1
}

_mount_shares() {
    _mount_9p hostcfg "${CFG_DIR}" ro || _die "failed to mount hostcfg 9p share"
    _mount_9p hostout "${OUT_DIR}" rw || _die "failed to mount hostout 9p share"
    if _has_9p_tag hostrepo; then
        _mount_9p hostrepo "${REPO_SHARE}" ro || _die "failed to mount hostrepo 9p share"
    fi
    if _has_9p_tag hostpriv; then
        _mount_9p hostpriv "${PRIV_SHARE}" ro || _die "failed to mount hostpriv 9p share"
    fi
}

_parse_run_env() {
    local env_file="${1}"
    if [[ ! -f "${env_file}" ]]; then
        _die "run.env not found at ${env_file}"
    fi
    local line=""
    local key=""
    local val=""
    while IFS= read -r line || [[ -n "${line}" ]]; do
        line="${line%$'\r'}"
        if [[ -z "${line}" ]] || [[ "${line}" == \#* ]]; then
            continue
        fi
        if [[ "${line}" != *=* ]]; then
            _die "invalid line in run.env (missing '=')"
        fi
        key="${line%%=*}"
        val="${line#*=}"
        case "${key}" in
            ACTION) ACTION="${val}" ;;
            SUBCMD) SUBCMD="${val}" ;;
            ONLY_SEEDERS) ONLY_SEEDERS="${val}" ;;
            RESUME) RESUME="${val}" ;;
            FORCE_RELEASE) FORCE_RELEASE="${val}" ;;
            FORCE_IMAGES) FORCE_IMAGES="${val}" ;;
            SKIP_IMAGES) SKIP_IMAGES="${val}" ;;
            VERBOSE) VERBOSE="${val}" ;;
            GIT_REPO) GIT_REPO="${val}" ;;
            GIT_BRANCH) GIT_BRANCH="${val}" ;;
            *) _die "unsupported key in run.env: ${key}" ;;
        esac
    done < "${env_file}"

    case "${ACTION}" in
        build|check|clean-chroots) ;;
        *) _die "invalid ACTION: '${ACTION}'" ;;
    esac
    case "${SUBCMD}" in
        all|seeds|releases|images) ;;
        *) _die "invalid SUBCMD: '${SUBCMD}'" ;;
    esac
    local b=""
    for b in "${RESUME}" "${FORCE_RELEASE}" "${FORCE_IMAGES}" "${SKIP_IMAGES}" "${VERBOSE}"; do
        case "${b}" in
            true|false) ;;
            *) _die "invalid boolean in run.env: '${b}'" ;;
        esac
    done
    local list_re='^[a-zA-Z0-9._,-]*$'
    if ! [[ "${ONLY_SEEDERS}" =~ ${list_re} ]]; then
        _die "invalid ONLY_SEEDERS value"
    fi
    local branch_re='^([a-zA-Z0-9._/][a-zA-Z0-9._/-]*)?$'
    if ! [[ "${GIT_BRANCH}" =~ ${branch_re} ]] || [[ "${GIT_BRANCH}" == *..* ]]; then
        _die "invalid GIT_BRANCH value"
    fi
    local repo_re='^(https?|git|ssh|file)://[^[:space:]]+$'
    if [[ -n "${GIT_REPO}" ]] && ! [[ "${GIT_REPO}" =~ ${repo_re} ]]; then
        _die "invalid GIT_REPO URL"
    fi
}

_build_cli_args() {
    CLI_ARGS=()
    case "${SUBCMD}" in
        all)
            if [[ -n "${ONLY_SEEDERS}" ]]; then CLI_ARGS+=("--only-seeders=${ONLY_SEEDERS}"); fi
            if [[ "${RESUME}" == "true" ]]; then CLI_ARGS+=("--resume"); fi
            if [[ "${FORCE_RELEASE}" == "true" ]]; then CLI_ARGS+=("--force-release"); fi
            if [[ "${FORCE_IMAGES}" == "true" ]]; then CLI_ARGS+=("--force-images"); fi
            if [[ "${SKIP_IMAGES}" == "true" ]]; then CLI_ARGS+=("--skip-images"); fi
            ;;
        seeds)
            if [[ -n "${ONLY_SEEDERS}" ]]; then CLI_ARGS+=("--only-seeders=${ONLY_SEEDERS}"); fi
            if [[ "${RESUME}" == "true" ]]; then CLI_ARGS+=("--resume"); fi
            ;;
        releases)
            if [[ -n "${ONLY_SEEDERS}" ]]; then CLI_ARGS+=("--only-seeders=${ONLY_SEEDERS}"); fi
            ;;
        images)
            CLI_ARGS+=("--local-ostree")
            ;;
    esac
    if [[ "${VERBOSE}" == "true" ]]; then
        CLI_ARGS+=("--verbose")
    fi
}

_mount_workspace() {
    if [[ ! -b /dev/vda ]]; then
        _die "workspace disk /dev/vda not attached"
    fi
    local fstype=""
    fstype="$(blkid -o value -s TYPE /dev/vda 2>/dev/null || true)"
    if [[ -z "${fstype}" ]]; then
        _log "Formatting /dev/vda as btrfs workspace ..."
        mkfs.btrfs -q -f -L matrixos-work /dev/vda
    elif [[ "${fstype}" != "btrfs" ]]; then
        _die "unexpected filesystem '${fstype}' on /dev/vda (expected btrfs)"
    fi
    mkdir -p "${WORKSPACE}"
    mount -t btrfs -o noatime /dev/vda "${WORKSPACE}"
    export GOMODCACHE="${WORKSPACE}/go-mod"
    export GOCACHE="${WORKSPACE}/go-build"
    _log "Mounted btrfs workspace at ${WORKSPACE}."
}

_sync_repo() {
    git config --global --add safe.directory '*' || true
    local src=""
    local clone_args=()
    local fetch_args=()
    if mountpoint -q "${REPO_SHARE}" 2>/dev/null; then
        src="${REPO_SHARE}"
        clone_args=(--no-hardlinks)
        fetch_args=(--prune origin)
    elif [[ -n "${GIT_REPO}" ]]; then
        src="${GIT_REPO}"
        clone_args=(--depth 1)
        fetch_args=(--depth 1 origin)
    elif [[ -d "${MATRIXOS_DIR}/.git" ]]; then
        return 0
    else
        _die "neither local hostrepo share nor GIT_REPO provided"
    fi

    _log "Syncing matrixOS repo from ${src} ..."
    if [[ ! -d "${MATRIXOS_DIR}/.git" ]]; then
        if [[ -n "${GIT_BRANCH}" ]]; then
            clone_args+=(--branch "${GIT_BRANCH}")
        fi
        git clone "${clone_args[@]}" -- "${src}" "${MATRIXOS_DIR}"
        return 0
    fi
    git -C "${MATRIXOS_DIR}" remote set-url origin "${src}"
    if [[ -n "${GIT_BRANCH}" ]]; then
        git -C "${MATRIXOS_DIR}" fetch "${fetch_args[@]}" -- "${GIT_BRANCH}"
        git -C "${MATRIXOS_DIR}" checkout -f -B "${GIT_BRANCH}" FETCH_HEAD
    else
        git -C "${MATRIXOS_DIR}" fetch "${fetch_args[@]}" HEAD
        git -C "${MATRIXOS_DIR}" checkout -f --detach FETCH_HEAD
    fi
}

_apply_config_and_keys() {
    if [[ -f "${CFG_DIR}/99-appimage.conf" ]]; then
        mkdir -p -- "${MATRIXOS_DIR}/conf/matrixos.conf.d"
        install -m 0600 -- "${CFG_DIR}/99-appimage.conf" "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf"
    fi
    # Ensure private/ exists even for unsigned builds (required by qa.go checks).
    mkdir -p -- "${MATRIXOS_DIR}/private"
    if mountpoint -q "${PRIV_SHARE}" 2>/dev/null; then
        mount --bind "${PRIV_SHARE}" "${MATRIXOS_DIR}/private"
        mount -o remount,bind,ro "${MATRIXOS_DIR}/private"
        _log "Mounted host private keys read-only at ${MATRIXOS_DIR}/private."
    fi
}

_run_check() {
    _log "Running matrixOS environment checks inside Stage 0 ..."
    for tool in unshare mkfs.btrfs ostree sgdisk sfdisk cryptsetup mcopy go modinfo glib-compile-schemas systemctl; do
        if ! command -v "${tool}" >/dev/null 2>&1; then
            _die "missing required tool in Stage 0: ${tool}"
        fi
    done
    if [[ -d "${MATRIXOS_DIR}" ]]; then
        cd "${MATRIXOS_DIR}"
        ./vector/vector dev check
    fi
    {
        echo "status=ok"
        echo "kernel=$(uname -r)"
        echo "workspace_fs=$(stat -f -c %T "${WORKSPACE}")"
        echo "cgroup_controllers=$(cat /sys/fs/cgroup/cgroup.controllers 2>/dev/null || echo none)"
        echo "subuid=$(cat /etc/subuid 2>/dev/null || true)"
    } > "${OUT_DIR}/stage0-check-ok.txt"
    _log "Stage 0 environment check PASSED."
}

_run_clean_chroots() {
    local chroots_dir="${MATRIXOS_DIR}/out/seeder/chroots"
    if [[ ! -d "${chroots_dir}" ]]; then
        _log "No chroots directory at ${chroots_dir}; nothing to clean."
        return 0
    fi
    if [[ "${chroots_dir}" == "/" ]] || [[ "${chroots_dir}" != "${WORKSPACE}/"* ]]; then
        _die "refusing unsafe chroots cleanup path: ${chroots_dir}"
    fi
    _log "Cleaning seed chroots under ${chroots_dir} ..."
    rm -rf -- "${chroots_dir:?}"/*
    _log "Seed chroots cleaned (caches preserved)."
}

_export_artifacts() {
    local img_dir="${MATRIXOS_DIR}/out/images"
    if [[ ! -d "${img_dir}" ]]; then
        _log "No images directory at ${img_dir}; skipping artifact export."
        return 0
    fi
    local count=0
    local f=""
    for f in "${img_dir}"/*.img "${img_dir}"/*.img.xz "${img_dir}"/*.img.gz "${img_dir}"/*.img.bz2 "${img_dir}"/*.img.zst "${img_dir}"/*.img.zstd "${img_dir}"/*.qcow2 "${img_dir}"/*.sha256 "${img_dir}"/*.asc "${img_dir}"/*.packages.txt; do
        if [[ -f "${f}" ]]; then
            cp -f -- "${f}" "${OUT_DIR}/$(basename -- "${f}")"
            count=$((count + 1))
        fi
    done
    _log "Exported ${count} artifact file(s) to host output directory."
}

_run_build() {
    _sync_repo
    _apply_config_and_keys
    _build_cli_args
    cd "${MATRIXOS_DIR}"
    _log "Starting Stage 1: ./dev/build.sh ${SUBCMD} ${CLI_ARGS[*]}"
    ./dev/build.sh "${SUBCMD}" "${CLI_ARGS[@]}"
    if [[ "${SUBCMD}" == "images" ]] || { [[ "${SUBCMD}" == "all" ]] && [[ "${SKIP_IMAGES}" != "true" ]]; }; then
        _export_artifacts
    fi
    _log "Build finished successfully."
}

main() {
    trap _cleanup_and_exit EXIT
    _mount_base_fs
    _setup_cgroups
    _setup_network
    _mount_shares
    _parse_run_env "${CFG_DIR}/run.env"
    _mount_workspace

    case "${ACTION}" in
        check)
            if mountpoint -q "${REPO_SHARE}" 2>/dev/null; then
                _sync_repo
            fi
            if [[ -d "${MATRIXOS_DIR}" ]]; then
                _apply_config_and_keys
            fi
            _run_check
            ;;
        clean-chroots)
            _run_clean_chroots
            ;;
        build)
            _run_build
            ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
