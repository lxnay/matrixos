#!/bin/bash
set -eu

BUILD_FILE="/usr/share/matrixos/seeder/metadata/build"

_is_seed() {
    local seed_prefix="${1}"
    local seed_name=$(cat "${BUILD_FILE}" | grep SEED_NAME= 2>/dev/null || echo "")
    [[ "${seed_name}" == *"${seed_prefix}"* ]] && return 0
    return 1
}

_is_bedrock() {
    _is_seed "bedrock"
}

_is_server() {
    _is_seed "server"
}

_is_gnome() {
    _is_seed "gnome"
}

_is_cosmic() {
    _is_seed "cosmic"
}

_is_kde() {
    _is_seed "kde"
}

_journalctl_boot() {
    # Pass -m (--merge) with an explicit _BOOT_ID filter instead of -b:
    # test.setupOS runs systemd-firstboot --reset which removes /etc/machine-id
    # (breaking plain `journalctl -b`), and journalctl rejects combining -m with -b.
    local boot_id=""
    if [ -r /proc/sys/kernel/random/boot_id ]; then
        boot_id=$(tr -d '-' < /proc/sys/kernel/random/boot_id || true)
    fi
    if [ -n "${boot_id}" ]; then
        journalctl -m --no-pager "${@}" "_BOOT_ID=${boot_id}" 2>&1 || true
    else
        journalctl -m --no-pager "${@}" 2>&1 || true
    fi
}

_dump_failed_units() {
    echo "Systemd manager state:"
    systemctl status --no-pager 2>&1 | head -n 10 || true

    echo "Failed systemd units:"
    systemctl list-units --all --state=failed --no-pager --plain --full 2>&1 || true

    local unit
    local units=()
    while read -r unit _; do
        if [[ -n "${unit}" ]]; then
            units+=("${unit}")
        fi
    done < <(systemctl list-units --all --state=failed --no-legend --no-pager --plain --full 2>/dev/null)

    if [ "${#units[@]}" -gt 0 ]; then
        for unit in "${units[@]}"; do
            echo "Status for failed unit ${unit}:"
            systemctl status --no-pager --full -- "${unit}" 2>&1 || true
            echo "Journal for failed unit ${unit}:"
            _journalctl_boot -n 100 --unit="${unit}"
        done
    else
        echo "No currently failed units; dumping boot error/warning journal entries:"
        _journalctl_boot -p warning..emerg -n 100
    fi
}

_dump_logs() {
    echo "Collecting systemctl status for debugging:"
    systemctl status --no-pager 2>&1 || true

    echo "Listing failed units:"
    systemctl list-units --all --state=failed --no-pager --plain --full 2>&1 || true

    echo "Journalctl -xb output:"
    _journalctl_boot -x

    echo "blkid output:"
    blkid 2>&1 || true

    echo "mount output:"
    mount 2>&1 || true

    echo "/proc/self/mountinfo output:"
    cat /proc/self/mountinfo 2>&1 || true
}

test.start_sshd() {
    systemctl start sshd || {
        echo "Failed to start sshd service"
        return 1
    }
}

test.etc_resolv_conf() {
    local resolv_conf="/etc/resolv.conf"

    local i=
    local found=
    for i in {1..10}; do
        if [[ -f "${resolv_conf}" ]] && ( cat "${resolv_conf}" > /dev/null ); then
            cat "${resolv_conf}"
            echo "resolv.conf found: ${resolv_conf}"
            found=1
            break
        fi
        sleep 2
    done

    if [ -z "${found}" ]; then
        echo "resolv.conf not found or invalid: ${resolv_conf}"
        return 1
    fi

    grep -q "nameserver" "${resolv_conf}" || {
        echo "No nameserver entry found in ${resolv_conf}"
        return 1
    }
}

test.build_file() {
    if [[ ! -f "${BUILD_FILE}" ]]; then
        echo "Build file not found: ${BUILD_FILE}"
        return 1
    fi
}

