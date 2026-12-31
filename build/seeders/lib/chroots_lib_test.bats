#!/usr/bin/env bats
# Unit tests for chroots_lib.sh using bats-core.

setup() {
    TEST_TMPDIR="$(mktemp -d)"

    # Set the env vars the library expects.
    export SEEDERS_PHASES_STATE_DIR="${TEST_TMPDIR}/phases"
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/matrixos"
    export DEFAULT_PRIVATE_GIT_REPO_PATH="${TEST_TMPDIR}/private"

    # Create minimal directory structure.
    mkdir -p "${MATRIXOS_DEV_DIR}/build/seeders"
    touch "${MATRIXOS_DEV_DIR}/.matrixos"

    # Stub bin dir for mocking external commands.
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    export PATH="${STUB_BIN}:${PATH}"

    # Source the library under test.
    source "${BATS_TEST_DIRNAME}/chroots_lib.sh"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

# --- _get_phase_path / touch_done_phase / is_phase_done ---

@test "touch_done_phase creates phase file" {
    chroots_lib.touch_done_phase "my-phase"
    [ -f "${SEEDERS_PHASES_STATE_DIR}/my-phase.done" ]
}

@test "is_phase_done returns success after touch_done_phase" {
    chroots_lib.touch_done_phase "test-phase"
    run chroots_lib.is_phase_done "test-phase"
    [ "$status" -eq 0 ]
}

@test "is_phase_done returns failure when phase not touched" {
    run chroots_lib.is_phase_done "nonexistent-phase"
    [ "$status" -ne 0 ]
}

# --- package_list_path ---

@test "package_list_path returns correct path" {
    run chroots_lib.package_list_path "00-bedrock"
    [ "$status" -eq 0 ]
    [ "$output" = "${MATRIXOS_DEV_DIR}/build/seeders/00-bedrock/packages.conf" ]
}

@test "package_list_path returns correct path for another seeder" {
    run chroots_lib.package_list_path "10-server"
    [ "$status" -eq 0 ]
    [ "$output" = "${MATRIXOS_DEV_DIR}/build/seeders/10-server/packages.conf" ]
}

@test "package_list_path fails with empty seeder name" {
    run chroots_lib.package_list_path ""
    [ "$status" -eq 1 ]
}

# --- portage_confdir_path ---

@test "portage_confdir_path returns correct path" {
    run chroots_lib.portage_confdir_path "10-server"
    [ "$status" -eq 0 ]
    [ "$output" = "${MATRIXOS_DEV_DIR}/build/seeders/10-server/portage" ]
}

@test "portage_confdir_path fails with empty seeder name" {
    run chroots_lib.portage_confdir_path ""
    [ "$status" -eq 1 ]
}

# --- validate_package_list_path ---

@test "validate_package_list_path succeeds for existing file" {
    local f="${TEST_TMPDIR}/pkg.conf"
    touch "$f"
    run chroots_lib.validate_package_list_path "$f"
    [ "$status" -eq 0 ]
}

@test "validate_package_list_path fails for missing file" {
    run chroots_lib.validate_package_list_path "/nonexistent/path"
    [ "$status" -eq 1 ]
}

@test "validate_package_list_path fails for empty argument" {
    run chroots_lib.validate_package_list_path ""
    [ "$status" -eq 1 ]
}

# --- validate_portage_confdir_path ---

@test "validate_portage_confdir_path succeeds for existing dir" {
    mkdir -p "${TEST_TMPDIR}/portage"
    run chroots_lib.validate_portage_confdir_path "${TEST_TMPDIR}/portage"
    [ "$status" -eq 0 ]
}

@test "validate_portage_confdir_path fails for missing dir" {
    run chroots_lib.validate_portage_confdir_path "/nonexistent/dir"
    [ "$status" -eq 1 ]
}

@test "validate_portage_confdir_path fails for empty argument" {
    run chroots_lib.validate_portage_confdir_path ""
    [ "$status" -eq 1 ]
}

# --- validate_matrixos_git_repo ---

@test "validate_matrixos_git_repo succeeds when flag file exists" {
    run chroots_lib.validate_matrixos_git_repo
    [ "$status" -eq 0 ]
}

@test "validate_matrixos_git_repo fails when flag file missing" {
    rm "${MATRIXOS_DEV_DIR}/.matrixos"
    run chroots_lib.validate_matrixos_git_repo
    [ "$status" -eq 1 ]
}

# --- check_matrixos_private ---

@test "check_matrixos_private succeeds when dir exists" {
    mkdir -p "${TEST_TMPDIR}/priv"
    run chroots_lib.check_matrixos_private "${TEST_TMPDIR}/priv"
    [ "$status" -eq 0 ]
}

@test "check_matrixos_private fails when empty" {
    run chroots_lib.check_matrixos_private ""
    [ "$status" -eq 1 ]
}

@test "check_matrixos_private fails when dir missing" {
    run chroots_lib.check_matrixos_private "${TEST_TMPDIR}/surely-does-not-exist"
    [ "$status" -eq 1 ]
}

# --- store_portage_counter / get_stored_portage_counter ---

@test "store and get portage counter round-trips" {
    chroots_lib.store_portage_counter "42"
    run chroots_lib.get_stored_portage_counter
    [ "$status" -eq 0 ]
    [ "$output" = "42" ]
}

@test "get_stored_portage_counter returns -1 when no file exists" {
    run chroots_lib.get_stored_portage_counter
    [ "$status" -eq 0 ]
    [ "$output" = "-1" ]
}

@test "store_portage_counter fails with empty argument" {
    run chroots_lib.store_portage_counter ""
    [ "$status" -eq 1 ]
}

@test "store_portage_counter overwrites previous value" {
    chroots_lib.store_portage_counter "10"
    chroots_lib.store_portage_counter "99"
    run chroots_lib.get_stored_portage_counter
    [ "$status" -eq 0 ]
    [ "$output" = "99" ]
}

# --- try_get_emerge_jobs_flags ---

@test "try_get_emerge_jobs_flags returns --jobs and --load-average" {
    run chroots_lib.try_get_emerge_jobs_flags 4
    [ "$status" -eq 0 ]
    [[ "$output" == *"--jobs=4"* ]]
    [[ "$output" == *"--load-average=4"* ]]
}

@test "try_get_emerge_jobs_flags returns empty when num_procs is empty" {
    run chroots_lib.try_get_emerge_jobs_flags ""
    [ "$status" -eq 0 ]
    [ -z "$output" ]
}

# --- emerge_common_args ---

@test "emerge_common_args includes expected flags" {
    run chroots_lib.emerge_common_args 4
    [ "$status" -eq 0 ]
    [[ "$output" == *"--buildpkg"* ]]
    [[ "$output" == *"--usepkg"* ]]
    [[ "$output" == *"--usepkg-exclude-live=y"* ]]
    [[ "$output" == *"--verbose"* ]]
    [[ "$output" == *"--binpkg-respect-use=y"* ]]
    [[ "$output" == *"--quiet-build=y"* ]]
    [[ "$output" == *"--jobs=4"* ]]
}

# --- emerge_common_rebuild_args ---

@test "emerge_common_rebuild_args includes expected flags" {
    run chroots_lib.emerge_common_rebuild_args 4
    [ "$status" -eq 0 ]
    [[ "$output" == *"--quiet-build=y"* ]]
    [[ "$output" == *"--verbose"* ]]
    [[ "$output" == *"--jobs=4"* ]]
}

@test "emerge_common_rebuild_args does not include --buildpkg" {
    run chroots_lib.emerge_common_rebuild_args 4
    [ "$status" -eq 0 ]
    [[ "$output" != *"--buildpkg"* ]]
}

# --- default_clean_temporary_artifacts (with stubbed env-update) ---

@test "default_clean_temporary_artifacts removes expected dirs" {
    # Stub env-update.
    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    # Create the dirs it should clean.
    mkdir -p /var/tmp/portage 2>/dev/null || skip "Cannot create /var/tmp/portage (not root)"
    mkdir -p /var/cache/revdep-rebuild 2>/dev/null || skip "Cannot create /var/cache/revdep-rebuild"

    run chroots_lib.default_clean_temporary_artifacts
    [ "$status" -eq 0 ]
}

# --- default_buildenv_bootstrap error paths (with stubs) ---

@test "default_buildenv_bootstrap fails with empty seeder name" {
    run chroots_lib.default_buildenv_bootstrap ""
    [ "$status" -eq 1 ]
}

# --- default_build_everything ---

@test "default_build_everything fails with empty seeder name" {
    run chroots_lib.default_build_everything ""
    [ "$status" -eq 1 ]
}

@test "default_build_everything passes --changed-deps, --with-bdeps=y and packages from packages.conf" {
    mkdir -p "${MATRIXOS_DEV_DIR}/build/seeders/20-gnome"
    cat > "${MATRIXOS_DEV_DIR}/build/seeders/20-gnome/packages.conf" << 'EOF'
# comment line

media-libs/mesa
media-video/pipewire
EOF

    cat > "${STUB_BIN}/emerge" << 'EOF'
#!/bin/bash
echo "EMERGE_CALLED: $*"
EOF
    chmod +x "${STUB_BIN}/emerge"

    cat > "${STUB_BIN}/env-update" << 'EOF'
#!/bin/bash
exit 0
EOF
    chmod +x "${STUB_BIN}/env-update"

    run chroots_lib.default_build_everything "20-gnome"
    [ "$status" -eq 0 ]
    [[ "$output" == *"EMERGE_CALLED:"* ]]
    [[ "$output" == *"--update --newuse --deep --changed-deps --with-bdeps=y -v"* ]]
    [[ "$output" == *"media-libs/mesa media-video/pipewire"* ]]
}

@test "default_build_everything appends deduplicated SEEDER_EXTRA_PACKAGES and rejects flags" {
    mkdir -p "${MATRIXOS_DEV_DIR}/build/seeders/22-kde"
    cat > "${MATRIXOS_DEV_DIR}/build/seeders/22-kde/packages.conf" << 'EOF'
media-libs/mesa
EOF

    cat > "${STUB_BIN}/emerge" << 'EOF'
#!/bin/bash
echo "EMERGE_CALLED: $*"
EOF
    chmod +x "${STUB_BIN}/emerge"
    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    SEEDER_EXTRA_PACKAGES="media-libs/mesa app-editors/neovim sys-process/fastfetch" \
        run chroots_lib.default_build_everything "22-kde"
    [ "$status" -eq 0 ]
    [[ "$output" == *">> [extra] app-editors/neovim"* ]]
    [[ "$output" == *">> [extra] sys-process/fastfetch"* ]]
    [[ "$output" != *">> [extra] media-libs/mesa"* ]]
    [[ "$output" == *"media-libs/mesa app-editors/neovim sys-process/fastfetch"* ]]

    SEEDER_EXTRA_PACKAGES="--depclean app-editors/neovim" \
        run chroots_lib.default_build_everything "22-kde"
    [ "$status" -ne 0 ]
    [[ "$output" == *"flags starting with '-' are not allowed"* ]]

    SEEDER_EXTRA_PACKAGES=">=dev-lang/go-1.27:0::matrixos" \
        run chroots_lib.default_build_everything "22-kde"
    [ "$status" -eq 0 ]
    [[ "$output" == *">> [extra] >=dev-lang/go-1.27:0::matrixos"* ]]

    SEEDER_EXTRA_PACKAGES='$(id)' \
        run chroots_lib.default_build_everything "22-kde"
    [ "$status" -ne 0 ]
    [[ "$output" == *"disallowed shell metacharacter"* ]]
}

@test "apply_make_conf_overrides writes, replaces, strips, and validates" {
    local mc="${TEST_TMPDIR}/make.conf"
    cat > "${mc}" << 'EOF'
COMMON_FLAGS="-O2 -pipe -march=x86-64-v3"
USE="wayland"
EOF

    # Unset vars leave file untouched.
    run chroots_lib.apply_make_conf_overrides "${mc}"
    [ "$status" -eq 0 ]
    ! grep -q 'matrixos-seeder-overrides' "${mc}"

    # Initial write.
    SEEDER_COMMON_FLAGS="-O2 -pipe -march=native" \
    SEEDER_EXTRA_USE="lto -debug" \
    SEEDER_CPU_FLAGS_X86="aes avx2" \
    SEEDER_PORTAGE_FEATURES="ccache" \
        run chroots_lib.apply_make_conf_overrides "${mc}"
    [ "$status" -eq 0 ]
    grep -q 'COMMON_FLAGS="-O2 -pipe -march=native"' "${mc}"
    grep -q 'USE="${USE} lto -debug"' "${mc}"
    grep -q 'CPU_FLAGS_X86="aes avx2"' "${mc}"
    grep -q 'FEATURES="${FEATURES} ccache"' "${mc}"

    # Idempotent replace.
    SEEDER_COMMON_FLAGS="-O2 -pipe -march=x86-64-v2" \
        run chroots_lib.apply_make_conf_overrides "${mc}"
    [ "$status" -eq 0 ]
    [ "$(grep -c '^# BEGIN matrixos-seeder-overrides$' "${mc}")" -eq 1 ]
    grep -q 'COMMON_FLAGS="-O2 -pipe -march=x86-64-v2"' "${mc}"
    ! grep -q 'CPU_FLAGS_X86=' "${mc}"

    # Clearing all vars removes block cleanly.
    run chroots_lib.apply_make_conf_overrides "${mc}"
    [ "$status" -eq 0 ]
    ! grep -q 'matrixos-seeder-overrides' "${mc}"
    grep -q 'USE="wayland"' "${mc}"

    # Rejects shell injection.
    SEEDER_COMMON_FLAGS='-O2 $(id)' \
        run chroots_lib.apply_make_conf_overrides "${mc}"
    [ "$status" -ne 0 ]
}

@test "generic_build respects SEEDER_MAKEOPTS" {
    cat > "${STUB_BIN}/emerge" << 'EOF'
#!/bin/bash
echo "MAKEOPTS=${MAKEOPTS:-}"
EOF
    chmod +x "${STUB_BIN}/emerge"
    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    SEEDER_MAKEOPTS="-j5 -l4" run chroots_lib.generic_build dev-libs/foo
    [ "$status" -eq 0 ]
    [[ "$output" == *"MAKEOPTS=-j5 -l4"* ]]

    SEEDER_MAKEOPTS='-j2 $(id)' run chroots_lib.generic_build dev-libs/foo
    [ "$status" -ne 0 ]
}

# --- rebuild_before_portage_counter error path ---

@test "rebuild_before_portage_counter fails with empty argument" {
    run chroots_lib.rebuild_before_portage_counter ""
    [ "$status" -eq 1 ]
}

# --- _seeder_features ---

@test "_seeder_features sets ephemeral seeder FEATURES trims and preserves caller FEATURES" {
    local trims="-merge-sync -merge-wait -news -binpkg-logs -unmerge-logs"

    run env -u FEATURES bash -c 'source "$1" && chroots_lib._seeder_features' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "${trims}" ]

    run env FEATURES="" bash -c 'source "$1" && chroots_lib._seeder_features' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "${trims}" ]

    run env FEATURES="keepwork" bash -c 'source "$1" && chroots_lib._seeder_features' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "keepwork ${trims}" ]

    run env FEATURES="merge-sync merge-wait" bash -c 'source "$1" && chroots_lib._seeder_features' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "merge-sync merge-wait ${trims}" ]
}

