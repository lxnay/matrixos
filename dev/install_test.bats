#!/usr/bin/env bats
# Unit tests for dev/install.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export TEST_TMPDIR
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/matrixos"
    mkdir -p "${MATRIXOS_DEV_DIR}/dev"
    touch "${MATRIXOS_DEV_DIR}/.matrixos"

    export SUBUID_FILE="${TEST_TMPDIR}/subuid"
    export SUBGID_FILE="${TEST_TMPDIR}/subgid"
    export SYSCTL_FILE="${TEST_TMPDIR}/99-matrixos-rootless.conf"
    export SYSTEMD_DELEGATE_FILE="${TEST_TMPDIR}/delegate.conf"
    export PROC_SYS_DIR="${TEST_TMPDIR}/proc_sys"
    export SYSTEMD_RUN_MARKER="${TEST_TMPDIR}/run_systemd"
    export CGROUP_ROOT="${TEST_TMPDIR}/cgroup"
    export SELF_CGROUP_FILE="${TEST_TMPDIR}/self_cgroup"
    export CPUINFO_FILE="${TEST_TMPDIR}/cpuinfo"
    export KVM_DEVICE="${TEST_TMPDIR}/kvm"
    export TARGET_ARCH="x86_64"
    export REFLINK_PROBE_DIR="${MATRIXOS_DEV_DIR}"
    export REAL_CP
    REAL_CP="$(command -v cp)"
    export STUB_REFLINK_RC="0"
    mkdir -p "${PROC_SYS_DIR}/kernel" "${PROC_SYS_DIR}/user" "${SYSTEMD_RUN_MARKER}" "${CGROUP_ROOT}"
    printf 'flags\t: fpu svm\n' > "${CPUINFO_FILE}"
    touch "${KVM_DEVICE}"
    chmod 0666 "${KVM_DEVICE}"

    touch "${SUBUID_FILE}" "${SUBGID_FILE}"

    local tmp="${TEST_TMPDIR}/_install.sh"
    sed '/^main "\${@}"$/d' "${BATS_TEST_DIRNAME}/install.sh" > "${tmp}"
    source "${tmp}"

    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    export PATH="${STUB_BIN}:${PATH}"

    cat > "${STUB_BIN}/cp" << 'EOF'
#!/bin/bash
for arg in "${@}"; do
    if [ "${arg}" = "--reflink=always" ]; then
        exit "${STUB_REFLINK_RC:-0}"
    fi
done
exec "${REAL_CP}" "${@}"
EOF
    chmod 0755 "${STUB_BIN}/cp"

    for cmd in unshare newuidmap newgidmap; do
        cat > "${STUB_BIN}/${cmd}" << 'EOF'
#!/bin/bash
exit 0
EOF
        chmod 4755 "${STUB_BIN}/${cmd}" 2>/dev/null || chmod 0755 "${STUB_BIN}/${cmd}"
    done
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "install: _subid_entry_status matches username with >= 65536" {
    echo "alice:100000:65536" > "${SUBUID_FILE}"
    run _subid_entry_status "${SUBUID_FILE}" "alice" "1000" 65536
    [ "$status" -eq 0 ]
}

@test "install: _subid_entry_status matches numeric uid" {
    echo "1000:100000:65536" > "${SUBUID_FILE}"
    run _subid_entry_status "${SUBUID_FILE}" "alice" "1000" 65536
    [ "$status" -eq 0 ]
}

@test "install: _subid_entry_status rejects short range" {
    echo "alice:100000:1000" > "${SUBUID_FILE}"
    run _subid_entry_status "${SUBUID_FILE}" "alice" "1000" 65536
    [ "$status" -ne 0 ]
}

@test "install: _subid_entry_status ignores comments and blank lines" {
    cat > "${SUBUID_FILE}" << 'EOF'
# alice:100000:65536

bob:200000:65536
EOF
    run _subid_entry_status "${SUBUID_FILE}" "alice" "1000" 65536
    [ "$status" -ne 0 ]
}

@test "install: _find_free_subid_start returns 100000 when empty" {
    run _find_free_subid_start "${SUBUID_FILE}" "${SUBGID_FILE}" 65536
    [ "$status" -eq 0 ]
    [ "$output" = "100000" ]
}

