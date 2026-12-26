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
CLEAN_TARGETS=""
ENTER_TARGET=""
ENTER_TERM="xterm-256color"
ENTER_ROWS="24"
ENTER_COLS="80"
LIVE_SHELL_PID=""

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
    if [[ -n "${LIVE_SHELL_PID}" ]]; then
        kill "${LIVE_SHELL_PID}" 2>/dev/null || true
        wait "${LIVE_SHELL_PID}" 2>/dev/null || true
        LIVE_SHELL_PID=""
    fi
    if [[ "${ACTION}" != "enter" ]]; then
        echo "__MATRIXOS_STAGE0_EXIT=${rc}__"
    fi
    cd / || true
    # Remove any injected drop-in (may contain EncryptionKey) before unmounting.
    rm -f -- "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf" 2>/dev/null || true
    sync || true
    local mp=""
    for mp in \
        "${MATRIXOS_DIR}/private" \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/out/seeder/distfiles" \
        "${MATRIXOS_DIR}/out/seeder/downloads" \
        "${WORKSPACE}" \
        "${OUT_DIR}"; do
        if [[ ! -L "${mp}" ]] && mountpoint -q "${mp}" 2>/dev/null; then
            if ! umount "${mp}" 2>/dev/null && [[ "${mp}" == "${WORKSPACE}" ]]; then
                mount -o remount,ro "${mp}" 2>/dev/null || true
            fi
        fi
    done
    sync || true
    _poweroff
}

_load_kvm_module() {
    local cpuinfo="${1:-/proc/cpuinfo}"
    local kvm_dev="${2:-/dev/kvm}"
    if [[ -e "${kvm_dev}" ]] || ! command -v modprobe >/dev/null 2>&1 || [[ ! -r "${cpuinfo}" ]]; then
        return 0
    fi
    local line=""
    local flags=""
    local flags_re='^flags[[:space:]]*:'
    while IFS= read -r line || [[ -n "${line}" ]]; do
        if [[ "${line}" =~ ${flags_re} ]]; then
            flags=" ${line#*:} "
            break
        fi
    done < "${cpuinfo}"
    case "${flags}" in
        *[[:space:]]svm[[:space:]]*) modprobe kvm_amd 2>/dev/null || true ;;
        *[[:space:]]vmx[[:space:]]*) modprobe kvm_intel 2>/dev/null || true ;;
    esac
}

