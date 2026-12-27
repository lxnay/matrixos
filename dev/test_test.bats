#!/usr/bin/env bats

setup() {
    SCRIPT_DIR="$(cd "${BATS_TEST_DIRNAME}" && pwd)"
}

@test "dev/test.sh --help prints usage" {
    run "${SCRIPT_DIR}/test.sh" --help
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Usage:"* ]]
    [[ "${output}" == *"--live"* ]]
    [[ "${output}" == *"--no-live"* ]]
}

@test "dev/test.sh rejects unknown flag" {
    run "${SCRIPT_DIR}/test.sh" --bogus
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unknown argument"* ]]
}

@test "dev/test.sh rejects missing --appimage value" {
    run "${SCRIPT_DIR}/test.sh" --appimage
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"requires a path"* ]]
}

@test "dev/test.sh --live fails fast when AppImage is missing" {
    run "${SCRIPT_DIR}/test.sh" --live --appimage="/nonexistent/matrixOS-Builder-x86_64.AppImage"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"AppImage not found or not executable"* ]]
}