@test "install: _find_free_subid_start skips overlapping ranges across both files" {
    echo "bob:100000:65536" > "${SUBUID_FILE}"
    echo "carol:165536:65536" > "${SUBGID_FILE}"
    run _find_free_subid_start "${SUBUID_FILE}" "${SUBGID_FILE}" 65536
    [ "$status" -eq 0 ]
    [ "$output" = "231072" ]
}

@test "install: _validate_target_user rejects root in apply mode" {
    run _validate_target_user "root" "0"
    [ "$status" -eq 1 ]
    [[ "$output" == *"refusing to check or configure rootless builds for user 'root'"* ]]
}

@test "install: _validate_target_user rejects invalid characters" {
    run _validate_target_user "bad;user" "1"
    [ "$status" -eq 1 ]
    [[ "$output" == *"invalid target username"* ]]
}

@test "install: _check_or_configure_sysctls fails check when userns disabled" {
    echo "0" > "${PROC_SYS_DIR}/kernel/unprivileged_userns_clone"
    run _check_or_configure_sysctls "1"
    [ "$status" -eq 1 ]
    [[ "$output" == *"unprivileged_userns_clone is 0"* ]]
}

@test "install: _check_or_configure_sysctls fails check when max_user_namespaces too low" {
    echo "100" > "${PROC_SYS_DIR}/user/max_user_namespaces"
    run _check_or_configure_sysctls "1"
    [ "$status" -eq 1 ]
    [[ "$output" == *"max_user_namespaces"* ]]
}

@test "install: _check_or_configure_sysctls warns on apparmor restriction" {
    echo "1" > "${PROC_SYS_DIR}/kernel/apparmor_restrict_unprivileged_userns"
    run _check_or_configure_sysctls "1"
    [ "$status" -eq 0 ]
    [[ "$output" == *"apparmor_restrict_unprivileged_userns"* ]]
}

@test "install: _check_or_configure_sysctls writes sysctl file in apply mode" {
    echo "0" > "${PROC_SYS_DIR}/kernel/unprivileged_userns_clone"
    echo "100" > "${PROC_SYS_DIR}/user/max_user_namespaces"
    cat > "${STUB_BIN}/sysctl" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${STUB_BIN}/sysctl"

    run _check_or_configure_sysctls "0"
    [ "$status" -eq 0 ]
    grep -q "kernel.unprivileged_userns_clone = 1" "${SYSCTL_FILE}"
    grep -q "user.max_user_namespaces = 28633" "${SYSCTL_FILE}"
}

@test "install: _write_file_if_changed is idempotent" {
    local target="${TEST_TMPDIR}/out.conf"
    run _write_file_if_changed "${target}" 0644 "hello"
    [ "$status" -eq 0 ]
    run _write_file_if_changed "${target}" 0644 "hello"
    [ "$status" -eq 1 ]
    run _write_file_if_changed "${target}" 0644 "world"
    [ "$status" -eq 0 ]
    [ "$(cat "${target}")" = "world" ]
}

@test "install: _check_or_configure_systemd_delegation writes drop-in idempotently" {
    cat > "${STUB_BIN}/systemctl" << 'EOF'
#!/bin/bash
echo "systemctl $*" >> "${TEST_TMPDIR}/systemctl.log"
exit 0
EOF
    chmod +x "${STUB_BIN}/systemctl"

    run _check_or_configure_systemd_delegation "lxnay" "1000" "0"
    [ "$status" -eq 0 ]
    grep -q "Delegate=cpu cpuset io memory pids" "${SYSTEMD_DELEGATE_FILE}"
    grep -q "daemon-reload" "${TEST_TMPDIR}/systemctl.log"

    rm -f "${TEST_TMPDIR}/systemctl.log"
    run _check_or_configure_systemd_delegation "lxnay" "1000" "0"
    [ "$status" -eq 0 ]
    [ ! -f "${TEST_TMPDIR}/systemctl.log" ]
}