_mount_base_fs() {
    mkdir -p /proc /sys /dev /dev/pts /dev/shm /run /tmp
    mountpoint -q /proc 2>/dev/null || mount -t proc proc /proc
    mountpoint -q /sys 2>/dev/null || mount -t sysfs sysfs /sys
    mountpoint -q /dev 2>/dev/null || mount -t devtmpfs devtmpfs /dev
    mountpoint -q /dev/pts 2>/dev/null || mount -t devpts -o gid=5,mode=620,ptmxmode=0666 devpts /dev/pts
    mountpoint -q /dev/shm 2>/dev/null || mount -t tmpfs -o mode=1777 tmpfs /dev/shm
    mountpoint -q /run 2>/dev/null || mount -t tmpfs -o mode=0755 tmpfs /run
    # busybox mdev -s runs without /etc/mdev.conf, leaving devtmpfs char devices at 0600;
    # restore standard 0666 modes because build/init/init.sh bind-mounts
    # null/zero/full/random/urandom/tty into unprivileged Portage chroots.
    local dev=""
    for dev in /dev/null /dev/zero /dev/full /dev/random /dev/urandom /dev/tty /dev/ptmx; do
        if [[ ! -L "${dev}" ]] && [[ -c "${dev}" ]]; then
            chmod 0666 "${dev}"
        fi
    done
    chmod 1777 /tmp || true
    # Stage 0 has no udevd/systemd-tmpfiles; ensure /dev/fd and stdio symlinks exist.
    if [[ ! -e /dev/fd ]] && [[ ! -L /dev/fd ]]; then ln -s /proc/self/fd /dev/fd; fi
    if [[ ! -e /dev/stdin ]] && [[ ! -L /dev/stdin ]]; then ln -s /proc/self/fd/0 /dev/stdin; fi
    if [[ ! -e /dev/stdout ]] && [[ ! -L /dev/stdout ]]; then ln -s /proc/self/fd/1 /dev/stdout; fi
    if [[ ! -e /dev/stderr ]] && [[ ! -L /dev/stderr ]]; then ln -s /proc/self/fd/2 /dev/stderr; fi
    # Load nested KVM kernel module matching exposed CPU virt flags (no udevd in Stage 0).
    _load_kvm_module
    # Load virtio_console so /dev/hvc0 is available for live --attach shells.
    if [[ ! -c /dev/hvc0 ]] && command -v modprobe >/dev/null 2>&1; then
        modprobe virtio_console 2>/dev/null || true
    fi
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
            CLEAN_TARGETS) CLEAN_TARGETS="${val}" ;;
            ENTER_TARGET) ENTER_TARGET="${val}" ;;
            ENTER_TERM) ENTER_TERM="${val}" ;;
            ENTER_ROWS) ENTER_ROWS="${val}" ;;
            ENTER_COLS) ENTER_COLS="${val}" ;;
            *) _die "unsupported key in run.env: ${key}" ;;
        esac
    done < "${env_file}"

    case "${ACTION}" in
        build|check|clean|clean-chroots|list-chroots|enter) ;;
        *) _die "invalid ACTION: '${ACTION}'" ;;
    esac
    if [[ "${ACTION}" == "enter" ]]; then
        _validate_enter_params "${ENTER_TARGET}" "${ENTER_TERM}" "${ENTER_ROWS}" "${ENTER_COLS}" || _die "invalid ENTER_* parameters"
    elif [[ -n "${ENTER_TARGET}" ]]; then
        _die "ENTER_TARGET is only valid for ACTION=enter"
    fi
    if [[ "${ACTION}" == "clean-chroots" ]]; then
        if [[ -n "${CLEAN_TARGETS}" ]] && [[ "${CLEAN_TARGETS}" != "chroots" ]]; then
            _die "conflicting CLEAN_TARGETS '${CLEAN_TARGETS}' for ACTION=clean-chroots"
        fi
        CLEAN_TARGETS="chroots"
    fi
    if [[ "${ACTION}" == "clean" ]]; then
        if [[ -z "${CLEAN_TARGETS}" ]]; then
            _die "CLEAN_TARGETS cannot be empty for ACTION=${ACTION}"
        fi
        local raw_targets=()
        local target=""
        IFS=',' read -r -a raw_targets <<< "${CLEAN_TARGETS}"
        if [[ "${CLEAN_TARGETS}" == *, ]]; then
            _die "invalid CLEAN_TARGETS value: '${CLEAN_TARGETS}'"
        fi
        for target in "${raw_targets[@]}"; do
            case "${target}" in
                chroots|releases|ostree|images|logs) ;;
                *) _die "invalid CLEAN_TARGETS entry: '${target}'" ;;
            esac
        done
    elif [[ "${ACTION}" != "clean-chroots" ]] && [[ -n "${CLEAN_TARGETS}" ]]; then
        _die "CLEAN_TARGETS is only valid for ACTION=clean"
    fi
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

_mount_host_caches() {
    local pair="" tag="" name="" dst=""
    for pair in "hostbinpkgs:binpkgs" "hostdistfiles:distfiles" "hostdownloads:downloads"; do
        tag="${pair%%:*}"
        name="${pair#*:}"
        dst="${MATRIXOS_DIR}/out/seeder/${name}"
        if _has_9p_tag "${tag}"; then
            if [[ -L "${MATRIXOS_DIR}/out" ]] || [[ -L "${MATRIXOS_DIR}/out/seeder" ]] || [[ -L "${dst}" ]]; then
                _die "refusing to mount host cache through symlink at ${dst}"
            fi
            if ! mountpoint -q "${dst}" 2>/dev/null; then
                _mount_9p "${tag}" "${dst}" rw || _die "failed to mount ${tag} 9p share"
                _log "Mounted host ${name} cache at ${dst}."
            fi
        fi
    done
    if ! _has_9p_tag hostbinpkgs && ! mountpoint -q "${PRIV_SHARE}" 2>/dev/null; then
        _log "No private keys mounted; keeping binpkgs isolated inside Stage 0 workspace."
    fi
}

