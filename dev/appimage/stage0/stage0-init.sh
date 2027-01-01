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
CUSTOM_SHARE=/mnt/host-custom
CUSTOM_MERGED=/run/matrixos-custom-profile
WORKSPACE=/workspace
MATRIXOS_DIR="${WORKSPACE}/matrixos"
STOP_REQUESTED_FILE="${CFG_DIR}/stop-requested"
STAGE1_PID=""

# Parsed run.env values (strict allowlist; never sourced/evaled).
ACTION=""
SUBCMD="all"
ONLY_SEEDERS=""
ONLY_VARIANTS=""
SKIP_VARIANTS=""
IMAGES_LOCAL_OSTREE="true"
INCLUDE_FULL_BRANCHES="false"
ONLY_RELEASES=""
RESUME="false"
FORCE_SEEDS="false"
FORCE_RELEASE="false"
FORCE_IMAGES="false"
SKIP_IMAGES="false"
VERBOSE="false"
GIT_REPO=""
GIT_BRANCH=""
CLEAN_TARGETS=""
CLEAN_CHROOTS=""
CLEAN_IMAGES=""
ENTER_TARGET=""
ENTER_TERM="xterm-256color"
ENTER_ROWS="24"
ENTER_COLS="80"
LIVE_SHELL_PID=""
LIVE_SHELL_CHILD_PID=""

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
    if [[ "${ACTION}" != "enter" ]] && [[ "${ACTION}" != "shell" ]]; then
        _emit_workspace_space || true
        echo "__MATRIXOS_STAGE0_EXIT=${rc}__"
    fi
    cd / || true
    # Remove any injected drop-in (may contain EncryptionKey) before unmounting.
    rm -f -- "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf" 2>/dev/null || true
    sync || true
    local mp=""
    for mp in \
        "${CUSTOM_MERGED}/usr" \
        "${CUSTOM_MERGED}/opt" \
        "${CUSTOM_MERGED}/etc" \
        "${MATRIXOS_DIR}/private" \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/out/seeder/distfiles" \
        "${MATRIXOS_DIR}/out/seeder/downloads" \
        "${CUSTOM_SHARE}" \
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
    if _has_9p_tag hostcustom; then
        _mount_9p hostcustom "${CUSTOM_SHARE}" ro || _die "failed to mount hostcustom 9p share"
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
            ONLY_VARIANTS) ONLY_VARIANTS="${val}" ;;
            SKIP_VARIANTS) SKIP_VARIANTS="${val}" ;;
            IMAGES_LOCAL_OSTREE) IMAGES_LOCAL_OSTREE="${val}" ;;
            INCLUDE_FULL_BRANCHES) INCLUDE_FULL_BRANCHES="${val}" ;;
            ONLY_RELEASES) ONLY_RELEASES="${val}" ;;
            RESUME) RESUME="${val}" ;;
            FORCE_SEEDS) FORCE_SEEDS="${val}" ;;
            FORCE_RELEASE) FORCE_RELEASE="${val}" ;;
            FORCE_IMAGES) FORCE_IMAGES="${val}" ;;
            SKIP_IMAGES) SKIP_IMAGES="${val}" ;;
            VERBOSE) VERBOSE="${val}" ;;
            GIT_REPO) GIT_REPO="${val}" ;;
            GIT_BRANCH) GIT_BRANCH="${val}" ;;
            CLEAN_TARGETS) CLEAN_TARGETS="${val}" ;;
            CLEAN_CHROOTS) CLEAN_CHROOTS="${val}" ;;
            CLEAN_IMAGES) CLEAN_IMAGES="${val}" ;;
            ENTER_TARGET) ENTER_TARGET="${val}" ;;
            ENTER_TERM) ENTER_TERM="${val}" ;;
            ENTER_ROWS) ENTER_ROWS="${val}" ;;
            ENTER_COLS) ENTER_COLS="${val}" ;;
            *) _die "unsupported key in run.env: ${key}" ;;
        esac
    done < "${env_file}"

    case "${ACTION}" in
        build|check|clean|clean-chroots|list-chroots|grow-workspace|enter|shell) ;;
        *) _die "invalid ACTION: '${ACTION}'" ;;
    esac
    if [[ "${ACTION}" == "enter" ]]; then
        _validate_enter_params "${ENTER_TARGET}" "${ENTER_TERM}" "${ENTER_ROWS}" "${ENTER_COLS}" || _die "invalid ENTER_* parameters"
    elif [[ "${ACTION}" == "shell" ]]; then
        if [[ -n "${ENTER_TARGET}" ]]; then
            _die "ENTER_TARGET is only valid for ACTION=enter"
        fi
        _validate_term_params "${ENTER_TERM}" "${ENTER_ROWS}" "${ENTER_COLS}" || _die "invalid ENTER_* terminal parameters"
    elif [[ -n "${ENTER_TARGET}" ]]; then
        _die "ENTER_TARGET is only valid for ACTION=enter"
    fi
    if [[ "${ACTION}" == "clean-chroots" ]]; then
        if [[ -n "${CLEAN_TARGETS}" ]] && [[ "${CLEAN_TARGETS}" != "chroots" ]]; then
            _die "conflicting CLEAN_TARGETS '${CLEAN_TARGETS}' for ACTION=clean-chroots"
        fi
        CLEAN_TARGETS="chroots"
    fi
    local has_chroots_target=false
    local has_images_target=false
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
                chroots) has_chroots_target=true ;;
                images) has_images_target=true ;;
                releases|ostree|logs) ;;
                *) _die "invalid CLEAN_TARGETS entry: '${target}'" ;;
            esac
        done
    elif [[ "${ACTION}" != "clean-chroots" ]] && [[ -n "${CLEAN_TARGETS}" ]]; then
        _die "CLEAN_TARGETS is only valid for ACTION=clean"
    fi
    if [[ -n "${CLEAN_CHROOTS}" ]]; then
        if [[ "${ACTION}" != "clean" ]] || [[ "${has_chroots_target}" != "true" ]]; then
            _die "CLEAN_CHROOTS is only valid for ACTION=clean with chroots target"
        fi
        _validate_clean_csv "CLEAN_CHROOTS" "${CLEAN_CHROOTS}" _validate_seed_chroot_name
    fi
    if [[ -n "${CLEAN_IMAGES}" ]]; then
        if [[ "${ACTION}" != "clean" ]] || [[ "${has_images_target}" != "true" ]]; then
            _die "CLEAN_IMAGES is only valid for ACTION=clean with images target"
        fi
        _validate_clean_csv "CLEAN_IMAGES" "${CLEAN_IMAGES}" _validate_chroot_name
    fi
    case "${SUBCMD}" in
        all|seeds|releases|images) ;;
        *) _die "invalid SUBCMD: '${SUBCMD}'" ;;
    esac
    local b=""
    for b in "${RESUME}" "${FORCE_SEEDS}" "${FORCE_RELEASE}" "${FORCE_IMAGES}" "${SKIP_IMAGES}" "${VERBOSE}" "${IMAGES_LOCAL_OSTREE}" "${INCLUDE_FULL_BRANCHES}"; do
        case "${b}" in
            true|false) ;;
            *) _die "invalid boolean in run.env: '${b}'" ;;
        esac
    done
    if [[ "${RESUME}" == "true" && "${FORCE_SEEDS}" == "true" ]]; then
        _die "RESUME and FORCE_SEEDS cannot both be true"
    fi
    local list_re='^[a-zA-Z0-9._,-]*$'
    if ! [[ "${ONLY_SEEDERS}" =~ ${list_re} ]]; then
        _die "invalid ONLY_SEEDERS value"
    fi
    local variant_list_re='^[a-z0-9][a-z0-9_-]{0,62}(,[a-z0-9][a-z0-9_-]{0,62})*$'
    if [[ -n "${ONLY_VARIANTS}" ]] && ! [[ "${ONLY_VARIANTS}" =~ ${variant_list_re} ]]; then
        _die "invalid ONLY_VARIANTS value"
    fi
    if [[ -n "${SKIP_VARIANTS}" ]] && ! [[ "${SKIP_VARIANTS}" =~ ${variant_list_re} ]]; then
        _die "invalid SKIP_VARIANTS value"
    fi
    local release_list_re='^[a-zA-Z0-9._:/-]+(,[a-zA-Z0-9._:/-]+)*$'
    if [[ -n "${ONLY_RELEASES}" ]]; then
        if ! [[ "${ONLY_RELEASES}" =~ ${release_list_re} ]] || [[ "${ONLY_RELEASES}" == *..* ]] || [[ "${ONLY_RELEASES}" == -* ]] || [[ "${ONLY_RELEASES}" == *,-* ]]; then
            _die "invalid ONLY_RELEASES value"
        fi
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
            if [[ -n "${ONLY_VARIANTS}" ]]; then CLI_ARGS+=("--only-variants=${ONLY_VARIANTS}"); fi
            if [[ -n "${SKIP_VARIANTS}" ]]; then CLI_ARGS+=("--skip-variants=${SKIP_VARIANTS}"); fi
            if [[ "${RESUME}" == "true" ]]; then CLI_ARGS+=("--resume"); fi
            if [[ "${FORCE_SEEDS}" == "true" ]]; then CLI_ARGS+=("--force-seeds"); fi
            if [[ "${FORCE_RELEASE}" == "true" ]]; then CLI_ARGS+=("--force-release"); fi
            if [[ "${FORCE_IMAGES}" == "true" ]]; then CLI_ARGS+=("--force-images"); fi
            if [[ "${SKIP_IMAGES}" == "true" ]]; then CLI_ARGS+=("--skip-images"); fi
            ;;
        seeds)
            if [[ -n "${ONLY_SEEDERS}" ]]; then CLI_ARGS+=("--only-seeders=${ONLY_SEEDERS}"); fi
            if [[ "${RESUME}" == "true" ]]; then CLI_ARGS+=("--resume"); fi
            if [[ "${FORCE_SEEDS}" == "true" ]]; then CLI_ARGS+=("--force"); fi
            ;;
        releases)
            if [[ -n "${ONLY_SEEDERS}" ]]; then CLI_ARGS+=("--only-seeders=${ONLY_SEEDERS}"); fi
            if [[ -n "${ONLY_VARIANTS}" ]]; then CLI_ARGS+=("--only-variants=${ONLY_VARIANTS}"); fi
            if [[ -n "${SKIP_VARIANTS}" ]]; then CLI_ARGS+=("--skip-variants=${SKIP_VARIANTS}"); fi
            ;;
        images)
            if [[ "${IMAGES_LOCAL_OSTREE}" == "true" ]]; then CLI_ARGS+=("--local-ostree"); fi
            if [[ "${INCLUDE_FULL_BRANCHES}" == "true" ]]; then CLI_ARGS+=("--include-full-branches"); fi
            if [[ -n "${ONLY_RELEASES}" ]]; then CLI_ARGS+=("--only-releases=${ONLY_RELEASES}"); fi
            ;;
    esac
    if [[ "${VERBOSE}" == "true" ]]; then
        CLI_ARGS+=("--verbose")
    fi
}

