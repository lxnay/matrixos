#!/usr/bin/env bats
# Unit tests for dev/docker/entrypoint.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export TEST_TMPDIR
    export MATRIXOS_WORKSPACE="${TEST_TMPDIR}/matrixos"
    export CGROUP_ROOT="${TEST_TMPDIR}/cgroup"
    export KVM_DEVICE="${TEST_TMPDIR}/kvm"
    export MATRIXOS_BUILD_USER="builder"
    export MATRIXOS_BUILD_UID="$(id -u)"
    export MATRIXOS_BUILD_GID="$(id -g)"
    export MATRIXOS_GIT_PULL="false"
    export REAL_CP
    REAL_CP="$(command -v cp)"
    export STUB_REFLINK_RC="0"

    mkdir -p "${MATRIXOS_WORKSPACE}/out" "${CGROUP_ROOT}"
    touch "${MATRIXOS_WORKSPACE}/.matrixos"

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
    leftover=$(find "${MATRIXOS_WORKSPACE}/out" -maxdepth 1 -name '.matrixos-reflink-check.*')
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

@test "docker entrypoint: _maybe_git_pull skips when GIT_PULL=false" {
    GIT_PULL="false" run _maybe_git_pull
    [ "$status" -eq 0 ]
}

@test "docker entrypoint: _maybe_git_pull rejects missing .git directory" {
    GIT_PULL="true" run _maybe_git_pull
    [ "$status" -eq 1 ]
    [[ "$output" == *".git does not exist"* ]]
}

@test "docker entrypoint: _maybe_git_pull rejects dirty repository" {
    git -C "${MATRIXOS_WORKSPACE}" init -q
    echo "dirty" > "${MATRIXOS_WORKSPACE}/untracked.txt"
    GIT_PULL="true" run _maybe_git_pull
    [ "$status" -eq 1 ]
    [[ "$output" == *"uncommitted changes"* ]]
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

@test "docker entrypoint: _ensure_workspace_dirs rejects root path" {
    WORKSPACE="/" run _ensure_workspace_dirs "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"invalid MATRIXOS_WORKSPACE"* ]]
}

@test "docker entrypoint: _ensure_workspace_dirs rejects missing .matrixos marker" {
    rm -f "${MATRIXOS_WORKSPACE}/.matrixos"
    run _ensure_workspace_dirs "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 1 ]
    [[ "$output" == *".matrixos marker file"* ]]
}

@test "docker entrypoint: _ensure_workspace_dirs rejects symlink directory" {
    ln -s "${TEST_TMPDIR}/real_logs" "${MATRIXOS_WORKSPACE}/logs"
    run _ensure_workspace_dirs "${BUILD_UID}" "${BUILD_GID}"
    [ "$status" -eq 1 ]
    [[ "$output" == *"refusing to chown symlink"* ]]
}

@test "docker entrypoint: _resolve_builder_ids auto-detects workspace marker uid/gid" {
    local want_uid want_gid
    want_uid=$(stat -c '%u' -- "${MATRIXOS_WORKSPACE}/.matrixos")
    want_gid=$(stat -c '%g' -- "${MATRIXOS_WORKSPACE}/.matrixos")
    BUILD_UID=""
    BUILD_GID=""
    _resolve_builder_ids
    [ "${BUILD_UID}" = "${want_uid}" ]
    [ "${BUILD_GID}" = "${want_gid}" ]
}

@test "docker entrypoint: _resolve_builder_ids prefers .matrixos over workspace dir" {
    mkdir -p "${MATRIXOS_WORKSPACE}/.git"
    touch "${MATRIXOS_WORKSPACE}/.git/HEAD"
    BUILD_UID=""
    BUILD_GID=""
    stat() {
        case "${*: -1}" in
            */.matrixos)
                if [ "${2}" = "%u" ]; then echo "2222"; else echo "3333"; fi ;;
            *)
                if [ "${2}" = "%u" ]; then echo "9999"; else echo "8888"; fi ;;
        esac
    }
    _resolve_builder_ids
    [ "${BUILD_UID}" = "2222" ]
    [ "${BUILD_GID}" = "3333" ]
}

@test "docker entrypoint: _resolve_builder_ids honors explicit overrides" {
    BUILD_UID="1234"
    BUILD_GID="5678"
    _resolve_builder_ids
    [ "${BUILD_UID}" = "1234" ]
    [ "${BUILD_GID}" = "5678" ]
}

@test "docker entrypoint: _resolve_builder_ids rejects root uid 0" {
    BUILD_UID="0"
    BUILD_GID="100"
    run _resolve_builder_ids
    [ "$status" -eq 1 ]
    [[ "$output" == *"invalid non-root"* ]]
}