# --- generic_build with stubbed emerge ---

@test "generic_build calls emerge with common args" {
    local trims="-merge-sync -merge-wait -news -binpkg-logs -unmerge-logs"

    # Stub emerge to just echo its args and FEATURES.
    cat > "${STUB_BIN}/emerge" << 'EOF'
#!/bin/bash
echo "FEATURES=${FEATURES:-}"
echo "EMERGE_CALLED: $*"
EOF
    chmod +x "${STUB_BIN}/emerge"

    # Stub env-update.
    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    run env -u FEATURES bash -c 'source "$1" && shift && "$@"' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh" chroots_lib.generic_build --newuse dev-libs/foo
    [ "$status" -eq 0 ]
    [[ $'\n'"${output}"$'\n' == *$'\n'"FEATURES=${trims}"$'\n'* ]]
    [[ "$output" == *"EMERGE_CALLED:"* ]]
    [[ "$output" == *"--buildpkg"* ]]
    [[ "$output" == *"--newuse"* ]]
    [[ "$output" == *"dev-libs/foo"* ]]

    run env FEATURES="keepwork" bash -c 'source "$1" && shift && "$@"' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh" chroots_lib.generic_build dev-libs/foo
    [ "$status" -eq 0 ]
    [[ $'\n'"${output}"$'\n' == *$'\n'"FEATURES=keepwork ${trims}"$'\n'* ]]
}

