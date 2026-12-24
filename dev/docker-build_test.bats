#!/usr/bin/env bats
# Unit tests for dev/docker-build.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/matrixos"
    mkdir -p "${MATRIXOS_DEV_DIR}/dev/docker"
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker-build.sh fails cleanly when docker is missing" {
    local bash_bin
    bash_bin="$(command -v bash)"
    PATH="${STUB_BIN}" run "${bash_bin}" "${BATS_TEST_DIRNAME}/docker-build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"docker is not installed"* ]]
}

@test "docker-build.sh invokes docker compose run with no extra args" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/docker-build.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${MATRIXOS_DEV_DIR}/dev/docker/compose.yml run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker-build.sh forwards arguments verbatim to dev/build.sh" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/docker-build.sh" seeds --only-seeders=00-bedrock,10-server --verbose
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${MATRIXOS_DEV_DIR}/dev/docker/compose.yml run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose" ]
}
