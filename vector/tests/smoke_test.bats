#!/usr/bin/env bats

SMOKE_SCRIPT="${BATS_TEST_DIRNAME}/smoke.sh"
COMMON_SMOKE_WRAPPER="${BATS_TEST_DIRNAME}/../../image/tests/matrixos/amd64/common/00-smoke.sh"

setup() {
    TMP_DIR="$(mktemp -d)"
    # shellcheck source=vector/tests/smoke.sh
    source "${SMOKE_SCRIPT}"
}

teardown() {
    rm -rf -- "${TMP_DIR}"
}

# Helper running _nested_vm_args under strict set -eu so errexit failures are caught.
_run_nested_vm_args_strict() {
    bash -c 'set -eu; source "$1"; shift; _nested_vm_args "$@"' _ "${SMOKE_SCRIPT}" "${@}"
}

# --- _is_nested_vm ---

@test "_is_nested_vm returns 0 when cpuinfo contains hypervisor flag" {
    local cpuinfo="${TMP_DIR}/cpuinfo"
    local dmi="${TMP_DIR}/sys_vendor"
    printf 'flags\t\t: fpu vme hypervisor sse\n' > "${cpuinfo}"
    printf 'LENOVO\n' > "${dmi}"

    run _is_nested_vm "${cpuinfo}" "${dmi}"
    [ "${status}" -eq 0 ]
}

@test "_is_nested_vm returns 0 for VM DMI vendors (including padded and innotek GmbH)" {
    local cpuinfo="${TMP_DIR}/cpuinfo"
    local dmi="${TMP_DIR}/sys_vendor"
    printf 'flags\t\t: fpu vme sse\n' > "${cpuinfo}"

    local vendor=""
    for vendor in "QEMU" "QEMU   " "KVM" "VMware, Inc." "Bochs" "Red Hat" "Microsoft Corporation" "innotek GmbH" "VirtualBox" "Xen"; do
        printf '%s\n' "${vendor}" > "${dmi}"
        run _is_nested_vm "${cpuinfo}" "${dmi}"
        [ "${status}" -eq 0 ]
    done
}

@test "_is_nested_vm returns 1 for bare-metal cpuinfo and non-VM DMI vendor" {
    local cpuinfo="${TMP_DIR}/cpuinfo"
    local dmi="${TMP_DIR}/sys_vendor"
    printf 'flags\t\t: fpu vme sse avx2\n' > "${cpuinfo}"
    printf 'LENOVO\n' > "${dmi}"

    run _is_nested_vm "${cpuinfo}" "${dmi}"
    [ "${status}" -eq 1 ]
}

@test "_is_nested_vm returns 1 when cpuinfo and dmi files are missing" {
    run _is_nested_vm "${TMP_DIR}/missing-cpuinfo" "${TMP_DIR}/missing-dmi"
    [ "${status}" -eq 1 ]
}

@test "_is_nested_vm rejects substring false positives for hypervisor flag" {
    local cpuinfo="${TMP_DIR}/cpuinfo"
    local dmi="${TMP_DIR}/sys_vendor"
    printf 'flags\t\t: fpu myhypervisor hypervisor2 sse\n' > "${cpuinfo}"
    printf 'LENOVO\n' > "${dmi}"

    run _is_nested_vm "${cpuinfo}" "${dmi}"
    [ "${status}" -eq 1 ]
}

# --- _nested_vm_args ---

@test "_nested_vm_args sets timeouts plus memory and cpu caps for tight Stage 0 host" {
    local meminfo="${TMP_DIR}/meminfo"
    printf 'MemTotal:       10485760 kB\n' > "${meminfo}"

    run _run_nested_vm_args_strict "${meminfo}" 6
    [ "${status}" -eq 0 ]
    [ "${lines[0]}" = "-wait_boot=300s" ]
    [ "${lines[1]}" = "-wait_tests=300s" ]
    [ "${lines[2]}" = "-max_run_time=660s" ]
    [ "${lines[3]}" = "-memory=2G" ]
    [ "${lines[4]}" = "-cpus=2" ]
    [ "${#lines[@]}" -eq 5 ]
}