_apply_config_and_keys() {
    if [[ -f "${CFG_DIR}/99-appimage.conf" ]]; then
        mkdir -p -- "${MATRIXOS_DIR}/conf/matrixos.conf.d"
        install -m 0600 -- "${CFG_DIR}/99-appimage.conf" "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf"
    fi
    _mount_host_caches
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
    for tool in git go mkfs.btrfs stat; do
        if ! command -v "${tool}" >/dev/null 2>&1; then
            _die "missing required tool in Stage 0: ${tool}"
        fi
    done
    local dev=""
    local dev_mode=""
    for dev in /dev/null /dev/zero /dev/full /dev/random /dev/urandom /dev/tty; do
        if [[ ! -c "${dev}" ]]; then
            _die "${dev} is not a character device"
        fi
        dev_mode="$(stat -c '%a' "${dev}")"
        if [[ "${dev_mode}" != "666" ]]; then
            _die "${dev} mode is not 666 (got ${dev_mode})"
        fi
    done
    if [[ ! -L /dev/fd ]] || [[ ! -d /dev/fd ]]; then
        _die "/dev/fd symlink to directory is missing"
    fi
    local stdio_link=""
    for stdio_link in /dev/stdin /dev/stdout /dev/stderr; do
        if [[ ! -L "${stdio_link}" ]]; then
            _die "${stdio_link} symlink is missing"
        fi
    done
    if [[ -d "${MATRIXOS_DIR}" ]]; then
        cd "${MATRIXOS_DIR}"
        ./vector/vector dev check
        _emit_chroots_list
    fi
    local host_caches=""
    local cache_name=""
    for cache_name in binpkgs distfiles downloads; do
        if mountpoint -q "${MATRIXOS_DIR}/out/seeder/${cache_name}" 2>/dev/null; then
            if [[ -n "${host_caches}" ]]; then
                host_caches+=","
            fi
            host_caches+="${cache_name}"
        fi
    done
    local nested_kvm="no"
    if [[ -c /dev/kvm ]]; then
        nested_kvm="yes"
    fi
    {
        echo "status=ok"
        echo "kernel=$(uname -r)"
        echo "workspace_fs=$(stat -f -c %T "${WORKSPACE}")"
        echo "cgroup_controllers=$(cat /sys/fs/cgroup/cgroup.controllers 2>/dev/null || echo none)"
        echo "subuid=$(cat /etc/subuid 2>/dev/null || true)"
        echo "host_caches=${host_caches:-none}"
        echo "nested_kvm=${nested_kvm}"
    } > "${OUT_DIR}/stage0-check-ok.txt"
    _log "Stage 0 environment check PASSED."
}

_normalize_slashes() {
    local p="${1}"
    while [[ "${p}" == *"//"* ]]; do
        p="${p//\/\///}"
    done
    while [[ "${p}" == */ ]] && [[ "${p}" != "/" ]]; do
        p="${p%/}"
    done
    echo "${p}"
}

_is_safe_workspace_path() {
    local dir="${1}"
    if [[ -z "${WORKSPACE}" ]] || [[ "${WORKSPACE}" == "/" ]] || [[ -L "${WORKSPACE}" ]]; then
        return 1
    fi
    if [[ -z "${dir}" ]] || [[ "${dir}" == "/" ]] || [[ "${dir}" == *$'\n'* ]]; then
        return 1
    fi
    dir="$(_normalize_slashes "${dir}")"
    if [[ "${dir}" != "${WORKSPACE}/"* ]]; then
        return 1
    fi
    if [[ "/${dir}/" == *"/../"* ]] || [[ "/${dir}/" == *"/./"* ]]; then
        return 1
    fi
    local rel="${dir#"${WORKSPACE}"/}"
    local cur="${WORKSPACE}"
    local part=""
    local parts=()
    IFS='/' read -r -a parts <<< "${rel}"
    for part in "${parts[@]}"; do
        cur="${cur}/${part}"
        if [[ -L "${cur}" ]]; then
            return 1
        fi
    done
    return 0
}

