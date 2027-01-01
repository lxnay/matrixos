#!/usr/bin/env bats
# Unit tests for dev/docker/build.sh and basic compose.yml wiring.
# Detailed seccomp profile, genseccomp, and compose capability policy tests live
# in dev/docker/genseccomp/main_test.go (run via `go test ./dev/docker/...`).

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    EXPECTED_COMPOSE="$(realpath "${BATS_TEST_DIRNAME}")/compose.yml"
    DOCKER_LOG="${TEST_TMPDIR}/docker.log"
    VECTOR_LOG="${TEST_TMPDIR}/vector.log"

    cat > "${STUB_BIN}/docker" << EOF
#!/bin/bash
printf 'mem=%s cpus=%s args=%s\n' "\${MATRIXOS_DOCKER_MEMORY-<unset>}" "\${MATRIXOS_DOCKER_CPUS-<unset>}" "\$*" >> "${DOCKER_LOG}"
printf '%s\n' "\$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    cat > "${STUB_BIN}/vector-noop" << EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${VECTOR_LOG}"
printf 'Seeder.MaxMemoryGiB=0\nSeeder.MaxCores=0\n'
EOF
    chmod 0755 "${STUB_BIN}/vector-noop"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker/build.sh fails cleanly when docker is missing" {
    rm -f "${STUB_BIN}/docker"
    local bash_bin
    bash_bin="$(command -v bash)"
    PATH="${STUB_BIN}" run "${bash_bin}" "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"docker is not installed"* ]]
}

