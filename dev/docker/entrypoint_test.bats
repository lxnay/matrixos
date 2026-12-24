#!/usr/bin/env bats
# Unit tests for dev/docker/entrypoint.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export TEST_TMPDIR
    export WORKSPACE="${TEST_TMPDIR}/matrixos"
    export CGROUP_ROOT="${TEST_TMPDIR}/cgroup"
    export KVM_DEVICE="${TEST_TMPDIR}/kvm"
    mkdir -p "${WORKSPACE}" "${CGROUP_ROOT}"
    touch "${WORKSPACE}/.matrixos"
    source "${BATS_TEST_DIRNAME}/entrypoint.sh"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker entrypoint: _setup_cgroup_delegation gracefully handles missing cgroup v2" {
    run _setup_cgroup_delegation "1000" "100"
    [ "$status" -eq 0 ]
    [[ "$output" == *"cgroup v2 not detected"* ]]
}

@test "docker entrypoint: _setup_cgroup_delegation creates builder.slice/session.scope and enables controllers" {
    printf 'cpu cpuset io memory pids\n' > "${CGROUP_ROOT}/cgroup.controllers"
    : > "${CGROUP_ROOT}/cgroup.subtree_control"

    run _setup_cgroup_delegation "1000" "100"
    [ "$status" -eq 0 ]
    [[ "$output" == *"Delegated cgroup v2 subtree ${CGROUP_ROOT}/builder.slice"* ]]
    [ -d "${CGROUP_ROOT}/init.scope" ]
    [ -d "${CGROUP_ROOT}/builder.slice/session.scope" ]
    grep -q "+pids" "${CGROUP_ROOT}/cgroup.subtree_control"
    grep -q "+pids" "${CGROUP_ROOT}/builder.slice/cgroup.subtree_control"
    [ -s "${CGROUP_ROOT}/builder.slice/session.scope/cgroup.procs" ]
}

@test "docker entrypoint: _resolve_builder_ids prefers .matrixos over workspace dir" {
    mkdir -p "${WORKSPACE}/.git"
    touch "${WORKSPACE}/.git/HEAD"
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

@test "docker entrypoint: _resolve_builder_ids falls back to 1000 when owner is root" {
    BUILD_UID=""
    BUILD_GID=""
    stat() { echo "0"; }
    _resolve_builder_ids
    [ "${BUILD_UID}" = "1000" ]
    [ "${BUILD_GID}" = "1000" ]
}