_resize_workspace_fs() {
    local strict="${1:-false}"
    if ! command -v btrfs >/dev/null 2>&1; then
        if [[ "${strict}" == "true" ]]; then
            _die "btrfs tool not available in Stage 0"
        fi
        return 0
    fi
    local resize_out=""
    if ! resize_out="$(btrfs filesystem resize max "${WORKSPACE}" 2>&1)"; then
        if [[ "${strict}" == "true" ]]; then
            _die "btrfs filesystem resize max failed: ${resize_out}"
        fi
        _log "WARN: btrfs resize max failed: ${resize_out}"
        return 0
    fi
    if [[ "${strict}" == "true" ]] && [[ -n "${resize_out}" ]]; then
        _log "${resize_out}"
    fi
}

_mount_workspace() {
    if [[ ! -b /dev/vda ]]; then
        _die "workspace disk /dev/vda not attached"
    fi
    local fstype=""
    fstype="$(blkid -o value -s TYPE /dev/vda 2>/dev/null || true)"
    if [[ -z "${fstype}" ]]; then
        if [[ "${ACTION}" == "grow-workspace" ]]; then
            _die "workspace disk /dev/vda has no btrfs filesystem; refusing to format during grow-workspace"
        fi
        _log "Formatting /dev/vda as btrfs workspace ..."
        mkfs.btrfs -q -f -L matrixos-work /dev/vda
    elif [[ "${fstype}" != "btrfs" ]]; then
        _die "unexpected filesystem '${fstype}' on /dev/vda (expected btrfs)"
    fi
    mkdir -p "${WORKSPACE}"
    mount -t btrfs -o noatime /dev/vda "${WORKSPACE}"
    # Grow btrfs online when the host extended the sparse workspace.img.
    # grow-workspace performs a strict resize so failures abort visibly.
    if [[ "${ACTION}" != "grow-workspace" ]]; then
        _resize_workspace_fs false
    fi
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

_setup_custom_profile() {
    local src_share="${1:-${CUSTOM_SHARE}}"
    local cfg_overlay="${2:-${CFG_DIR}/custom-profile}"
    local merged_dir="${3:-${CUSTOM_MERGED}}"
    local mounted=false
    if [[ "${src_share}" == "${CUSTOM_SHARE}" ]]; then
        if mountpoint -q "${src_share}" 2>/dev/null; then
            mounted=true
        fi
    elif [[ -d "${src_share}" ]]; then
        mounted=true
    fi
    if [[ "${mounted}" != "true" ]] || [[ ! -d "${cfg_overlay}" ]]; then
        return 0
    fi
    mkdir -p -m 0755 -- "${merged_dir}"
    local f=""
    for f in profile.conf flatpaks.txt; do
        if [[ -f "${cfg_overlay}/${f}" ]] && [[ ! -L "${cfg_overlay}/${f}" ]]; then
            install -m 0644 -- "${cfg_overlay}/${f}" "${merged_dir}/${f}"
        fi
    done
    local sub=""
    for sub in usr opt etc; do
        if [[ -d "${src_share}/${sub}" ]] && [[ ! -L "${src_share}/${sub}" ]]; then
            mkdir -p -m 0755 -- "${merged_dir}/${sub}"
            if [[ "${src_share}" == "${CUSTOM_SHARE}" ]] && ! mountpoint -q "${merged_dir}/${sub}" 2>/dev/null; then
                mount --bind "${src_share}/${sub}" "${merged_dir}/${sub}"
                mount -o remount,bind,ro "${merged_dir}/${sub}"
            fi
        fi
    done
    _log "Prepared merged custom profile at ${merged_dir}."
}

_apply_config_and_keys() {
    if [[ -f "${CFG_DIR}/99-appimage.conf" ]]; then
        mkdir -p -- "${MATRIXOS_DIR}/conf/matrixos.conf.d"
        install -m 0600 -- "${CFG_DIR}/99-appimage.conf" "${MATRIXOS_DIR}/conf/matrixos.conf.d/99-appimage.conf"
    fi
    _setup_custom_profile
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
        _emit_stage0_images_list
    fi
    local host_caches=""
    local cache_name=""
    for cache_name in binpkgs distfiles downloads; do
        local cache_present="false"
        if [[ -d "${MATRIXOS_DIR}" ]]; then
            if mountpoint -q "${MATRIXOS_DIR}/out/seeder/${cache_name}" 2>/dev/null; then
                cache_present="true"
            fi
        elif _has_9p_tag "host${cache_name}"; then
            cache_present="true"
        fi
        if [[ "${cache_present}" == "true" ]]; then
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

_is_protected_workspace_dir() {
    local clean_dir=""
    clean_dir="$(_normalize_slashes "${1}")"
    local protected=""
    for protected in \
        "${MATRIXOS_DIR}" \
        "${MATRIXOS_DIR}/out" \
        "${MATRIXOS_DIR}/out/seeder"; do
        if [[ "${protected}" == "${clean_dir}" ]] || [[ "${protected}" == "${clean_dir}/"* ]]; then
            return 0
        fi
    done
    for protected in \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/out/seeder/distfiles" \
        "${MATRIXOS_DIR}/out/seeder/downloads" \
        "${MATRIXOS_DIR}/private"; do
        if [[ "${protected}" == "${clean_dir}" ]] || [[ "${protected}" == "${clean_dir}/"* ]] || [[ "${clean_dir}" == "${protected}/"* ]]; then
            return 0
        fi
    done
    return 1
}

_assert_safe_workspace_dir() {
    local dir="${1}"
    if ! _is_safe_workspace_path "${dir}"; then
        _die "refusing unsafe or symlinked cleanup path outside workspace: '${dir}'"
    fi
    local clean_dir=""
    clean_dir="$(_normalize_slashes "${dir}")"
    if _is_protected_workspace_dir "${clean_dir}"; then
        _die "refusing cleanup on protected workspace/cache/key path: '${dir}'"
    fi
    if mountpoint -q "${clean_dir}" 2>/dev/null; then
        _die "refusing cleanup on active mountpoint: '${dir}'"
    fi
    if command -v findmnt >/dev/null 2>&1; then
        local active_submounts=""
        active_submounts="$(findmnt -l -n -o TARGET --submounts --target "${clean_dir}" 2>/dev/null | p="${clean_dir}" awk '$0 == ENVIRON["p"] || index($0, ENVIRON["p"] "/") == 1' || true)"
        if [[ -n "${active_submounts}" ]]; then
            _die "refusing cleanup on path with active submounts: '${dir}'"
        fi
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

# Note: suffix mirrors vector/lib/releaser OstreeRootfsSuffix (".ostree_rootfs").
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

_clean_selected_entries() {
    local base_dir="${1}"
    local csv="${2}"
    local var_name="${3}"
    local label="${4}"
    local validator="${5}"
    local kind="${6}" # dir | file

    if ! _is_safe_workspace_path "${base_dir}" || mountpoint -q "${base_dir}" 2>/dev/null; then
        _die "refusing unsafe or mounted ${label} directory: '${base_dir}'"
    fi
    if [[ ! -e "${base_dir}" ]]; then
        _log "No ${label} directory at ${base_dir}; nothing to clean."
        return 0
    fi
    if [[ ! -d "${base_dir}" ]]; then
        _die "refusing non-directory ${label} path: '${base_dir}'"
    fi
    local selected=()
    local name=""
    local target=""
    IFS=',' read -r -a selected <<< "${csv}"
    for name in "${selected[@]}"; do
        if ! "${validator}" "${name}"; then
            _die "invalid ${label} name in ${var_name}: '${name}'"
        fi
        target="${base_dir}/${name}"
        _assert_safe_workspace_dir "${target}"
        if [[ -e "${target}" ]]; then
            if [[ "${kind}" == "dir" ]] && [[ ! -d "${target}" ]]; then
                _die "refusing to clean non-directory ${label} path: '${target}'"
            fi
            if [[ "${kind}" == "file" ]] && [[ ! -f "${target}" ]]; then
                _die "refusing to clean non-regular ${label} path: '${target}'"
            fi
        fi
    done
    for name in "${selected[@]}"; do
        target="${base_dir}/${name}"
        if [[ ! -e "${target}" ]]; then
            _log "${label} '${name}' not found under ${base_dir}; skipping."
            continue
        fi
        _log "Removing ${label} ${target} ..."
        if [[ "${kind}" == "dir" ]]; then
            rm -rf -- "${target}"
        else
            rm -f -- "${target}"
        fi
    done
    _log "Cleaned selected ${label}(s)."
}

_clean_selected_chroots() {
    _clean_selected_entries \
        "${MATRIXOS_DIR}/out/seeder/chroots" \
        "${CLEAN_CHROOTS}" \
        "CLEAN_CHROOTS" \
        "seed chroot" \
        _validate_seed_chroot_name \
        dir
}

_validate_clean_csv() {
    local var_name="${1}"
    local csv="${2}"
    local validator="${3}"
    if [[ "${csv}" == *, ]]; then
        _die "invalid ${var_name} value: '${csv}'"
    fi
    local items=()
    local item=""
    IFS=',' read -r -a items <<< "${csv}"
    for item in "${items[@]}"; do
        if ! "${validator}" "${item}"; then
            _die "invalid ${var_name} entry: '${item}'"
        fi
    done
}

_clean_selected_images() {
    local img_dir=""
    img_dir="$(_resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images")"
    _clean_selected_entries \
        "${img_dir}" \
        "${CLEAN_IMAGES}" \
        "CLEAN_IMAGES" \
        "staged image" \
        _validate_chroot_name \
        file
}

_run_clean() {
    local targets=()
    local target=""
    IFS=',' read -r -a targets <<< "${CLEAN_TARGETS}"
    for target in "${targets[@]}"; do
        case "${target}" in
            chroots)
                if [[ -n "${CLEAN_CHROOTS}" ]]; then
                    _clean_selected_chroots
                else
                    _clean_dir_contents "${MATRIXOS_DIR}/out/seeder/chroots" "seed chroots"
                fi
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
                if [[ -n "${CLEAN_IMAGES}" ]]; then
                    _clean_selected_images
                else
                    local img_dir=""
                    img_dir="$(_resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images")"
                    _clean_dir_contents "${img_dir}" "Stage 0 images"
                fi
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
        _emit_stage0_images_list
    fi
}

