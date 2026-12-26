#!/usr/bin/env bats
# Unit tests for dev/docker/build.sh and basic compose.yml wiring.
# Detailed seccomp profile, genseccomp, and compose capability policy tests live
# in dev/docker/genseccomp/main_test.go (run via `go test ./dev/docker/...`).

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    EXPECTED_COMPOSE="$(realpath "${BATS_TEST_DIRNAME}")/compose.yml"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker/build.sh fails cleanly when docker is missing" {
    local bash_bin
    bash_bin="$(command -v bash)"
    PATH="${STUB_BIN}" run "${bash_bin}" "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"docker is not installed"* ]]
}

@test "docker/build.sh invokes docker compose run with no extra args" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker/build.sh forwards arguments verbatim to dev/build.sh" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/build.sh" seeds --only-seeders=00-bedrock,10-server --verbose
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose" ]
}

@test "docker/compose.yml references ./seccomp.json without unconfined override" {
    grep -qE '^[[:space:]]*-[[:space:]]*seccomp=\./seccomp\.json[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
    ! grep -qE 'seccomp[:=]unconfined' "${BATS_TEST_DIRNAME}/compose.yml"
}