test.os_release() {
    local os_release="/etc/os-release"
    if [[ ! -f "${os_release}" ]]; then
        echo "os-release file not found: ${os_release}"
        return 1
    fi
    if ! grep -q "ID=" "${os_release}"; then
        echo "ID field not found in ${os_release}"
        return 1
    fi
    local matrixos_id="matrixos"
    if ! grep -q "${matrixos_id}" "${os_release}"; then
        echo "ID does not contain ${matrixos_id} in ${os_release}"
        cat "${os_release}" || echo "Failed to read ${os_release}"
        return 1
    fi
}

test.portage() {
    if ! command -v emerge > /dev/null 2>&1; then
        echo "emerge command not found, Portage may be broken"
        return 1
    fi
    if [ ! -e "/etc/portage/make.conf" ]; then
        echo "Portage /etc/portage/make.conf not found"
        return 1
    fi
}

test.wait_boot_complete() {
    echo "Waiting for boot to complete..."
    local status
    if ! status=$(systemctl is-system-running --wait); then
        status="${status:-unknown}"
        echo "System did not reach 'running' state, current state: ${status}"
        _dump_failed_units || true
        return 1
    fi
    echo "Boot complete, system is ${status}."
}

test.systemctl_status() {
    if ! systemctl is-active --quiet systemd-resolved; then
        echo "systemd-resolved service is not active"
        return 1
    fi

    local target
    target=$(systemctl get-default || true)
    if _is_bedrock || _is_server; then
        if ! systemctl is-active --quiet systemd-networkd; then
            echo "systemd-networkd service is not active"
            return 1
        fi
        if [[ "${target}" != "multi-user.target" ]]; then
            echo "Expected default target to be multi-user.target, but got ${target}"
            return 1
        fi
    fi
    if _is_gnome || _is_cosmic || _is_kde; then
        if ! systemctl is-active --quiet NetworkManager; then
            echo "NetworkManager service is not active"
            return 1
        fi
        if [[ "${target}" != "graphical.target" ]]; then
            echo "Expected default target to be graphical.target, but got ${target}"
            return 1
        fi
    fi
    if _is_gnome; then
        if ! systemctl is-active --quiet gdm; then
            echo "gdm service is not active"
            return 1
        fi
    fi
    if _is_kde; then
        if ! systemctl is-active --quiet sddm; then
            echo "sddm service is not active"
            return 1
        fi
    fi
}

test.ostree_status() {
    if ! ostree admin status > /dev/null 2>&1; then
        echo "ostree admin status command failed"
        return 1
    fi

    local remotes=
    remotes=$(ostree remote list --show-urls || echo "")
    if [[ -z "${remotes}" ]]; then
        echo "No ostree remotes found"
        return 1
    fi
    if ! echo "${remotes}" | grep -q "origin"; then
        echo "Expected ostree remote 'origin' not found"
        return 1
    fi
    if ! echo "${remotes}" | grep -q "matrixos"; then
        echo "Expected ostree remote 'matrixos' not found"
        return 1
    fi
}