# --- generic_forced_rebuild with stubbed emerge ---

@test "generic_forced_rebuild calls emerge with rebuild args" {
    local trims="-merge-sync -merge-wait -news -binpkg-logs -unmerge-logs"

    cat > "${STUB_BIN}/emerge" << 'EOF'
#!/bin/bash
echo "FEATURES=${FEATURES:-}"
echo "EMERGE_CALLED: $*"
EOF
    chmod +x "${STUB_BIN}/emerge"

    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    run env -u FEATURES bash -c 'source "$1" && shift && "$@"' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh" chroots_lib.generic_forced_rebuild --oneshot dev-libs/bar
    [ "$status" -eq 0 ]
    [[ $'\n'"${output}"$'\n' == *$'\n'"FEATURES=${trims}"$'\n'* ]]
    [[ "$output" == *"EMERGE_CALLED:"* ]]
    [[ "$output" == *"--oneshot"* ]]
    [[ "$output" == *"dev-libs/bar"* ]]
    # Should NOT contain --buildpkg (rebuild args, not common args).
    [[ "$output" != *"--buildpkg"* ]]
}

# --- detect_broken_packages with stubbed revdep-rebuild ---

@test "detect_broken_packages applies seeder FEATURES trims" {
    local trims="-merge-sync -merge-wait -news -binpkg-logs -unmerge-logs"

    cat > "${STUB_BIN}/revdep-rebuild" << 'EOF'
#!/bin/bash
echo "FEATURES=${FEATURES:-}"
echo "REVDEP_CALLED: $*"
EOF
    chmod +x "${STUB_BIN}/revdep-rebuild"

    echo '#!/bin/bash
exit 0' > "${STUB_BIN}/env-update"
    chmod +x "${STUB_BIN}/env-update"

    run env -u FEATURES bash -c 'source "$1" && shift && "$@"' _ "${BATS_TEST_DIRNAME}/chroots_lib.sh" chroots_lib.detect_broken_packages
    [ "$status" -eq 0 ]
    [[ $'\n'"${output}"$'\n' == *$'\n'"FEATURES=${trims}"$'\n'* ]]
    [[ "$output" == *"REVDEP_CALLED:"* ]]
}