_assert_safe_workspace_dir() {
    local dir="${1}"
    if ! _is_safe_workspace_path "${dir}"; then
        _die "refusing unsafe or symlinked cleanup path outside workspace: '${dir}'"
    fi
    local clean_dir=""
    clean_dir="$(_normalize_slashes "${dir}")"
    local protected=""
    for protected in \
        "${MATRIXOS_DIR}" \
        "${MATRIXOS_DIR}/out" \
        "${MATRIXOS_DIR}/out/seeder"; do
        if [[ "${protected}" == "${clean_dir}" ]] || [[ "${protected}" == "${clean_dir}/"* ]]; then
            _die "refusing cleanup on protected workspace path: '${dir}'"
        fi
    done
    for protected in \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/out/seeder/distfiles" \
        "${MATRIXOS_DIR}/out/seeder/downloads" \
        "${MATRIXOS_DIR}/private"; do
        if [[ "${protected}" == "${clean_dir}" ]] || [[ "${protected}" == "${clean_dir}/"* ]] || [[ "${clean_dir}" == "${protected}/"* ]]; then
            _die "refusing cleanup on protected cache/key path: '${dir}'"
        fi
    done
    if mountpoint -q "${clean_dir}" 2>/dev/null; then
        _die "refusing cleanup on active mountpoint: '${dir}'"
    fi
}

_clean_dir_contents() {
    local dir="${1}"
    local label="${2}"
    _assert_safe_workspace_dir "${dir}"
    if [[ ! -d "${dir}" ]]; then
        _log "No ${label} directory at ${dir}; nothing to clean."
        return 0
    fi
    _log "Cleaning ${label} under ${dir} ..."
    find "${dir}" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
    _log "Cleaned ${label}."
}

_clean_release_staging() {
    local chroots_dir="${MATRIXOS_DIR}/out/seeder/chroots"
    _assert_safe_workspace_dir "${chroots_dir}"
    if [[ ! -d "${chroots_dir}" ]]; then
        _log "No chroots directory at ${chroots_dir}; no release staging to clean."
        return 0
    fi
    _log "Cleaning release staging (*.ostree_rootfs) under ${chroots_dir} ..."
    find "${chroots_dir}" -mindepth 1 -maxdepth 1 -name '*.ostree_rootfs' -exec rm -rf -- {} +
    _log "Cleaned release staging."
}

_run_clean() {
    local targets=()
    local target=""
    IFS=',' read -r -a targets <<< "${CLEAN_TARGETS}"
    for target in "${targets[@]}"; do
        case "${target}" in
            chroots)
                _clean_dir_contents "${MATRIXOS_DIR}/out/seeder/chroots" "seed chroots"
                ;;
            releases)
                _clean_release_staging
                ;;
            ostree)
                local repo_dir=""
                local gpg_dir=""
                repo_dir="$(_resolve_workspace_cfg_dir "Ostree.RepoDir" "${MATRIXOS_DIR}/ostree/repo")"
                gpg_dir="$(_resolve_workspace_cfg_dir "Ostree.DevGpgHomeDir" "${MATRIXOS_DIR}/out/ostree-gpg-private")"
                _clean_dir_contents "${repo_dir}" "OSTree repo"
                _clean_dir_contents "${gpg_dir}" "OSTree GPG home"
                ;;
            images)
                local img_dir=""
                img_dir="$(_resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images")"
                _clean_dir_contents "${img_dir}" "Stage 0 images"
                ;;
            logs)
                local logs_dir=""
                logs_dir="$(_resolve_workspace_cfg_dir "matrixOS.LogsDir" "${MATRIXOS_DIR}/logs")"
                _clean_dir_contents "${logs_dir}" "Stage 0 build logs"
                ;;
            *)
                _die "unsupported cleanup target: '${target}'"
                ;;
        esac
    done
    if command -v fstrim >/dev/null 2>&1; then
        fstrim -v "${WORKSPACE}" || true
    fi
    if [[ -d "${MATRIXOS_DIR}" ]]; then
        _emit_chroots_list
    fi
}

