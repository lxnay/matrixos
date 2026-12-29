#!/usr/bin/env bats
# Unit tests for dev/build.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/matrixos"
    mkdir -p "${MATRIXOS_DEV_DIR}/dev"

    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"

    # Stub sleep to avoid delays.
    cat > "${STUB_BIN}/sleep" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${STUB_BIN}/sleep"

    # Load functions from build.sh without running main.
    local tmp="${TEST_TMPDIR}/_script.sh"
    sed '/^main "\${@}"$/d' "${BATS_TEST_DIRNAME}/build.sh" > "${tmp}"
    source "${tmp}"

    # Prepend stubs AFTER sourcing build.sh, because it sources
    # /etc/profile which resets PATH.
    export PATH="${STUB_BIN}:${PATH}"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

# --- _is_help_arg ---

@test "_is_help_arg returns 0 for -h" {
    run _is_help_arg "-h"
    [ "$status" -eq 0 ]
}

@test "_is_help_arg returns 0 for --help" {
    run _is_help_arg "--help"
    [ "$status" -eq 0 ]
}

@test "_is_help_arg returns 1 for other arg" {
    run _is_help_arg "--foo"
    [ "$status" -eq 1 ]
}

@test "_is_help_arg returns 1 for empty arg" {
    run _is_help_arg ""
    [ "$status" -eq 1 ]
}

@test "_is_help_arg returns 1 for no arg" {
    run _is_help_arg
    [ "$status" -eq 1 ]
}

# --- _is_help_in_args ---

@test "_is_help_in_args returns 0 when -h present" {
    run _is_help_in_args "foo" "-h" "bar"
    [ "$status" -eq 0 ]
}

@test "_is_help_in_args returns 0 when --help present" {
    run _is_help_in_args "--help"
    [ "$status" -eq 0 ]
}

@test "_is_help_in_args returns 1 with no help flags" {
    run _is_help_in_args "foo" "bar"
    [ "$status" -eq 1 ]
}

@test "_is_help_in_args returns 1 with no args" {
    run _is_help_in_args
    [ "$status" -eq 1 ]
}

# --- _check_prerequisites ---

@test "_check_prerequisites succeeds when uid is 0" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "0"
EOF
    chmod +x "${STUB_BIN}/id"
    run _check_prerequisites
    [ "$status" -eq 0 ]
}

@test "_check_prerequisites runs install.sh --check when non-root and succeeds" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "1000"
EOF
    chmod +x "${STUB_BIN}/id"
    cat > "${MATRIXOS_DEV_DIR}/dev/install.sh" << 'EOF'
#!/bin/bash
[ "$1" = "--check" ]
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/dev/install.sh"

    run _check_prerequisites
    [ "$status" -eq 0 ]
}

@test "_check_prerequisites fails when install.sh --check fails" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "1000"
EOF
    chmod +x "${STUB_BIN}/id"
    cat > "${MATRIXOS_DEV_DIR}/dev/install.sh" << 'EOF'
#!/bin/bash
echo "missing subuid" >&2
exit 1
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/dev/install.sh"

    run _check_prerequisites
    [ "$status" -eq 1 ]
    [[ "$output" == *"missing subuid"* ]]
}

# --- _print_build_warning ---

@test "_print_build_warning prints warning text" {
    run _print_build_warning
    [ "$status" -eq 0 ]
    [[ "$output" == *"ATTENTION PLEASE"* ]]
    [[ "$output" == *"matrixOS.GitRepo"* ]]
    [[ "$output" == *"conf/matrixos.conf"* ]]
}

# --- main ---

@test "main passes --on-build-server --disable-send-mail to vector" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "0"
EOF
    chmod +x "${STUB_BIN}/id"

    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"

    run main --foo --bar
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build all --on-build-server --disable-send-mail --foo --bar"* ]]
}