_validate_chroot_name() {
    local target="${1}"
    local target_re='^[a-zA-Z0-9][a-zA-Z0-9._-]*$'
    if [[ -z "${target}" ]] || [[ "${#target}" -gt 128 ]] || [[ "${target}" == *..* ]] || ! [[ "${target}" =~ ${target_re} ]]; then
        return 1
    fi
    return 0
}

_validate_seed_chroot_name() {
    local name="${1}"
    # Mirrors vector/lib/releaser OstreeRootfsSuffix (".ostree_rootfs").
    _validate_chroot_name "${name}" && [[ "${name}" != *.ostree_rootfs ]]
}

_validate_term_params() {
    local term="${1}"
    local rows="${2}"
    local cols="${3}"
    local term_re='^[a-zA-Z0-9._+-]+$'
    local num_re='^[1-9][0-9]{0,2}$'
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

_validate_enter_params() {
    local target="${1}"
    local term="${2}"
    local rows="${3}"
    local cols="${4}"
    _validate_chroot_name "${target}" && _validate_term_params "${term}" "${rows}" "${cols}"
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
    local name=""
    local status=""
    local csv=""
    while IFS= read -r line; do
        line="${line%$'\r'}"
        if [[ -z "${line}" ]] || [[ "${line}" != *:* ]]; then
            continue
        fi
        name="${line%%:*}"
        status="${line#*:}"
        if ! _validate_chroot_name "${name}"; then
            continue
        fi
        case "${status}" in
            done|partial) ;;
            *) continue ;;
        esac
        if [[ -n "${csv}" ]]; then
            csv+=","
        fi
        csv+="${name}:${status}"
    done <<< "${raw}"
    echo "__MATRIXOS_CHROOTS=${csv}"
}

