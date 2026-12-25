#!/usr/bin/env bats

setup() {
    SCRIPT_DIR="$(cd "${BATS_TEST_DIRNAME}" && pwd)"
    # shellcheck disable=SC1091
    source "${SCRIPT_DIR}/stage0-init.sh"
    TMPDIR_TEST="$(mktemp -d)"
}

teardown() {
    rm -rf "${TMPDIR_TEST}"
}

@test "_parse_run_env parses valid build config and filters CLI args per SUBCMD" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
ONLY_SEEDERS=00-bedrock,10-server
RESUME=true
FORCE_RELEASE=false
FORCE_IMAGES=true
SKIP_IMAGES=false
VERBOSE=true
GIT_REPO=https://example.com/matrixos.git
GIT_BRANCH=userspace
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "build" ]
    [ "${SUBCMD}" = "all" ]
    [ "${ONLY_SEEDERS}" = "00-bedrock,10-server" ]
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--only-seeders=00-bedrock,10-server"* ]]
    [[ "${CLI_ARGS[*]}" == *"--resume"* ]]
    [[ "${CLI_ARGS[*]}" == *"--force-images"* ]]
    [[ "${CLI_ARGS[*]}" == *"--verbose"* ]]

    SUBCMD=seeds
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--only-seeders=00-bedrock,10-server"* ]]
    [[ "${CLI_ARGS[*]}" == *"--resume"* ]]
    [[ "${CLI_ARGS[*]}" != *"--force-images"* ]]

    SUBCMD=releases
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--only-seeders=00-bedrock,10-server"* ]]
    [[ "${CLI_ARGS[*]}" != *"--resume"* ]]

    SUBCMD=images
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--local-ostree"* ]]
    [[ "${CLI_ARGS[*]}" != *"--only-seeders"* ]]
    [[ "${CLI_ARGS[*]}" != *"--force-images"* ]]
}

@test "_parse_run_env rejects leading-dash and dotdot GIT_BRANCH" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
GIT_BRANCH=--all
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid GIT_BRANCH"* ]]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
GIT_BRANCH=main..evil
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid GIT_BRANCH"* ]]
}

@test "_parse_run_env rejects unknown key" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=check
EVIL=1
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unsupported key"* ]]
}

@test "_parse_run_env rejects invalid ACTION" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=destroy
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid ACTION"* ]]
}

@test "_parse_run_env rejects shell metacharacters in ONLY_SEEDERS" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
ONLY_SEEDERS=00-bedrock;id
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid ONLY_SEEDERS"* ]]
}

@test "_parse_run_env rejects invalid boolean" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
RESUME=yes
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid boolean"* ]]
}

@test "_parse_run_env rejects unsafe GIT_REPO option injection" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
GIT_REPO=--upload-pack=id
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid GIT_REPO"* ]]
}
