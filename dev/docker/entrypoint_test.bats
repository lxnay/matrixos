#!/usr/bin/env bats
# Unit tests for dev/docker/entrypoint.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export TEST_TMPDIR
    export MATRIXOS_DATA_ROOT="${TEST_TMPDIR}/data"
    export MATRIXOS_REPO_DIR="${MATRIXOS_DATA_ROOT}/repo"
    export CGROUP_ROOT="${TEST_TMPDIR}/cgroup"
    export KVM_DEVICE="${TEST_TMPDIR}/kvm"
    export MATRIXOS_BUILD_USER="builder"
    export MATRIXOS_BUILD_UID="$(id -u)"
    export MATRIXOS_BUILD_GID="$(id -g)"
    export MATRIXOS_GIT_SYNC="false"
    export MATRIXOS_GIT_REPO=""
    export MATRIXOS_GIT_BRANCH="main"
    export REAL_CP
    REAL_CP="$(command -v cp)"
    export STUB_REFLINK_RC="0"

    mkdir -p "${MATRIXOS_DATA_ROOT}/out" "${MATRIXOS_REPO_DIR}/conf" "${CGROUP_ROOT}"
    touch "${MATRIXOS_REPO_DIR}/.matrixos"

    source "${BATS_TEST_DIRNAME}/entrypoint.sh"

    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    export PATH="${STUB_BIN}:${PATH}"

    cat > "${STUB_BIN}/cp" << 'EOF'
#!/bin/bash
for arg in "${@}"; do
    if [ "${arg}" = "--reflink=always" ]; then
        exit "${STUB_REFLINK_RC:-0}"
    fi
done
exec "${REAL_CP}" "${@}"
EOF
    chmod 0755 "${STUB_BIN}/cp"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker entrypoint: _check_reflink_support passes and cleans up" {
    STUB_REFLINK_RC=0 run _check_reflink_support
    [ "$status" -eq 0 ]
    local leftover=""
    leftover=$(find "${DATA_ROOT}/out" -maxdepth 1 -name '.matrixos-reflink-check.*')
    [ -z "${leftover}" ]
}

@test "docker entrypoint: _check_reflink_support fails with actionable error" {
    STUB_REFLINK_RC=1 run _check_reflink_support
    [ "$status" -eq 1 ]
    [[ "$output" == *"does not support reflinks"* ]]
    [[ "$output" == *"btrfs"* ]]
    [[ "$output" == *"XFS"* ]]
    [[ "$output" == *"bcachefs"* ]]
}

@test "docker entrypoint: _write_docker_conf writes expected paths and optional overrides" {
    MATRIXOS_SEEDER_PARALLELISM="4" \
    MATRIXOS_IMAGER_ENCRYPTION="true" \
    MATRIXOS_IMAGER_TESTS="false" \
    run _write_docker_conf
    [ "$status" -eq 0 ]

    local conf="${REPO_DIR}/conf/matrixos.conf.d/99-docker.conf"
    [ -f "${conf}" ]
    grep -q "^ArtifactsRoot=${DATA_ROOT}/out$" "${conf}"
    grep -q "^LogsDir=${DATA_ROOT}/logs$" "${conf}"
    grep -q "^LocksDir=${DATA_ROOT}/locks$" "${conf}"
    grep -q "^PrivateGitRepoPath=${DATA_ROOT}/private$" "${conf}"
    grep -q "^RepoDir=${DATA_ROOT}/ostree/repo$" "${conf}"
    grep -q "^Parallelism=4$" "${conf}"
    grep -q "^Encryption=true$" "${conf}"
    grep -q "^ImageTests=false$" "${conf}"
}

@test "docker entrypoint: _write_docker_conf refuses to overwrite symlink" {
    mkdir -p "${REPO_DIR}/conf/matrixos.conf.d"
    ln -s "${TEST_TMPDIR}/target" "${REPO_DIR}/conf/matrixos.conf.d/99-docker.conf"
    run _write_docker_conf
    [ "$status" -eq 1 ]
    [[ "$output" == *"refusing to overwrite symlink"* ]]
}

@test "docker entrypoint: _sync_git_repo skips when GIT_SYNC=false" {
    GIT_SYNC="false" run _sync_git_repo
    [ "$status" -eq 0 ]
}

@test "docker entrypoint: _sync_git_repo rejects non-empty non-git repo dir" {
    GIT_SYNC="true"
    GIT_REPO="https://example.invalid/matrixos.git"
    GIT_BRANCH="main"
    run _sync_git_repo
    [ "$status" -eq 1 ]
    [[ "$output" == *"non-empty without a .git directory"* ]]
}

@test "docker entrypoint: _setup_cgroup_delegation gracefully handles missing cgroup v2" {
    run _setup_cgroup_delegation "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 0 ]
    [[ "$output" == *"cgroup v2 not detected"* ]]
}

@test "docker entrypoint: _setup_cgroup_delegation creates builder.slice/session.scope and enables controllers" {
    printf 'cpu cpuset io memory pids\n' > "${CGROUP_ROOT}/cgroup.controllers"
    : > "${CGROUP_ROOT}/cgroup.subtree_control"

    run _setup_cgroup_delegation "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 0 ]
    [[ "$output" == *"Delegated cgroup v2 subtree ${CGROUP_ROOT}/builder.slice"* ]]
    [ -d "${CGROUP_ROOT}/init.scope" ]
    [ -d "${CGROUP_ROOT}/builder.slice/session.scope" ]
    # On regular tmpfs files each '>' write replaces the previous line, so the
    # final controller (+pids) confirms both subtree_control files were written.
    grep -q "+pids" "${CGROUP_ROOT}/cgroup.subtree_control"
    grep -q "+pids" "${CGROUP_ROOT}/builder.slice/cgroup.subtree_control"
    [ -s "${CGROUP_ROOT}/builder.slice/session.scope/cgroup.procs" ]
}

@test "docker entrypoint: _ensure_data_dirs rejects root path" {
    DATA_ROOT="/" run _ensure_data_dirs "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"invalid MATRIXOS_DATA_ROOT"* ]]
}

@test "docker entrypoint: _ensure_data_dirs rejects symlink directory" {
    ln -s "${TEST_TMPDIR}/real_out" "${DATA_ROOT}/logs"
    run _ensure_data_dirs "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"refusing to chown symlink"* ]]
}