@test "install: _check_or_configure_workspace_dirs detects unwritable directory in check mode" {
    if [ "$(id -u)" -eq 0 ]; then
        skip "root bypasses DAC write checks on 0555 directories"
    fi
    local cur_uid
    cur_uid=$(id -u)
    mkdir -p "${MATRIXOS_DEV_DIR}/locks"
    chmod 0555 "${MATRIXOS_DEV_DIR}/locks"
    run _check_or_configure_workspace_dirs "lxnay" "users" "${cur_uid}" "1"
    chmod 0755 "${MATRIXOS_DEV_DIR}/locks"
    [ "$status" -eq 1 ]
    [[ "$output" == *"not writable"* ]]
}

@test "install: _check_or_configure_workspace_dirs detects unwritable release dirs in check mode" {
    if [ "$(id -u)" -eq 0 ]; then
        skip "root bypasses DAC write checks on 0555 directories"
    fi
    local cur_uid
    cur_uid=$(id -u)
    local rel_dir=""
    for rel_dir in "ostree" "ostree/repo" "out/ostree-gpg-private" "out/images" "out/mounts"; do
        mkdir -p "${MATRIXOS_DEV_DIR}/${rel_dir}"
        chmod 0555 "${MATRIXOS_DEV_DIR}/${rel_dir}"
        run _check_or_configure_workspace_dirs "lxnay" "users" "${cur_uid}" "1"
        chmod 0755 "${MATRIXOS_DEV_DIR}/${rel_dir}"
        [ "$status" -eq 1 ]
        [[ "$output" == *"${rel_dir}"* ]]
        [[ "$output" == *"not writable"* ]]
    done
}

@test "install: _subid_entry_status checks only first matching entry" {
    printf 'alice:100000:1000\nalice:200000:65536\n' > "${SUBUID_FILE}"
    local rc=0
    _subid_entry_status "${SUBUID_FILE}" "alice" "1000" 65536 || rc=$?
    [ "$rc" -eq 2 ]
}

@test "install: _append_subid_line adds missing newline before appending" {
    printf 'bob:100000:65536' > "${SUBUID_FILE}"
    run _append_subid_line "${SUBUID_FILE}" "alice" "165536" "65536"
    [ "$status" -eq 0 ]
    [ "$(wc -l < "${SUBUID_FILE}")" -eq 2 ]
    [ "$(head -n1 "${SUBUID_FILE}")" = "bob:100000:65536" ]
    [ "$(tail -n1 "${SUBUID_FILE}")" = "alice:165536:65536" ]
}

@test "install: _check_or_configure_workspace_dirs rejects missing .matrixos marker" {
    rm -f "${MATRIXOS_DEV_DIR}/.matrixos"
    run _check_or_configure_workspace_dirs "lxnay" "users" "$(id -u)" "1"
    [ "$status" -eq 1 ]
    [[ "$output" == *".matrixos"* ]]
}

@test "install: _check_or_configure_sysctls preserves existing applicable keys" {
    echo "0" > "${PROC_SYS_DIR}/kernel/unprivileged_userns_clone"
    echo "28633" > "${PROC_SYS_DIR}/user/max_user_namespaces"
    cat > "${STUB_BIN}/sysctl" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${STUB_BIN}/sysctl"
    run _check_or_configure_sysctls "0"
    [ "$status" -eq 0 ]
    grep -q "kernel.unprivileged_userns_clone = 1" "${SYSCTL_FILE}"
    grep -q "user.max_user_namespaces = 28633" "${SYSCTL_FILE}"
}

@test "install: main refuses apply mode when non-root" {
    local cur_user
    cur_user=$(id -un)
    if [ "$(id -u)" -eq 0 ]; then
        skip "must run as non-root"
    fi
    run main --user "${cur_user}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"must be run as root"* ]]
}

@test "install: main --check fails cleanly when subuid is empty" {
    local cur_user
    cur_user=$(id -un)
    run main --check --user "${cur_user}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"Rootless build prerequisites are missing"* ]]
}

@test "install: main --check rejects root user" {
    run main --check --user root
    [ "$status" -eq 1 ]
    [[ "$output" == *"refusing to check or configure rootless builds for user 'root'"* ]]
}

@test "install: main --check succeeds when prerequisites are satisfied" {
    local cur_user
    cur_user=$(id -un)
    echo "${cur_user}:100000:65536" > "${SUBUID_FILE}"
    echo "${cur_user}:100000:65536" > "${SUBGID_FILE}"

    # Fake _has_file_privilege in case tmpfs is mounted nosuid.
    _has_file_privilege() { return 0; }

    run main --check --user "${cur_user}"
    [ "$status" -eq 0 ]
    [[ "$output" == *"OK: rootless build prerequisites satisfied"* ]]
}