_validate_enter_params() {
    local target="${1}"
    local term="${2}"
    local rows="${3}"
    local cols="${4}"
    local target_re='^[a-zA-Z0-9][a-zA-Z0-9._-]*$'
    local term_re='^[a-zA-Z0-9._+-]+$'
    local num_re='^[1-9][0-9]{0,2}$'
    if [[ -z "${target}" ]] || [[ "${#target}" -gt 128 ]] || [[ "${target}" == *..* ]] || ! [[ "${target}" =~ ${target_re} ]]; then
        return 1
    fi
    if [[ -z "${term}" ]] || [[ "${#term}" -gt 64 ]] || ! [[ "${term}" =~ ${term_re} ]]; then
        return 1
    fi
    if ! [[ "${rows}" =~ ${num_re} ]] || [[ "${rows}" -lt 1 ]] || [[ "${rows}" -gt 500 ]]; then
        return 1
    fi
    if ! [[ "${cols}" =~ ${num_re} ]] || [[ "${cols}" -lt 1 ]] || [[ "${cols}" -gt 500 ]]; then
        return 1
    fi
    return 0
}

_emit_chroots_list() {
    if [[ ! -x "${MATRIXOS_DIR}/vector/vector" ]]; then
        echo "__MATRIXOS_CHROOTS="
        return 0
    fi
    local raw=""
    if ! raw="$(cd "${MATRIXOS_DIR}" && ./vector/vector dev enter --list 2>/dev/null)"; then
        echo "__MATRIXOS_CHROOTS="
        return 0
    fi
    local line=""
    local csv=""
    local entry_re='^[a-zA-Z0-9][a-zA-Z0-9._-]*:(done|partial)$'
    while IFS= read -r line; do
        line="${line%$'\r'}"
        if [[ -z "${line}" ]] || [[ "${line}" == *..* ]] || ! [[ "${line}" =~ ${entry_re} ]]; then
            continue
        fi
        if [[ -n "${csv}" ]]; then
            csv+=","
        fi
        csv+="${line}"
    done <<< "${raw}"
    echo "__MATRIXOS_CHROOTS=${csv}"
}

_run_list_chroots() {
    _emit_chroots_list
}

_run_enter() {
    if [[ ! -d "${MATRIXOS_DIR}" ]]; then
        _die "No matrixOS workspace found; run a build first."
    fi
    _apply_config_and_keys
    stty rows "${ENTER_ROWS}" cols "${ENTER_COLS}" </dev/ttyS0 2>/dev/null || true
    local rc=0
    TERM="${ENTER_TERM}" COLORTERM="truecolor" \
        setsid --wait --ctty /bin/bash -c 'cd -- "$1" && exec ./vector/vector dev enter "$2"' \
        _ "${MATRIXOS_DIR}" "${ENTER_TARGET}" </dev/ttyS0 >/dev/ttyS0 2>&1 || rc="${?}"
    if [[ "${rc}" -ne 0 ]]; then
        printf '\r\n[stage0] Failed to enter chroot '\''%s'\'' (exit %s). Press Enter to close (auto-closing in 10s)...\r\n' \
            "${ENTER_TARGET}" "${rc}" >/dev/ttyS0 2>/dev/null || true
        read -r -t 10 _ </dev/ttyS0 2>/dev/null || true
        return "${rc}"
    fi
}

_live_shell_loop() {
    local hvc_dev="${1:-/dev/hvc0}"
    local child_pid=""
    _cleanup_live_shell() {
        trap - TERM EXIT
        if [[ -n "${child_pid}" ]]; then
            kill -TERM -- "-${child_pid}" 2>/dev/null || kill -TERM "${child_pid}" 2>/dev/null || true
            wait "${child_pid}" 2>/dev/null || true
            child_pid=""
        fi
    }
    trap '_cleanup_live_shell; exit 143' TERM
    trap _cleanup_live_shell EXIT

    local cmd=""
    local target=""
    local term=""
    local rows=""
    local cols=""
    local nonce=""
    local nonce_re='^[a-f0-9]{16,64}$'
    while [[ -c "${hvc_dev}" ]]; do
        if ! IFS=' ' read -r cmd target term rows cols nonce <"${hvc_dev}"; then
            sleep 0.25
            continue
        fi
        cmd="${cmd%$'\r'}"
        target="${target%$'\r'}"
        term="${term%$'\r'}"
        rows="${rows%$'\r'}"
        cols="${cols%$'\r'}"
        nonce="${nonce%$'\r'}"
        if [[ "${cmd}" != "ENTER" ]]; then
            sleep 0.25
            continue
        fi
        if ! _validate_enter_params "${target}" "${term}" "${rows}" "${cols}" || ! [[ "${nonce}" =~ ${nonce_re} ]]; then
            if [[ "${nonce}" =~ ${nonce_re} ]]; then
                printf 'ERROR: invalid shell request\r\n__MATRIXOS_SHELL_EOF_%s__\r\n' "${nonce}" >"${hvc_dev}" 2>/dev/null || true
            fi
            continue
        fi
        stty rows "${rows}" cols "${cols}" <"${hvc_dev}" 2>/dev/null || true
        TERM="${term}" COLORTERM="truecolor" \
            setsid --wait --ctty /bin/bash -c 'cd -- "$1" && exec ./vector/vector dev enter --skiplock "$2"' \
            _ "${MATRIXOS_DIR}" "${target}" <"${hvc_dev}" >"${hvc_dev}" 2>&1 &
        child_pid="${!}"
        wait "${child_pid}" 2>/dev/null || true
        child_pid=""
        printf '\r\n__MATRIXOS_SHELL_EOF_%s__\r\n' "${nonce}" >"${hvc_dev}" 2>/dev/null || true
    done
}