@test "docker/build.sh invokes docker compose run with no extra args" {
    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
    [ "$(cat "${DOCKER_LOG}")" = "mem=<unset> cpus=<unset> args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker/build.sh forwards arguments verbatim to dev/build.sh" {
    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        bash "${BATS_TEST_DIRNAME}/build.sh" seeds --only-seeders=00-bedrock,10-server --verbose
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose" ]
}

@test "docker/build.sh inherits Seeder.MaxMemoryGiB and Seeder.MaxCores from vector cfg get" {
    cat > "${STUB_BIN}/vector-limits" << 'EOF'
#!/bin/bash
printf 'Seeder.MaxMemoryGiB=16\r\nSeeder.MaxCores=6\r\n'
EOF
    chmod 0755 "${STUB_BIN}/vector-limits"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-limits" \
        bash "${BATS_TEST_DIRNAME}/build.sh" seeds
    [ "$status" -eq 0 ]
    [[ "$output" == *"[docker] Inherited container limits from matrixos.conf: memory=16g cpus=6"* ]]
    [ "$(cat "${DOCKER_LOG}")" = "mem=16g cpus=6 args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds" ]
}

@test "docker/build.sh treats 0 from vector cfg get as unlimited" {
    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 0 ]
    [[ "$output" != *"Inherited container limits"* ]]
    [ "$(cat "${DOCKER_LOG}")" = "mem=<unset> cpus=<unset> args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker/build.sh lets explicit env vars override matrixos.conf and skip vector" {
    run env PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_DOCKER_MEMORY="8g" MATRIXOS_DOCKER_CPUS="0" \
        bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 0 ]
    [ ! -e "${VECTOR_LOG}" ]
    [ "$(cat "${DOCKER_LOG}")" = "mem=8g cpus=0 args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker/build.sh handles partial override and explicit empty env accurately" {
    cat > "${STUB_BIN}/vector-partial" << EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${VECTOR_LOG}"
printf 'Seeder.MaxCores=4\n'
EOF
    chmod 0755 "${STUB_BIN}/vector-partial"

    run env -u MATRIXOS_DOCKER_CPUS PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-partial" \
        MATRIXOS_DOCKER_MEMORY="" \
        bash "${BATS_TEST_DIRNAME}/build.sh" seeds
    [ "$status" -eq 0 ]
    [ "$(cat "${VECTOR_LOG}")" = "cfg get Seeder.MaxCores" ]
    [[ "$output" == *"[docker] Inherited container limits from matrixos.conf: cpus=4"* ]]
    [[ "$output" != *"memory="* ]]
    [ "$(cat "${DOCKER_LOG}")" = "mem= cpus=4 args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds" ]
}

@test "docker/build.sh fails closed when vector cfg get rejects invalid limits" {
    cat > "${STUB_BIN}/vector-bad-mem" << 'EOF'
#!/bin/bash
echo 'Error: invalid Seeder.MaxMemoryGiB "16G": strconv.Atoi: parsing "16G": invalid syntax' >&2
exit 1
EOF
    chmod 0755 "${STUB_BIN}/vector-bad-mem"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-bad-mem" \
        bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"invalid Seeder.MaxMemoryGiB"* ]]
    [ ! -e "${DOCKER_LOG}" ]

    cat > "${STUB_BIN}/vector-garbage" << 'EOF'
#!/bin/bash
printf 'Seeder.MaxCores=notanint\n'
EOF
    chmod 0755 "${STUB_BIN}/vector-garbage"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-garbage" \
        bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"unexpected non-integer Seeder.MaxCores"* ]]
    [ ! -e "${DOCKER_LOG}" ]
}

@test "docker/build.sh warns and proceeds unconstrained on non-config vector failure" {
    cat > "${STUB_BIN}/vector-fail" << 'EOF'
#!/bin/bash
echo "go toolchain unavailable" >&2
exit 1
EOF
    chmod 0755 "${STUB_BIN}/vector-fail"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-fail" \
        bash "${BATS_TEST_DIRNAME}/build.sh" seeds
    [ "$status" -eq 0 ]
    [[ "$output" == *"WARNING: unable to read Seeder.MaxMemoryGiB Seeder.MaxCores via vector cfg get"* ]]
    [ "$(cat "${DOCKER_LOG}")" = "mem=<unset> cpus=<unset> args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds" ]
}

_setup_no_go_bin() {
    local no_go_bin="${TEST_TMPDIR}/no-go-bin"
    mkdir -p "${no_go_bin}"
    local tool=""
    for tool in bash dirname realpath mktemp rm cat grep; do
        ln -sf "$(command -v "${tool}")" "${no_go_bin}/${tool}"
    done
    ln -sf "${STUB_BIN}/docker" "${no_go_bin}/docker"
    printf '%s\n' "${no_go_bin}"
}

@test "docker/build.sh falls back to container vector cfg get with --pull never without host go" {
    cat > "${STUB_BIN}/docker" << EOF
#!/bin/bash
printf 'mem=%s cpus=%s args=%s\n' "\${MATRIXOS_DOCKER_MEMORY-<unset>}" "\${MATRIXOS_DOCKER_CPUS-<unset>}" "\$*" >> "${DOCKER_LOG}"
if [[ "\$*" == *"./vector/vector cfg get"* ]]; then
    printf 'Delegated cgroup v2 subtree /sys/fs/cgroup/builder.slice to 1000:1000.\n'
    printf 'Seeder.MaxMemoryGiB=12\n'
    printf 'Seeder.MaxCores=4\n'
    exit 0
fi
printf '%s\n' "\$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    local no_go_bin=""
    no_go_bin="$(_setup_no_go_bin)"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS -u VECTOR_CMD \
        PATH="${no_go_bin}" "${no_go_bin}/bash" "${BATS_TEST_DIRNAME}/build.sh" seeds
    [ "$status" -eq 0 ]
    [ "$(sed -n '1p' "${DOCKER_LOG}")" = "mem=<unset> cpus=<unset> args=compose -f ${EXPECTED_COMPOSE} run --rm -T --no-deps --pull never matrixos-builder ./vector/vector cfg get Seeder.MaxMemoryGiB Seeder.MaxCores" ]
    [ "$(sed -n '2p' "${DOCKER_LOG}")" = "mem=12g cpus=4 args=compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds" ]
}

@test "docker/compose.yml references ./seccomp.json without unconfined override" {
    grep -qE '^[[:space:]]*-[[:space:]]*seccomp=\./seccomp\.json[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
    ! grep -qE 'seccomp[:=]unconfined' "${BATS_TEST_DIRNAME}/compose.yml"
}

@test "docker/compose.yml wires MATRIXOS_DOCKER_MEMORY and MATRIXOS_DOCKER_CPUS" {
    grep -qE '^[[:space:]]*mem_limit:[[:space:]]*\$\{MATRIXOS_DOCKER_MEMORY:-0\}[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
    grep -qE '^[[:space:]]*cpus:[[:space:]]*\$\{MATRIXOS_DOCKER_CPUS:-0\}[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
}

@test "docker/build.sh appends MATRIXOS_DOCKER_COMPOSE_EXTRA when file exists" {
    local extra="${TEST_TMPDIR}/compose.extra.yml"
    touch "${extra}"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_DOCKER_COMPOSE_EXTRA="${extra}" \
        bash "${BATS_TEST_DIRNAME}/build.sh" all --resume
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} -f ${extra} run --rm matrixos-builder ./dev/build.sh all --resume" ]
}

@test "docker/build.sh passes MATRIXOS_DOCKER_COMPOSE_EXTRA to fallback container cfg get" {
    local extra="${TEST_TMPDIR}/compose.extra.yml"
    touch "${extra}"

    cat > "${STUB_BIN}/docker" << EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${DOCKER_LOG}"
if [[ "\$*" == *"./vector/vector cfg get"* ]]; then
    printf 'Seeder.MaxMemoryGiB=0\nSeeder.MaxCores=0\n'
    exit 0
fi
printf '%s\n' "\$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    local no_go_bin=""
    no_go_bin="$(_setup_no_go_bin)"

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS -u VECTOR_CMD \
        MATRIXOS_DOCKER_COMPOSE_EXTRA="${extra}" \
        PATH="${no_go_bin}" "${no_go_bin}/bash" "${BATS_TEST_DIRNAME}/build.sh" seeds
    [ "$status" -eq 0 ]
    [ "$(sed -n '1p' "${DOCKER_LOG}")" = "compose -f ${EXPECTED_COMPOSE} -f ${extra} run --rm -T --no-deps --pull never matrixos-builder ./vector/vector cfg get Seeder.MaxMemoryGiB Seeder.MaxCores" ]
    [ "$(sed -n '2p' "${DOCKER_LOG}")" = "compose -f ${EXPECTED_COMPOSE} -f ${extra} run --rm matrixos-builder ./dev/build.sh seeds" ]
}

@test "docker/build.sh fails closed when MATRIXOS_DOCKER_COMPOSE_EXTRA is missing or a directory" {
    local missing="${TEST_TMPDIR}/does-not-exist.yml"

    run env MATRIXOS_DOCKER_MEMORY=0 MATRIXOS_DOCKER_CPUS=0 \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_DOCKER_COMPOSE_EXTRA="${missing}" \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 1 ]
    [[ "$output" == *"MATRIXOS_DOCKER_COMPOSE_EXTRA is not a regular file: ${missing}"* ]]
    [ ! -e "${DOCKER_LOG}" ]

    local extra_dir="${TEST_TMPDIR}/compose.extra.dir"
    mkdir -p "${extra_dir}"
    run env MATRIXOS_DOCKER_MEMORY=0 MATRIXOS_DOCKER_CPUS=0 \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_DOCKER_COMPOSE_EXTRA="${extra_dir}" \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 1 ]
    [[ "$output" == *"MATRIXOS_DOCKER_COMPOSE_EXTRA is not a regular file: ${extra_dir}"* ]]
    [ ! -e "${DOCKER_LOG}" ]
}

@test "docker/build.sh forwards MATRIXOS_SKIP_BUILD_WARNING and MATRIXOS_ENABLE_SEND_MAIL when non-empty" {
    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_SKIP_BUILD_WARNING=1 MATRIXOS_ENABLE_SEND_MAIL=1 \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm -e MATRIXOS_SKIP_BUILD_WARNING=1 -e MATRIXOS_ENABLE_SEND_MAIL=1 matrixos-builder ./dev/build.sh all" ]

    run env -u MATRIXOS_DOCKER_MEMORY -u MATRIXOS_DOCKER_CPUS \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        MATRIXOS_SKIP_BUILD_WARNING="" MATRIXOS_ENABLE_SEND_MAIL="" \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh all" ]
}

@test "docker/build.sh forwards SEEDER_DATE_CADENCE when non-empty" {
    run env MATRIXOS_DOCKER_MEMORY=0 MATRIXOS_DOCKER_CPUS=0 \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        SEEDER_DATE_CADENCE=subdaily \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm -e SEEDER_DATE_CADENCE=subdaily matrixos-builder ./dev/build.sh all" ]

    run env -u SEEDER_DATE_CADENCE MATRIXOS_DOCKER_MEMORY=0 MATRIXOS_DOCKER_CPUS=0 \
        PATH="${STUB_BIN}:${PATH}" VECTOR_CMD="${STUB_BIN}/vector-noop" \
        bash "${BATS_TEST_DIRNAME}/build.sh" all
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh all" ]
}