@test "main dispatches seeds subcommand for non-root user" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "1000"
EOF
    chmod +x "${STUB_BIN}/id"
    cat > "${MATRIXOS_DEV_DIR}/dev/install.sh" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/dev/install.sh"

    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"

    run main seeds --only-seeders=00-bedrock
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build seeds --only-seeders=00-bedrock"* ]]
}

@test "main dispatches release and releases subcommands for non-root user" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "1000"
EOF
    chmod +x "${STUB_BIN}/id"
    cat > "${MATRIXOS_DEV_DIR}/dev/install.sh" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/dev/install.sh"

    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"

    run main release --ref matrixos/amd64/dev/bedrock
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build release --ref matrixos/amd64/dev/bedrock"* ]]

    run main releases --only-seeders=00-bedrock
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build releases --only-seeders=00-bedrock"* ]]

    run main image --ref matrixos/amd64/dev/bedrock --local-ostree
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build image --ref matrixos/amd64/dev/bedrock --local-ostree"* ]]

    run main images --local-ostree
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build images --local-ostree"* ]]
}

@test "main skips root check and warning when --help is passed" {
    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"

    run main --help
    [ "$status" -eq 0 ]
    # Should NOT print the build warning
    [[ "$output" != *"ATTENTION PLEASE"* ]]
    [[ "$output" == *"ARGS: build all --on-build-server --disable-send-mail --help"* ]]
}

@test "main shifts explicit all subcommand so trailing flags are preserved" {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "0"
EOF
    chmod +x "${STUB_BIN}/id"
    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"

    run main all --resume
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build all --on-build-server --disable-send-mail --resume"* ]]
}

_setup_root_mock_vector() {
    cat > "${STUB_BIN}/id" << 'EOF'
#!/bin/bash
echo "0"
EOF
    chmod +x "${STUB_BIN}/id"
    mkdir -p "${MATRIXOS_DEV_DIR}/vector"
    cat > "${MATRIXOS_DEV_DIR}/vector/vector" << 'EOF'
#!/bin/bash
echo "ARGS: $@"
EOF
    chmod +x "${MATRIXOS_DEV_DIR}/vector/vector"
}

@test "main skips build warning when MATRIXOS_SKIP_BUILD_WARNING=1" {
    _setup_root_mock_vector

    MATRIXOS_SKIP_BUILD_WARNING=1 run main all --resume
    [ "$status" -eq 0 ]
    [[ "$output" != *"ATTENTION PLEASE"* ]]
    [[ "$output" == *"ARGS: build all --on-build-server --disable-send-mail --resume"* ]]
}

@test "main omits --disable-send-mail when MATRIXOS_ENABLE_SEND_MAIL=1" {
    _setup_root_mock_vector

    MATRIXOS_ENABLE_SEND_MAIL=1 run main all --resume
    [ "$status" -eq 0 ]
    [[ "$output" == *"ARGS: build all --on-build-server --resume"* ]]
    [[ "$output" != *"--disable-send-mail"* ]]
}

@test "main keeps warning and --disable-send-mail for non-1 env values" {
    _setup_root_mock_vector

    MATRIXOS_SKIP_BUILD_WARNING=0 MATRIXOS_ENABLE_SEND_MAIL=0 run main all --resume
    [ "$status" -eq 0 ]
    [[ "$output" == *"ATTENTION PLEASE"* ]]
    [[ "$output" == *"ARGS: build all --on-build-server --disable-send-mail --resume"* ]]
}

# --- _ensure_sbin_in_path ---

@test "_ensure_sbin_in_path appends /usr/sbin and /sbin when missing" {
    PATH="/usr/local/bin:/usr/bin:/bin"
    _ensure_sbin_in_path
    [ "${PATH}" = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin" ]
}

@test "_ensure_sbin_in_path does not duplicate /usr/sbin or /sbin" {
    PATH="/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
    _ensure_sbin_in_path
    [ "${PATH}" = "/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" ]
}