test.fs_preservation() {
    local actual=""

    # Directory modes (/sysroot must be 755, /tmp and /var/tmp sticky 1777).
    local dir_spec=""
    for dir_spec in "/sysroot:755" "/tmp:1777" "/var/tmp:1777"; do
        local dir_path="${dir_spec%:*}"
        local want_mode="${dir_spec#*:}"
        actual=$(stat -c '%a' -- "${dir_path}")
        if [[ "${actual}" != "${want_mode}" ]]; then
            echo "Unexpected mode for ${dir_path}: got ${actual}, want ${want_mode}"
            return 1
        fi
    done

    # Setuid root binaries.
    local bin=""
    for bin in /usr/bin/su /usr/bin/passwd /usr/bin/mount /usr/bin/umount /usr/bin/newuidmap /usr/bin/newgidmap; do
        if [[ ! -e "${bin}" ]]; then
            echo "Missing expected setuid binary: ${bin}"
            return 1
        fi
        actual=$(stat -c '%a %u:%g' -- "${bin}")
        if [[ "${actual}" != "4755 0:0" ]]; then
            echo "Unexpected mode/owner for ${bin}: got ${actual}, want 4755 0:0"
            return 1
        fi
    done
    if [[ -e /usr/bin/sudo ]]; then
        actual=$(stat -c '%a %u:%g' -- /usr/bin/sudo)
        if [[ "${actual}" != "4755 0:0" ]]; then
            echo "Unexpected mode/owner for /usr/bin/sudo: got ${actual}, want 4755 0:0"
            return 1
        fi
    fi

    # Setgid and non-root-group service binaries.
    actual=$(stat -c '%a %U:%G' -- /usr/bin/unix_chkpwd)
    if [[ "${actual}" != "2755 root:shadow" ]]; then
        echo "Unexpected mode/owner for /usr/bin/unix_chkpwd: got ${actual}, want 2755 root:shadow"
        return 1
    fi
    if [[ -e /usr/libexec/dbus-daemon-launch-helper ]]; then
        actual=$(stat -c '%a %U:%G' -- /usr/libexec/dbus-daemon-launch-helper)
        if [[ "${actual}" != "4110 root:messagebus" ]]; then
            echo "Unexpected mode/owner for /usr/libexec/dbus-daemon-launch-helper: got ${actual}, want 4110 root:messagebus"
            return 1
        fi
    fi

    # File capabilities and raw 20-byte v2 security.capability xattr.
    local ping_cap=""
    ping_cap=$(getcap /usr/bin/ping 2>/dev/null || true)
    if [[ "${ping_cap}" != *"cap_net_raw"* ]]; then
        echo "Missing cap_net_raw on /usr/bin/ping: got '${ping_cap}'"
        return 1
    fi
    if command -v getfattr >/dev/null 2>&1; then
        local ping_xattr=""
        ping_xattr=$(getfattr -d -m '^security\.capability$' -e hex /usr/bin/ping 2>/dev/null || true)
        if ! [[ "${ping_xattr}" =~ security\.capability=0x00000002[0-9a-f]{32}([^0-9a-f]|$) ]]; then
            echo "Expected 20-byte v2 security.capability on /usr/bin/ping, got: ${ping_xattr}"
            return 1
        fi
    fi

    # Zero leaked host subuids/subgids (>= 65536).
    local bad_uids=""
    bad_uids=$(find /usr /etc /var -xdev \( -uid +65535 -o -gid +65535 \) 2>/dev/null | head -n 5 || true)
    if [[ -n "${bad_uids}" ]]; then
        echo "Found leaked high UIDs/GIDs (>= 65536):"
        echo "${bad_uids}"
        return 1
    fi

    # OSTree hardlink preservation.
    local bash_nlink=""
    bash_nlink=$(stat -c '%h' -- /usr/bin/bash)
    if [[ "${bash_nlink}" -lt 2 ]]; then
        echo "Expected /usr/bin/bash hardlink count >= 2, got ${bash_nlink}"
        return 1
    fi

    # Btrfs reflink support on /var/tmp.
    local ref_tmp=""
    ref_tmp=$(mktemp -d /var/tmp/reflink-test.XXXXXX)
    if ! dd if=/dev/urandom of="${ref_tmp}/src" bs=1M count=1 status=none; then
        rm -rf -- "${ref_tmp}"
        echo "failed to create reflink test file in ${ref_tmp}"
        return 1
    fi
    local ref_rc=0
    cp --reflink=always -- "${ref_tmp}/src" "${ref_tmp}/dst" || ref_rc=$?
    rm -rf -- "${ref_tmp}"
    if [[ "${ref_rc}" -ne 0 ]]; then
        echo "cp --reflink=always failed on /var/tmp"
        return 1
    fi

    # Verify systemd-growfs-root.service expanded /sysroot to fill its block device.
    local root_src=""
    root_src=$(findmnt -n -o SOURCE /sysroot 2>/dev/null || findmnt -n -o SOURCE / 2>/dev/null || true)
    root_src="${root_src%%\[*}"
    if [[ ! -b "${root_src}" ]]; then
        echo "Expected block device backing /sysroot, got '${root_src}'"
        return 1
    fi
    local dev_bytes=""
    local fs_bytes=""
    if ! dev_bytes=$(blockdev --getsize64 "${root_src}"); then
        echo "Failed to determine block device size for ${root_src}"
        return 1
    fi
    if ! fs_bytes=$(df -B1 --output=size /sysroot | tail -n 1 | tr -d '[:space:]'); then
        echo "Failed to determine filesystem size for /sysroot"
        return 1
    fi
    if ! [[ "${dev_bytes}" =~ ^[0-9]+$ ]] || ! [[ "${fs_bytes}" =~ ^[0-9]+$ ]] || [[ "${dev_bytes}" -le 0 ]]; then
        echo "Invalid growfs size values: dev_bytes='${dev_bytes}' fs_bytes='${fs_bytes}'"
        return 1
    fi
    local min_bytes=$(( dev_bytes * 90 / 100 ))
    if [[ "${fs_bytes}" -lt "${min_bytes}" ]]; then
        echo "Root filesystem did not grow to fill ${root_src}: fs_bytes=${fs_bytes} < 90% of dev_bytes=${dev_bytes} (${min_bytes})"
        return 1
    fi
}