@test "_nested_vm_args clamps cpus to 1 on single-vCPU nested VM and 2 on dual-vCPU" {
    local meminfo="${TMP_DIR}/meminfo"
    printf 'MemTotal:        8388608 kB\n' > "${meminfo}"

    run _run_nested_vm_args_strict "${meminfo}" 1
    [ "${status}" -eq 0 ]
    [ "${lines[3]}" = "-memory=2G" ]
    [ "${lines[4]}" = "-cpus=1" ]
    [ "${#lines[@]}" -eq 5 ]

    run _run_nested_vm_args_strict "${meminfo}" 2
    [ "${status}" -eq 0 ]
    [ "${lines[3]}" = "-memory=2G" ]
    [ "${lines[4]}" = "-cpus=2" ]
    [ "${#lines[@]}" -eq 5 ]
}

@test "_nested_vm_args sets only timeout flags at ample RAM/CPU boundaries" {
    local meminfo="${TMP_DIR}/meminfo"
    printf 'MemTotal:       16777216 kB\n' > "${meminfo}"

    run _run_nested_vm_args_strict "${meminfo}" 7
    [ "${status}" -eq 0 ]
    [ "${lines[0]}" = "-wait_boot=300s" ]
    [ "${lines[1]}" = "-wait_tests=300s" ]
    [ "${lines[2]}" = "-max_run_time=660s" ]
    [ "${#lines[@]}" -eq 3 ]
}

@test "_nested_vm_args handles missing or malformed meminfo under set -eu" {
    local meminfo="${TMP_DIR}/meminfo"
    printf 'MemTotal:       notanumber kB\n' > "${meminfo}"

    run _run_nested_vm_args_strict "${meminfo}" 16
    [ "${status}" -eq 0 ]
    [ "${#lines[@]}" -eq 3 ]

    run _run_nested_vm_args_strict "${TMP_DIR}/missing-meminfo" 16
    [ "${status}" -eq 0 ]
    [ "${#lines[@]}" -eq 3 ]
}

# --- 00-smoke.sh wrapper ---

@test "00-smoke.sh dumps last 60 CR-stripped lines to stderr and preserves exit code on failure" {
    local dev_dir="${TMP_DIR}/dev"
    local logs_dir="${TMP_DIR}/logs"
    local img="${TMP_DIR}/test.img"
    mkdir -p "${dev_dir}/vector/tests" "${logs_dir}"
    touch "${img}"

    cat > "${dev_dir}/vector/tests/smoke.sh" << 'EOF'
#!/bin/bash
set -eu
for i in $(seq 1 80); do
    printf 'line %02d\r\n' "${i}"
done
exit 42
EOF
    chmod +x "${dev_dir}/vector/tests/smoke.sh"

    local stderr_file="${TMP_DIR}/stderr"
    run env MATRIXOS_DEV_DIR="${dev_dir}" MATRIXOS_LOGS_DIR="${logs_dir}" IMAGE_PATH="${img}" REF="matrixos/amd64/dev/kde" \
        bash -c '"$1" 2>"$2"' _ "${COMMON_SMOKE_WRAPPER}" "${stderr_file}"
    [ "${status}" -eq 42 ]

    local stderr_content=""
    stderr_content="$(cat "${stderr_file}")"
    [[ "${stderr_content}" == *"--- last 60 lines of VM test log ("* ]]
    [[ "${stderr_content}" == *"--- end of VM test log ---"* ]]
    [[ "${stderr_content}" == *"line 21"* ]]
    [[ "${stderr_content}" == *"line 80"* ]]
    [[ "${stderr_content}" != *"line 01"* ]]
    [[ "${stderr_content}" != *"line 20"* ]]
    [[ "${stderr_content}" != *$'\r'* ]]
}

