#!/usr/bin/env bats

setup() {
    SCRIPT_DIR="$(cd "${BATS_TEST_DIRNAME}" && pwd)"
}

@test "build.sh --help prints usage" {
    run "${SCRIPT_DIR}/build.sh" --help
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Usage:"* ]]
}

@test "build.sh rejects unknown flag" {
    run "${SCRIPT_DIR}/build.sh" --bogus
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unknown argument"* ]]
}

@test "build.sh rejects missing --output-dir value" {
    run "${SCRIPT_DIR}/build.sh" --output-dir
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"requires a path"* ]]
}

@test "build.sh rejects comma in --output-dir" {
    run "${SCRIPT_DIR}/build.sh" --output-dir /tmp/a,b
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"commas"* ]]
}

@test "AppRun exports MATRIXOS_APPIMAGE_ASSETS and execs gui binary" {
    local appdir
    appdir="$(mktemp -d)"
    mkdir -p "${appdir}/usr/bin"
    cp "${SCRIPT_DIR}/packaging/AppRun" "${appdir}/AppRun"
    chmod +x "${appdir}/AppRun"
    cat > "${appdir}/usr/bin/matrixos-builder-gui" <<'EOF'
#!/bin/bash
echo "ASSETS=${MATRIXOS_APPIMAGE_ASSETS}"
echo "ARGS=${*}"
EOF
    chmod +x "${appdir}/usr/bin/matrixos-builder-gui"

    run env -u APPDIR -u MATRIXOS_APPIMAGE_ASSETS "${appdir}/AppRun" --headless --action=check
    rm -rf "${appdir}"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"usr/share/matrixos-builder"* ]]
    [[ "${output}" == *"--headless --action=check"* ]]
}