test.flatpak() {
    if _is_gnome || _is_cosmic || _is_kde; then
        if ! flatpak remotes -d | grep ^flathub; then
            echo "flatpak remotes command failed"
            return 1
        fi
    fi
}

test.custom_profile() {
    if [[ ! -f /var/lib/extensions/matrixos-custom.raw ]]; then
        return 0
    fi
    if ! systemctl is-active --quiet systemd-sysext.service; then
        echo "systemd-sysext.service is not active with matrixos-custom.raw present"
        return 1
    fi
    local ext_list
    ext_list=$(systemd-sysext list 2>/dev/null || systemd-sysext status 2>/dev/null || true)
    if ! echo "${ext_list}" | grep -q "matrixos-custom"; then
        echo "matrixos-custom extension not reported by systemd-sysext: ${ext_list}"
        return 1
    fi
    if [[ ! -w /etc ]]; then
        echo "/etc is not writable with custom profile active"
        return 1
    fi
}

test.setupOS() {
    vector setupOS \
        --skip-encryption \
        --skip-passwords \
        --locale en_US.UTF-8 \
        --keymap us \
        --timezone Europe/London \
        --hostname testvm-$RANDOM
}

test.jailbreak() {
    echo "Testing jailbreak functionality... This is a one way ticket to hell."
    vector jailbreak \
        --yolo-skip-full-branch-check \
        --yolo-skip-destroy-confirmation
}


main() {
    cd /

    local failed_tests=()
    local tests=(
        test.start_sshd
        test.wait_boot_complete
        test.etc_resolv_conf
        test.build_file
        test.os_release
        test.portage
        test.systemctl_status
        test.ostree_status
        test.fs_preservation
        test.flatpak
        test.custom_profile
        test.setupOS
        test.jailbreak
    )

    local exit_st=0
    local test_f=
    for test_f in "${tests[@]}"; do
        if ! "${test_f}"; then
            echo "Test failed: ${test_f}"
            failed_tests+=("${test_f}")
            exit_st=1
        else
            echo "Test passed: ${test_f}"
        fi
    done

    if [ "${exit_st}" != "0" ]; then
        echo "One or more tests failed. Collecting logs for debugging."
        _dump_logs || true
        echo "Failed tests: ${failed_tests[*]}"
    fi

    return "${exit_st}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