# --- setup_zombie_reaper ---

@test "setup_zombie_reaper installs CHLD trap" {
    run chroots_lib.setup_zombie_reaper
    [ "$status" -eq 0 ]
    [[ "$output" == *"Installing SIGCHLD zombie reaper"* ]]
}

# --- setup_cleanup ---

@test "setup_cleanup installs EXIT trap" {
    run chroots_lib.setup_cleanup
    [ "$status" -eq 0 ]
    [[ "$output" == *"Setting up EXIT trap"* ]]
}

# --- setup_cancellation ---

@test "setup_cancellation installs TERM/INT trap" {
    run chroots_lib.setup_cancellation
    [ "$status" -eq 0 ]
    [[ "$output" == *"Installing SIGTERM/SIGINT cancellation trap"* ]]
}

# --- _reap_zombies ---

@test "_reap_zombies does not error" {
    run chroots_lib._reap_zombies
    [ "$status" -eq 0 ]
}

# --- setup ---

@test "setup skips namespace traps when not PID 1" {
    # Stub mount-related commands to avoid real mounts.
    cat > "${STUB_BIN}/mountpoint" << 'EOF'
#!/bin/bash
# Pretend everything is already mounted.
exit 0
EOF
    chmod +x "${STUB_BIN}/mountpoint"

    cat > "${STUB_BIN}/readlink" << 'EOF'
#!/bin/bash
echo "/usr/bin/bash"
EOF
    chmod +x "${STUB_BIN}/readlink"

    run chroots_lib.setup
    [ "$status" -eq 0 ]
    # Since we're not PID 1, it should mention skipping.
    [[ "$output" == *"Not PID 1"* ]]
    [[ "$output" == *"Skipping namespace traps"* ]]
    # Should still dump mount info and PID 1 identity.
    [[ "$output" == *"Dump of /proc/self/mountinfo"* ]]
    [[ "$output" == *"PID 1 is"* ]]
}