_resolve_workspace_cfg_dir() {
    local key="${1}"
    local fallback="${2}"
    if [[ ! -x "${MATRIXOS_DIR}/vector/vector" ]]; then
        echo "${fallback}"
        return 0
    fi
    local raw=""
    local line=""
    local val=""
    if ! raw="$(cd "${MATRIXOS_DIR}" && ./vector/vector cfg get "${key}" 2>/dev/null)"; then
        echo "${fallback}"
        return 0
    fi
    while IFS= read -r line || [[ -n "${line}" ]]; do
        line="${line%$'\r'}"
        case "${line}" in
            "${key}="*)
                val="${line#"${key}"=}"
                break
                ;;
        esac
    done <<< "${raw}"
    val="$(_normalize_slashes "${val}")"
    if [[ -z "${val}" ]]; then
        echo "${fallback}"
        return 0
    fi
    local resolved="${val}"
    if [[ "${resolved}" != /* ]]; then
        resolved="${MATRIXOS_DIR}/${resolved}"
    fi
    if ! _is_safe_workspace_path "${resolved}"; then
        _log "WARNING: ignoring unsafe or symlinked ${key} ('${resolved}'); falling back to ${fallback}." >&2
        echo "${fallback}"
        return 0
    fi
    echo "${resolved}"
}

_export_artifacts() {
    local img_dir=""
    img_dir="$(_resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images")"
    if ! _is_safe_workspace_path "${img_dir}"; then
        _log "WARNING: refusing unsafe images directory '${img_dir}'; skipping artifact export."
        return 0
    fi
    if [[ ! -d "${img_dir}" ]]; then
        _log "No images directory at ${img_dir}; skipping artifact export."
        return 0
    fi
    local count=0
    local f=""
    for f in "${img_dir}"/*.img "${img_dir}"/*.img.xz "${img_dir}"/*.img.gz "${img_dir}"/*.img.bz2 "${img_dir}"/*.img.zst "${img_dir}"/*.img.zstd "${img_dir}"/*.qcow2 "${img_dir}"/*.sha256 "${img_dir}"/*.asc "${img_dir}"/*.packages.txt; do
        if [[ ! -L "${f}" ]] && [[ -f "${f}" ]]; then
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
    if [[ -c /dev/hvc0 ]]; then
        _live_shell_loop &
        LIVE_SHELL_PID="${!}"
        _log "Live chroot shell listener ready on /dev/hvc0."
    fi
    cd "${MATRIXOS_DIR}"
    _log "Starting Stage 1: ./dev/build.sh ${SUBCMD} ${CLI_ARGS[*]}"
    ./dev/build.sh "${SUBCMD}" "${CLI_ARGS[@]}"
    if [[ "${SUBCMD}" == "images" ]] || { [[ "${SUBCMD}" == "all" ]] && [[ "${SKIP_IMAGES}" != "true" ]]; }; then
        _export_artifacts
    fi
    _emit_chroots_list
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
        clean|clean-chroots)
            _run_clean
            ;;
        list-chroots)
            _run_list_chroots
            ;;
        enter)
            _run_enter
            ;;
        build)
            _run_build
            ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