_emit_stage0_images_list() {
    if [[ ! -d "${MATRIXOS_DIR}" ]]; then
        echo "__MATRIXOS_STAGE0_IMAGES="
        return 0
    fi
    local img_dir=""
    img_dir="$(_resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images")"
    if ! _is_safe_workspace_path "${img_dir}" || _is_protected_workspace_dir "${img_dir}" || [[ ! -d "${img_dir}" ]]; then
        echo "__MATRIXOS_STAGE0_IMAGES="
        return 0
    fi
    local name=""
    local size=""
    local csv=""
    while IFS= read -r -d '' name; do
        if [[ -z "${name}" ]] || ! _validate_chroot_name "${name}"; then
            continue
        fi
        size="$(stat -c '%s' -- "${img_dir}/${name}" 2>/dev/null || true)"
        if ! [[ "${size}" =~ ^[0-9]+$ ]]; then
            continue
        fi
        if [[ -n "${csv}" ]]; then
            csv+=","
        fi
        csv+="${name}:${size}"
    done < <(find "${img_dir}" -mindepth 1 -maxdepth 1 -type f -printf '%f\0' 2>/dev/null | LC_ALL=C sort -z || true)
    echo "__MATRIXOS_STAGE0_IMAGES=${csv}"
}

_emit_workspace_space() {
    if ! mountpoint -q "${WORKSPACE}" 2>/dev/null; then
        return 0
    fi
    local line="" total="" avail=""
    line="$(df -B1 --output=size,avail "${WORKSPACE}" 2>/dev/null | tail -n 1 || true)"
    read -r total avail <<< "${line}" || true
    if [[ "${total}" =~ ^[0-9]+$ ]] && [[ "${avail}" =~ ^[0-9]+$ ]] && [[ "${total}" -gt 0 ]] && [[ "${avail}" -le "${total}" ]]; then
        echo "__MATRIXOS_WORKSPACE_SPACE=${total}:${avail}"
    fi
}