# --- cleanup ---

@test "cleanup does not error" {
    run chroots_lib.cleanup
    [ "$status" -eq 0 ]
}

# --- default_portage_bootstrap with stubs ---

@test "default_portage_bootstrap enables and syncs repos" {
    cat > "${STUB_BIN}/eselect" << 'EOF'
#!/bin/bash
echo "ESELECT: $*"
EOF
    chmod +x "${STUB_BIN}/eselect"

    cat > "${STUB_BIN}/emaint" << 'EOF'
#!/bin/bash
echo "EMAINT: $*"
EOF
    chmod +x "${STUB_BIN}/emaint"

    run chroots_lib.default_portage_bootstrap "gentoo" "musl"
    [ "$status" -eq 0 ]
    [[ "$output" == *"ESELECT: repository enable gentoo"* ]]
    [[ "$output" == *"ESELECT: repository enable musl"* ]]
    [[ "$output" == *"EMAINT: --repo=gentoo sync"* ]]
    [[ "$output" == *"EMAINT: --repo=musl sync"* ]]
}

# --- clean_old_binpkgs ---

_stub_find_and_emaint() {
    export FIND_LOG="${TEST_TMPDIR}/find.log"
    export EMAINT_LOG="${TEST_TMPDIR}/emaint.log"
    cat > "${STUB_BIN}/find" << 'STUB'
#!/bin/bash
echo "$*" >> "$FIND_LOG"
STUB
    chmod +x "${STUB_BIN}/find"

    cat > "${STUB_BIN}/emaint" << 'STUB'
#!/bin/bash
echo "$*" >> "$EMAINT_LOG"
STUB
    chmod +x "${STUB_BIN}/emaint"
}

