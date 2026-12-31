#!/bin/bash
set -eu

_is_nested_vm() {
    local cpuinfo_path="${1:-/proc/cpuinfo}"
    local dmi_vendor_path="${2:-/sys/class/dmi/id/sys_vendor}"

    if [[ -r "${cpuinfo_path}" ]] && grep -Eq '^flags[[:space:]]*:.*[[:space:]:]hypervisor([[:space:]]|$)' -- "${cpuinfo_path}"; then
        return 0
    fi

    if [[ -r "${dmi_vendor_path}" ]]; then
        local vendor=""
        vendor="$(tr -d '\r\n' < "${dmi_vendor_path}" 2>/dev/null || true)"
        vendor="${vendor#"${vendor%%[![:space:]]*}"}"
        vendor="${vendor%"${vendor##*[![:space:]]}"}"
        case "${vendor}" in
            QEMU|KVM|Bochs|"Red Hat"|"Microsoft Corporation"|"innotek GmbH"|VMware*|VirtualBox*|Xen)
                return 0
                ;;
        esac
    fi

    if [[ $# -eq 0 ]] && command -v systemd-detect-virt >/dev/null 2>&1; then
        if systemd-detect-virt --vm --quiet 2>/dev/null; then
            return 0
        fi
    fi

    return 1
}

_nested_vm_args() {
    local meminfo_path="${1:-/proc/meminfo}"
    local cpu_count="${2:-}"

    printf '%s\n' -wait_boot=300s -wait_tests=300s -max_run_time=660s

    local mem_kib=""
    if [[ -r "${meminfo_path}" ]]; then
        mem_kib="$(awk '/^MemTotal:/ { print $2; exit }' < "${meminfo_path}")"
    fi
    if [[ "${mem_kib}" =~ ^[1-9][0-9]*$ ]] && (( mem_kib < 16777216 )); then
        printf '%s\n' -memory=2G
    fi

    if [[ -z "${cpu_count}" ]] && command -v nproc >/dev/null 2>&1; then
        cpu_count="$(nproc 2>/dev/null || true)"
    fi
    if [[ "${cpu_count}" =~ ^[1-9][0-9]*$ ]] && (( cpu_count <= 6 )); then
        if (( cpu_count < 2 )); then
            printf '%s\n' -cpus=1
        else
            printf '%s\n' -cpus=2
        fi
    fi
}

main() {
    if [[ $# -lt 1 ]]; then
        echo "Usage: ${0} <image-path> [vm-args...]" >&2
        exit 1
    fi

    local image_path=""
    image_path="$(realpath -- "${1}")"
    shift

    local vm_args=(-image "${image_path}" --audio=false --graphical=false --snapshot)
    if _is_nested_vm; then
        local raw_nested_args=""
        local nested_args=()
        raw_nested_args="$(_nested_vm_args)"
        if [[ -n "${raw_nested_args}" ]]; then
            mapfile -t nested_args <<< "${raw_nested_args}"
        fi
        echo "[smoke] Nested VM detected; applying VM overrides: ${nested_args[*]}" >&2
        vm_args+=("${nested_args[@]}")
    fi

    cd -- "$(dirname -- "$(realpath -- "${BASH_SOURCE[0]}")")/.."
    ./vector dev vm "${vm_args[@]}" "${@}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