@test "00-smoke.sh handles empty log and missing trailing newline on failure" {
    local dev_dir="${TMP_DIR}/dev"
    local logs_dir="${TMP_DIR}/logs"
    local img="${TMP_DIR}/test.img"
    mkdir -p "${dev_dir}/vector/tests" "${logs_dir}"
    touch "${img}"

    cat > "${dev_dir}/vector/tests/smoke.sh" << 'EOF'
#!/bin/bash
exit 17
EOF
    chmod +x "${dev_dir}/vector/tests/smoke.sh"

    local stderr_file="${TMP_DIR}/stderr"
    run env MATRIXOS_DEV_DIR="${dev_dir}" MATRIXOS_LOGS_DIR="${logs_dir}" IMAGE_PATH="${img}" REF="matrixos/amd64/dev/kde" \
        bash -c '"$1" 2>"$2"' _ "${COMMON_SMOKE_WRAPPER}" "${stderr_file}"
    [ "${status}" -eq 17 ]
    grep -Fq -- "(VM test log is empty)" "${stderr_file}"
    grep -Fq -- "--- end of VM test log ---" "${stderr_file}"

    cat > "${dev_dir}/vector/tests/smoke.sh" << 'EOF'
#!/bin/bash
printf 'no-newline-last-line'
exit 19
EOF
    chmod +x "${dev_dir}/vector/tests/smoke.sh"

    : > "${stderr_file}"
    run env MATRIXOS_DEV_DIR="${dev_dir}" MATRIXOS_LOGS_DIR="${logs_dir}" IMAGE_PATH="${img}" REF="matrixos/amd64/dev/kde" \
        bash -c '"$1" 2>"$2"' _ "${COMMON_SMOKE_WRAPPER}" "${stderr_file}"
    [ "${status}" -eq 19 ]
    grep -Fxq -- "no-newline-last-line" "${stderr_file}"
    grep -Fxq -- "--- end of VM test log ---" "${stderr_file}"
}

@test "00-smoke.sh succeeds quietly without dumping log tail when smoke.sh passes" {
    local dev_dir="${TMP_DIR}/dev"
    local logs_dir="${TMP_DIR}/logs"
    local img="${TMP_DIR}/test.img"
    mkdir -p "${dev_dir}/vector/tests" "${logs_dir}"
    touch "${img}"

    cat > "${dev_dir}/vector/tests/smoke.sh" << 'EOF'
#!/bin/bash
echo "all good"
exit 0
EOF
    chmod +x "${dev_dir}/vector/tests/smoke.sh"

    local stderr_file="${TMP_DIR}/stderr"
    run env MATRIXOS_DEV_DIR="${dev_dir}" MATRIXOS_LOGS_DIR="${logs_dir}" IMAGE_PATH="${img}" REF="matrixos/amd64/dev/kde" \
        bash -c '"$1" 2>"$2"' _ "${COMMON_SMOKE_WRAPPER}" "${stderr_file}"
    [ "${status}" -eq 0 ]
    [ ! -s "${stderr_file}" ]
}

# --- smoke.sh end-to-end ---

@test "smoke.sh invokes ./vector dev vm with defaults, handles spaces, and appends caller flags last" {
    local fake_vec="${TMP_DIR}/vector"
    local img="${TMP_DIR}/matrixos test.img"
    local stdout_file="${TMP_DIR}/stdout"
    local stderr_file="${TMP_DIR}/stderr"
    mkdir -p "${fake_vec}/tests"
    cp "${SMOKE_SCRIPT}" "${fake_vec}/tests/smoke.sh"
    chmod +x "${fake_vec}/tests/smoke.sh"
    touch "${img}"

    cat > "${fake_vec}/vector" << 'EOF'
#!/bin/bash
printf '%s\n' "$@"
EOF
    chmod +x "${fake_vec}/vector"

    run bash -c '"$1" "$2" -wait_boot=45s -memory=6G >"$3" 2>"$4"' _ \
        "${fake_vec}/tests/smoke.sh" "${img}" "${stdout_file}" "${stderr_file}"
    [ "${status}" -eq 0 ]

    local out_lines=()
    mapfile -t out_lines < "${stdout_file}"
    [ "${out_lines[0]}" = "dev" ]
    [ "${out_lines[1]}" = "vm" ]
    [ "${out_lines[2]}" = "-image" ]
    [ "${out_lines[3]}" = "$(realpath -- "${img}")" ]
    [ "${out_lines[4]}" = "--audio=false" ]
    [ "${out_lines[5]}" = "--graphical=false" ]
    [ "${out_lines[6]}" = "--snapshot" ]

    local last_idx=$(( ${#out_lines[@]} - 1 ))
    [ "${out_lines[last_idx - 1]}" = "-wait_boot=45s" ]
    [ "${out_lines[last_idx]}" = "-memory=6G" ]
}