_stub_findmnt() {
    local opts="${1}"
    cat > "${STUB_BIN}/findmnt" << STUB
#!/bin/bash
echo "${opts}"
STUB
    chmod +x "${STUB_BIN}/findmnt"
}

@test "clean_old_binpkgs skips eviction when mounted with noatime" {
    _stub_findmnt "rw,noatime,seclabel"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]
    [[ "$output" == *"mounted with noatime"* ]]
    [[ "$output" == *"Skipping atime-based eviction"* ]]
    # find and emaint must NOT have been called.
    [ ! -f "${FIND_LOG}" ]
    [ ! -f "${EMAINT_LOG}" ]
}

@test "clean_old_binpkgs skips eviction when noatime is first option" {
    _stub_findmnt "noatime,rw"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Skipping atime-based eviction"* ]]
    [ ! -f "${FIND_LOG}" ]
}

@test "clean_old_binpkgs proceeds with relatime mount" {
    _stub_findmnt "rw,relatime,seclabel"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Sweeping"* ]]
    [ -f "${FIND_LOG}" ]
}

@test "clean_old_binpkgs proceeds when findmnt is unavailable" {
    # No findmnt stub → the real findmnt will fail or return something benign.
    cat > "${STUB_BIN}/findmnt" << 'STUB'
#!/bin/bash
exit 1
STUB
    chmod +x "${STUB_BIN}/findmnt"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Sweeping"* ]]
}