@test "install: _check_reflink_support passes and cleans up temp dir" {
    STUB_REFLINK_RC=0 run _check_reflink_support
    [ "$status" -eq 0 ]
    local leftover=""
    leftover=$(find "${MATRIXOS_DEV_DIR}" -maxdepth 1 -name '.matrixos-reflink-check.*')
    [ -z "${leftover}" ]
}

@test "install: _check_reflink_support fails with actionable message and cleans up" {
    STUB_REFLINK_RC=1 run _check_reflink_support
    [ "$status" -eq 1 ]
    [[ "$output" == *"does not support reflinks"* ]]
    [[ "$output" == *"btrfs"* ]]
    [[ "$output" == *"XFS"* ]]
    [[ "$output" == *"bcachefs"* ]]
    local leftover=""
    leftover=$(find "${MATRIXOS_DEV_DIR}" -maxdepth 1 -name '.matrixos-reflink-check.*')
    [ -z "${leftover}" ]
}

@test "install: main --check fails when reflink support is missing" {
    local cur_user
    cur_user=$(id -un)
    echo "${cur_user}:100000:65536" > "${SUBUID_FILE}"
    echo "${cur_user}:100000:65536" > "${SUBGID_FILE}"
    _has_file_privilege() { return 0; }

    STUB_REFLINK_RC=1 run main --check --user "${cur_user}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"does not support reflinks"* ]]
}

@test "install: _check_virtualization warns with nested-virt hint when vmx/svm absent" {
    printf 'flags\t: fpu sse4_2\n' > "${CPUINFO_FILE}"
    run _check_virtualization "$(id -un)" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [[ "$output" == *"vmx/svm"* ]]
    [[ "$output" == *"kvm_amd.nested=1"* ]]
    [[ "$output" == *"Imager.ImageTests=false"* ]]
}

@test "install: _check_virtualization warns when /dev/kvm is missing" {
    rm -f "${KVM_DEVICE}"
    run _check_virtualization "$(id -un)" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [[ "$output" == *"${KVM_DEVICE} is missing"* ]]
}

@test "install: _check_virtualization is quiet when svm and /dev/kvm are usable" {
    run _check_virtualization "$(id -un)" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [ -z "${output}" ]
}

@test "install: _check_or_configure_systemd_delegation accepts direct delegated cgroup v2 without systemd" {
    rm -rf "${SYSTEMD_RUN_MARKER}"
    mkdir -p "${CGROUP_ROOT}/builder.slice/session.scope"
    : > "${CGROUP_ROOT}/builder.slice/cgroup.procs"
    printf 'cpuset cpu io memory pids\n' > "${CGROUP_ROOT}/builder.slice/cgroup.controllers"
    printf '0::/builder.slice/session.scope\n' > "${SELF_CGROUP_FILE}"

    run _check_or_configure_systemd_delegation "builder" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [ -z "${output}" ]
}

@test "install: _check_or_configure_systemd_delegation warns only on missing cpuset in direct cgroup v2" {
    rm -rf "${SYSTEMD_RUN_MARKER}"
    mkdir -p "${CGROUP_ROOT}/builder.slice/session.scope"
    : > "${CGROUP_ROOT}/builder.slice/cgroup.procs"
    printf 'cpu io memory pids\n' > "${CGROUP_ROOT}/builder.slice/cgroup.controllers"
    printf '0::/builder.slice/session.scope\n' > "${SELF_CGROUP_FILE}"

    run _check_or_configure_systemd_delegation "builder" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [[ "$output" == *"cpuset controller not delegated"* ]]
    [[ "$output" != *"systemd not detected"* ]]
}

@test "install: _check_or_configure_systemd_delegation warns when neither direct delegation nor systemd exists" {
    rm -rf "${SYSTEMD_RUN_MARKER}"
    printf '0::/\n' > "${SELF_CGROUP_FILE}"

    run _check_or_configure_systemd_delegation "builder" "$(id -u)" "1"
    [ "$status" -eq 0 ]
    [[ "$output" == *"systemd not detected"* ]]
}
