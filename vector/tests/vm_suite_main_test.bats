#!/usr/bin/env bats

MAIN_SH="${BATS_TEST_DIRNAME}/vm-suite/main.sh"

setup() {
    TMP_BIN="$(mktemp -d)"
    TMP_STATE="$(mktemp -d)"
    export PATH="${TMP_BIN}:${PATH}"
    export TEST_CALL_LOG="${TMP_STATE}/calls.log"
    : > "${TEST_CALL_LOG}"
}

teardown() {
    rm -rf "${TMP_BIN}" "${TMP_STATE}"
}

install_mock() {
    local name="${1}"
    {
        printf '#!/bin/bash\n'
        cat
    } > "${TMP_BIN}/${name}"
    chmod +x "${TMP_BIN}/${name}"
}

run_main_fn() {
    local fn="${1}"
    run bash -c 'source "$1" && "$2"' _ "${MAIN_SH}" "${fn}"
}

@test "test.wait_boot_complete dumps manager state, dash/escaped/multiple failed units, and bounded journals" {
    install_mock systemctl <<'MOCK'
echo "systemctl $*" >> "${TEST_CALL_LOG}"
case "$*" in
    "is-system-running --wait")
        echo "degraded"
        exit 1
        ;;
    "status --no-pager")
        echo "● matrixos"
        echo "    State: degraded"
        echo "   Failed: 2 units"
        exit 3
        ;;
    "list-units --all --state=failed --no-pager --plain --full")
        printf '%s\n' \
            '  UNIT                          LOAD   ACTIVE SUB    DESCRIPTION' \
            '  -.mount                       loaded failed failed Root Mount' \
            '  dev-disk-by\x2duuid-1.device  loaded failed failed Disk'
        exit 0
        ;;
    "list-units --all --state=failed --no-legend --no-pager --plain --full")
        printf '\n%s\n%s\n\n' \
            '  -.mount loaded failed failed Root Mount' \
            '  dev-disk-by\x2duuid-1.device loaded failed failed Disk'
        exit 0
        ;;
    "status --no-pager --full -- -.mount")
        echo "× -.mount - Root Mount"
        exit 3
        ;;
    'status --no-pager --full -- dev-disk-by\x2duuid-1.device')
        printf '%s\n' '× dev-disk-by\x2duuid-1.device - Disk'
        exit 3
        ;;
esac
exit 0
MOCK
    install_mock journalctl <<'MOCK'
echo "journalctl $*" >> "${TEST_CALL_LOG}"
echo "journal line for $*"
exit 0
MOCK

    run_main_fn test.wait_boot_complete
    [ "${status}" -eq 1 ]

    # Single is-system-running --wait call; no duplicate call or trailing "unknown".
    [ "$(grep -c '^systemctl is-system-running' "${TEST_CALL_LOG}")" -eq 1 ]
    [[ "${output}" == *"System did not reach 'running' state, current state: degraded"* ]]
    [[ "${output}" != *"unknown"* ]]

    # Manager state header, dash-prefixed unit (guarded by --), and backslash-escaped unit preserved.
    [[ "${output}" == *"State: degraded"* ]]
    [[ "${output}" == *"× -.mount - Root Mount"* ]]
    [[ "${output}" == *'× dev-disk-by\x2duuid-1.device - Disk'* ]]

    grep -qxF "systemctl status --no-pager --full -- -.mount" "${TEST_CALL_LOG}"
    grep -qxF 'systemctl status --no-pager --full -- dev-disk-by\x2duuid-1.device' "${TEST_CALL_LOG}"
    grep -qE '^journalctl -m --no-pager -n 100 --unit=-\.mount _BOOT_ID=[0-9a-f]{32}$' "${TEST_CALL_LOG}"
    grep -qE '^journalctl -m --no-pager -n 100 --unit=dev-disk-by\\x2duuid-1\.device _BOOT_ID=[0-9a-f]{32}$' "${TEST_CALL_LOG}"
}

@test "test.wait_boot_complete falls back to boot warning/error journal if failed unit already cleared" {
    install_mock systemctl <<'MOCK'
echo "systemctl $*" >> "${TEST_CALL_LOG}"
case "$*" in
    "is-system-running --wait")
        echo "degraded"
        exit 1
        ;;
    "status --no-pager")
        echo "● matrixos"
        echo "    State: degraded"
        echo "   Failed: 0 units"
        exit 3
        ;;
    "list-units --all --state=failed --no-pager --plain --full")
        echo "0 loaded units listed."
        exit 0
        ;;
    "list-units --all --state=failed --no-legend --no-pager --plain --full")
        printf "\n\n"
        exit 0
        ;;
esac
exit 0
MOCK
    install_mock journalctl <<'MOCK'
echo "journalctl $*" >> "${TEST_CALL_LOG}"
echo "Dec 21 12:00:38 matrixos systemd[1]: multi-user.target: Found ordering cycle"
exit 0
MOCK

    run_main_fn test.wait_boot_complete
    [ "${status}" -eq 1 ]
    [[ "${output}" == *"Found ordering cycle"* ]]
    grep -qE '^journalctl -m --no-pager -p warning\.\.emerg -n 100 _BOOT_ID=[0-9a-f]{32}$' "${TEST_CALL_LOG}"
}

@test "_dump_failed_units handles blank lines directly under set -eu without || true" {
    install_mock systemctl <<'MOCK'
case "$*" in
    "status --no-pager") echo "● matrixos"; exit 3 ;;
    "list-units --all --state=failed --no-pager --plain --full") echo "0 loaded units listed."; exit 0 ;;
    "list-units --all --state=failed --no-legend --no-pager --plain --full") printf "\n\n"; exit 0 ;;
esac
exit 0
MOCK
    install_mock journalctl <<'MOCK'
echo "boot warning entry"
exit 0
MOCK

    run_main_fn _dump_failed_units
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"boot warning entry"* ]]
}

@test "test.wait_boot_complete succeeds cleanly when system is running" {
    install_mock systemctl <<'MOCK'
echo "systemctl $*" >> "${TEST_CALL_LOG}"
echo "running"
exit 0
MOCK
    run_main_fn test.wait_boot_complete
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Boot complete, system is running."* ]]
}

@test "_journalctl_boot uses -m with _BOOT_ID so journal survives machine-id reset" {
    install_mock journalctl <<'MOCK'
echo "journalctl $*" >> "${TEST_CALL_LOG}"
echo "merged boot entry"
exit 0
MOCK
    run bash -c 'source "$1" && _journalctl_boot -x' _ "${MAIN_SH}"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"merged boot entry"* ]]
    grep -qE '^journalctl -m --no-pager -x _BOOT_ID=[0-9a-f]{32}$' "${TEST_CALL_LOG}"
}