@test "clean_old_binpkgs invokes find for stale .tbz2, .gpkg.tar, .xpak files" {
    _stub_findmnt "rw,relatime"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]

    # First find call: stale package deletion.
    local line1
    line1=$(sed -n '1p' "${FIND_LOG}")
    [[ "${line1}" == "/var/cache/binpkgs"* ]]
    [[ "${line1}" == *"-type f"* ]]
    [[ "${line1}" == *"*.tbz2"* ]]
    [[ "${line1}" == *"*.gpkg.tar"* ]]
    [[ "${line1}" == *"*.xpak"* ]]
    [[ "${line1}" == *"-atime +30"* ]]
    [[ "${line1}" == *"-print"* ]]
    [[ "${line1}" == *"-delete"* ]]
}

@test "clean_old_binpkgs prunes empty directories with -mindepth 1" {
    _stub_findmnt "rw,relatime"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]

    # Second find call: empty directory pruning.
    local line2
    line2=$(sed -n '2p' "${FIND_LOG}")
    [[ "${line2}" == "/var/cache/binpkgs -mindepth 1 -type d -empty -delete" ]]
}

@test "clean_old_binpkgs calls emaint binhost --fix" {
    _stub_findmnt "rw,relatime"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]

    local emaint_call
    emaint_call=$(cat "${EMAINT_LOG}")
    [ "${emaint_call}" = "binhost --fix" ]
}

@test "clean_old_binpkgs prints sweep and completion messages" {
    _stub_findmnt "rw,relatime"
    _stub_find_and_emaint

    run chroots_lib.clean_old_binpkgs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Sweeping /var/cache/binpkgs for binpkgs unread in 30 days"* ]]
    [[ "$output" == *"Binary packages cache eviction complete"* ]]
}

# Note: Error propagation when find/emaint fails is handled by set -eu (script
# convention) and cannot be tested through bats' `run` which disables set -e.

# --- update_dconf ---

@test "update_dconf runs dconf update with umask 0022 without mutating caller umask" {
    cat > "${STUB_BIN}/dconf" << EOF
#!/bin/bash
printf '%s %s' "\$*" "\$(umask)" > "${TEST_TMPDIR}/dconf.out"
EOF
    chmod +x "${STUB_BIN}/dconf"

    local old_umask after_umask
    old_umask="$(umask)"
    umask 0077
    chroots_lib.update_dconf
    after_umask="$(umask)"
    umask "${old_umask}"

    [ "$(cat "${TEST_TMPDIR}/dconf.out")" = "update 0022" ]
    [ "${after_umask}" = "0077" ]
}

@test "update_dconf fails when dconf fails" {
    cat > "${STUB_BIN}/dconf" << EOF
#!/bin/bash
touch "${TEST_TMPDIR}/dconf.called"
exit 1
EOF
    chmod +x "${STUB_BIN}/dconf"

    run chroots_lib.update_dconf
    [ -f "${TEST_TMPDIR}/dconf.called" ]
    [ "$status" -ne 0 ]
}

# --- clean_old_distfiles ---

_stub_find_only() {
    export FIND_LOG="${TEST_TMPDIR}/find.log"
    cat > "${STUB_BIN}/find" << 'STUB'
#!/bin/bash
echo "$*" >> "$FIND_LOG"
STUB
    chmod +x "${STUB_BIN}/find"
}

@test "clean_old_distfiles skips eviction when mounted with noatime" {
    _stub_findmnt "rw,noatime"
    _stub_find_only

    run chroots_lib.clean_old_distfiles
    [ "$status" -eq 0 ]
    [[ "$output" == *"mounted with noatime"* ]]
    [[ "$output" == *"Skipping atime-based eviction"* ]]
    [ ! -f "${FIND_LOG}" ]
}

@test "clean_old_distfiles invokes find for stale distfiles" {
    _stub_findmnt "rw,relatime"
    _stub_find_only

    run chroots_lib.clean_old_distfiles
    [ "$status" -eq 0 ]

    local line1
    line1=$(sed -n '1p' "${FIND_LOG}")
    [[ "${line1}" == "/var/cache/distfiles"* ]]
    [[ "${line1}" == *"-type f"* ]]
    [[ "${line1}" == *"-atime +30"* ]]
    [[ "${line1}" == *"-print"* ]]
    [[ "${line1}" == *"-delete"* ]]
}