_run_list_chroots() {
    _emit_chroots_list
    _emit_stage0_images_list
}

_run_grow_workspace() {
    _log "Resizing btrfs filesystem on ${WORKSPACE} to fill /dev/vda ..."
    _resize_workspace_fs true
    _emit_chroots_list
    _emit_stage0_images_list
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

_run_shell() {
    local start_dir="${WORKSPACE}"
    if [[ -d "${MATRIXOS_DIR}" ]]; then
        _apply_config_and_keys
        start_dir="${MATRIXOS_DIR}"
    fi
    stty rows "${ENTER_ROWS}" cols "${ENTER_COLS}" </dev/ttyS0 2>/dev/null || true
    printf '[stage0] Interactive Stage 0 shell (cwd: %s). Type '\''exit'\'' to power off VM.\r\n' "${start_dir}" >/dev/ttyS0 2>/dev/null || true
    TERM="${ENTER_TERM}" COLORTERM="truecolor" \
        setsid --wait --ctty /bin/bash -c 'cd -- "$1" && exec /bin/bash --login' \
        _ "${start_dir}" </dev/ttyS0 >/dev/ttyS0 2>&1 || true
}

_run_live_shell_cmd() {
    local hvc_dev="${1}"
    local rows="${2}"
    local cols="${3}"
    local term="${4}"
    local nonce="${5}"
    shift 5
    stty rows "${rows}" cols "${cols}" <"${hvc_dev}" 2>/dev/null || true
    TERM="${term}" COLORTERM="truecolor" \
        setsid --wait --ctty /bin/bash -c "${@}" <"${hvc_dev}" >"${hvc_dev}" 2>&1 &
    LIVE_SHELL_CHILD_PID="${!}"
    wait "${LIVE_SHELL_CHILD_PID}" 2>/dev/null || true
    LIVE_SHELL_CHILD_PID=""
    printf '\r\n__MATRIXOS_SHELL_EOF_%s__\r\n' "${nonce}" >"${hvc_dev}" 2>/dev/null || true
}

_live_shell_loop() {
    local hvc_dev="${1:-/dev/hvc0}"
    LIVE_SHELL_CHILD_PID=""
    _cleanup_live_shell() {
        trap - TERM EXIT
        if [[ -n "${LIVE_SHELL_CHILD_PID}" ]]; then
            kill -TERM -- "-${LIVE_SHELL_CHILD_PID}" 2>/dev/null || kill -TERM "${LIVE_SHELL_CHILD_PID}" 2>/dev/null || true
            wait "${LIVE_SHELL_CHILD_PID}" 2>/dev/null || true
            LIVE_SHELL_CHILD_PID=""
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
        case "${cmd}" in
            ENTER)
                if ! _validate_enter_params "${target}" "${term}" "${rows}" "${cols}" || ! [[ "${nonce}" =~ ${nonce_re} ]]; then
                    if [[ "${nonce}" =~ ${nonce_re} ]]; then
                        printf 'ERROR: invalid shell request\r\n__MATRIXOS_SHELL_EOF_%s__\r\n' "${nonce}" >"${hvc_dev}" 2>/dev/null || true
                    fi
                    continue
                fi
                _run_live_shell_cmd "${hvc_dev}" "${rows}" "${cols}" "${term}" "${nonce}" \
                    'cd -- "$1" && exec ./vector/vector dev enter --skiplock "$2"' \
                    _ "${MATRIXOS_DIR}" "${target}"
                ;;
            SHELL)
                if [[ "${target}" != "-" ]] || ! _validate_term_params "${term}" "${rows}" "${cols}" || ! [[ "${nonce}" =~ ${nonce_re} ]]; then
                    if [[ "${nonce}" =~ ${nonce_re} ]]; then
                        printf 'ERROR: invalid shell request\r\n__MATRIXOS_SHELL_EOF_%s__\r\n' "${nonce}" >"${hvc_dev}" 2>/dev/null || true
                    fi
                    continue
                fi
                local start_dir="${WORKSPACE}"
                if [[ -d "${MATRIXOS_DIR}" ]]; then
                    start_dir="${MATRIXOS_DIR}"
                fi
                printf '[stage0] Attached to live Stage 0 VM (cwd: %s). Type '\''exit'\'' to detach.\r\n' "${start_dir}" >"${hvc_dev}" 2>/dev/null || true
                _run_live_shell_cmd "${hvc_dev}" "${rows}" "${cols}" "${term}" "${nonce}" \
                    'cd -- "$1" && exec /bin/bash --login' \
                    _ "${start_dir}"
                ;;
            *)
                sleep 0.25
                continue
                ;;
        esac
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
    for f in "${img_dir}"/*.img "${img_dir}"/*.img.zst "${img_dir}"/*.img.zstd "${img_dir}"/*.img.xz "${img_dir}"/*.img.gz "${img_dir}"/*.img.bz2 "${img_dir}"/*.qcow2 "${img_dir}"/*.sha256 "${img_dir}"/*.asc "${img_dir}"/*.packages.txt; do
        if [[ ! -L "${f}" ]] && [[ -f "${f}" ]]; then
            cp -f -- "${f}" "${OUT_DIR}/$(basename -- "${f}")"
            count=$((count + 1))
        fi
    done
    _log "Exported ${count} artifact file(s) to host output directory."
}

_exec_cancellable_stage1() {
    if [[ -e "${STOP_REQUESTED_FILE}" ]]; then
        _log "Graceful stop requested before Stage 1 launch."
        return 130
    fi
    "${@}" &
    STAGE1_PID="${!}"
    local stop_sent=false
    while kill -0 "${STAGE1_PID}" 2>/dev/null; do
        if [[ "${stop_sent}" != "true" ]] && [[ -e "${STOP_REQUESTED_FILE}" ]]; then
            stop_sent=true
            _log "Graceful stop requested; sending SIGTERM to Stage 1 (PID ${STAGE1_PID}) ..."
            kill -TERM "${STAGE1_PID}" 2>/dev/null || true
        fi
        read -r -t 0.5 _ < /dev/null || true
    done
    local rc=0
    wait "${STAGE1_PID}" || rc="${?}"
    STAGE1_PID=""
    if [[ "${stop_sent}" == "true" ]]; then
        _log "Stage 1 stopped cleanly (exit ${rc})."
        return 130
    fi
    return "${rc}"
}

_exec_stage1_build() {
    local args_str="${CLI_ARGS[*]:-}"
    if [[ "${SUBCMD}" == "all" ]]; then
        _log "Starting Stage 1: ./dev/build.sh${args_str:+ ${args_str}}"
        _exec_cancellable_stage1 ./dev/build.sh "${CLI_ARGS[@]}"
    else
        _log "Starting Stage 1: ./vector/vector build ${SUBCMD}${args_str:+ ${args_str}}"
        _exec_cancellable_stage1 ./vector/vector build "${SUBCMD}" "${CLI_ARGS[@]}"
    fi
}

_run_build() {
    _sync_repo
    if [[ -e "${STOP_REQUESTED_FILE}" ]]; then
        _log "Graceful stop requested after repo sync."
        exit 130
    fi
    _apply_config_and_keys
    _build_cli_args
    if [[ -c /dev/hvc0 ]]; then
        _live_shell_loop &
        LIVE_SHELL_PID="${!}"
        _log "Live chroot shell listener ready on /dev/hvc0."
    fi
    cd "${MATRIXOS_DIR}"
    _exec_stage1_build
    if [[ "${SUBCMD}" == "images" ]] || { [[ "${SUBCMD}" == "all" ]] && [[ "${SKIP_IMAGES}" != "true" ]]; }; then
        _export_artifacts
    fi
    _emit_chroots_list
    _emit_stage0_images_list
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
        grow-workspace)
            _run_grow_workspace
            ;;
        enter)
            _run_enter
            ;;
        shell)
            _run_shell
            ;;
        build)
            _run_build
            ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