@test "clean_old_distfiles does not filter by extension" {
    _stub_findmnt "rw,relatime"
    _stub_find_only

    run chroots_lib.clean_old_distfiles
    [ "$status" -eq 0 ]

    local line1
    line1=$(sed -n '1p' "${FIND_LOG}")
    # Distfiles are arbitrary tarballs — no extension filter.
    [[ "${line1}" != *"-name"* ]]
}

@test "clean_old_distfiles prunes empty directories with -mindepth 1" {
    _stub_findmnt "rw,relatime"
    _stub_find_only

    run chroots_lib.clean_old_distfiles
    [ "$status" -eq 0 ]

    local line2
    line2=$(sed -n '2p' "${FIND_LOG}")
    [[ "${line2}" == "/var/cache/distfiles -mindepth 1 -type d -empty -delete" ]]
}

@test "clean_old_distfiles prints sweep and completion messages" {
    _stub_findmnt "rw,relatime"
    _stub_find_only

    run chroots_lib.clean_old_distfiles
    [ "$status" -eq 0 ]
    [[ "$output" == *"Sweeping /var/cache/distfiles for distfiles unread in 30 days"* ]]
    [[ "$output" == *"Distfiles cache eviction complete"* ]]
}

@test "_try_get_procs uses SEEDER_MAX_PROCS and SEEDER_MAX_MEM_GIB when cgroups absent" {
    chroots_lib.try_get_cgroup_cpuset() { return 1; }
    chroots_lib.try_get_cgroup_cpu_max() { return 1; }
    chroots_lib.try_get_cgroup_memory_max() { return 1; }

    export SEEDER_MAX_PROCS=3
    export SEEDER_MAX_MEM_GIB=8
    run chroots_lib._try_get_procs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Using SEEDER_MAX_PROCS=3"* ]]
    [[ "$output" == *"Using SEEDER_MAX_MEM_GIB=8"* ]]
    [ "${lines[-1]}" = "3" ]
}

@test "_try_get_procs caps unconstrained cgroup limits with SEEDER_MAX_PROCS and SEEDER_MAX_MEM_GIB" {
    chroots_lib.try_get_cgroup_cpuset() { echo "6"; }
    chroots_lib.try_get_cgroup_memory_max() { echo "32"; }

    export SEEDER_MAX_PROCS=2
    export SEEDER_MAX_MEM_GIB=4
    run chroots_lib._try_get_procs
    [ "$status" -eq 0 ]
    [[ "$output" == *"Using SEEDER_MAX_PROCS=2"* ]]
    [[ "$output" == *"Using SEEDER_MAX_MEM_GIB=4"* ]]
    [ "${lines[-1]}" = "2" ]
}

@test "_try_get_procs clamps num_gib_procs to at least 1 when SEEDER_MAX_MEM_GIB is 1" {
    chroots_lib.try_get_cgroup_cpuset() { return 1; }
    chroots_lib.try_get_cgroup_cpu_max() { return 1; }
    chroots_lib.try_get_cgroup_memory_max() { return 1; }

    export SEEDER_MAX_PROCS=4
    export SEEDER_MAX_MEM_GIB=1
    run chroots_lib._try_get_procs
    [ "$status" -eq 0 ]
    [ "${lines[-1]}" = "1" ]
}

@test "_try_get_procs ignores invalid SEEDER_MAX_PROCS values" {
    chroots_lib.try_get_cgroup_cpuset() { return 1; }
    chroots_lib.try_get_cgroup_cpu_max() { return 1; }
    chroots_lib.try_get_cgroup_memory_max() { echo "32"; }

    cat > "${STUB_BIN}/nproc" << 'STUB'
#!/bin/bash
echo "4"
STUB
    chmod +x "${STUB_BIN}/nproc"

    export SEEDER_MAX_PROCS="0"
    run chroots_lib._try_get_procs
    [ "$status" -eq 0 ]
    [[ "$output" != *"Using SEEDER_MAX_PROCS"* ]]
    [ "${lines[-1]}" = "4" ]
}
