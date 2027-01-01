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

@test "_parse_run_env handles FORCE_SEEDS and rejects RESUME+FORCE_SEEDS" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
ONLY_SEEDERS=22-kde
RESUME=false
FORCE_SEEDS=true
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${FORCE_SEEDS}" = "true" ]
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--force-seeds"* ]]
    [[ "${CLI_ARGS[*]}" != *"--resume"* ]]

    SUBCMD=seeds
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--force"* ]]
    [[ "${CLI_ARGS[*]}" != *"--force-seeds"* ]]

    SUBCMD=releases
    _build_cli_args
    [[ "${CLI_ARGS[*]}" != *"--force"* ]]

    SUBCMD=images
    _build_cli_args
    [[ "${CLI_ARGS[*]}" != *"--force"* ]]

    cat > "${TMPDIR_TEST}/bad-bool.env" <<'EOF'
ACTION=build
SUBCMD=all
FORCE_SEEDS=yes
EOF
    run _parse_run_env "${TMPDIR_TEST}/bad-bool.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid boolean"* ]]

    cat > "${TMPDIR_TEST}/conflict.env" <<'EOF'
ACTION=build
SUBCMD=all
RESUME=true
FORCE_SEEDS=true
EOF
    run _parse_run_env "${TMPDIR_TEST}/conflict.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"RESUME and FORCE_SEEDS cannot both be true"* ]]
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

@test "_parse_run_env accepts valid CLEAN_TARGETS and clean-chroots alias" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=chroots,releases,ostree,images,logs
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "clean" ]
    [ "${CLEAN_TARGETS}" = "chroots,releases,ostree,images,logs" ]

    CLEAN_TARGETS=""
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean-chroots
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "clean-chroots" ]
    [ "${CLEAN_TARGETS}" = "chroots" ]
}

@test "_parse_run_env rejects empty, trailing-comma, and unknown CLEAN_TARGETS" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=chroots,
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=chroots,,logs
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=binpkgs
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean-chroots
CLEAN_TARGETS=ostree
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
CLEAN_TARGETS=chroots
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
}

@test "_run_clean deletes only selected targets and refuses symlinks" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    mkdir -p \
        "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1" \
        "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1.ostree_rootfs" \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/ostree/repo" \
        "${MATRIXOS_DIR}/out/ostree-gpg-private" \
        "${MATRIXOS_DIR}/out/images" \
        "${MATRIXOS_DIR}/logs"
    touch \
        "${MATRIXOS_DIR}/out/seeder/binpkgs/keep.gpkg.tar" \
        "${MATRIXOS_DIR}/ostree/repo/obj" \
        "${MATRIXOS_DIR}/out/ostree-gpg-private/key" \
        "${MATRIXOS_DIR}/out/images/a.img.xz" \
        "${MATRIXOS_DIR}/out/images/b.img.zst" \
        "${MATRIXOS_DIR}/logs/run.log"

    # First clean only releases (*.ostree_rootfs) — seed chroot and binpkgs remain.
    CLEAN_TARGETS="releases"
    _run_clean
    [ ! -e "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1.ostree_rootfs" ]
    [ -d "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1" ]
    [ -f "${MATRIXOS_DIR}/out/seeder/binpkgs/keep.gpkg.tar" ]

    # Next clean ostree + images + logs — bedrock-1 and binpkgs still remain.
    CLEAN_TARGETS="ostree,images,logs"
    _run_clean
    [ -d "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1" ]
    [ -f "${MATRIXOS_DIR}/out/seeder/binpkgs/keep.gpkg.tar" ]
    [ ! -e "${MATRIXOS_DIR}/ostree/repo/obj" ]
    [ ! -e "${MATRIXOS_DIR}/out/ostree-gpg-private/key" ]
    [ ! -e "${MATRIXOS_DIR}/out/images/a.img.xz" ]
    [ ! -e "${MATRIXOS_DIR}/out/images/b.img.zst" ]
    [ ! -e "${MATRIXOS_DIR}/logs/run.log" ]

    # Clean chroots removes bedrock-1 while preserving binpkgs.
    CLEAN_TARGETS="chroots"
    _run_clean
    [ ! -e "${MATRIXOS_DIR}/out/seeder/chroots/bedrock-1" ]
    [ -f "${MATRIXOS_DIR}/out/seeder/binpkgs/keep.gpkg.tar" ]

    # Symlink refusal.
    rm -rf "${MATRIXOS_DIR}/logs"
    ln -s "${TMPDIR_TEST}/outside" "${MATRIXOS_DIR}/logs"
    run _assert_safe_workspace_dir "${MATRIXOS_DIR}/logs"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"symlink"* ]]

    # Workspace root, trailing/double slashes, newlines, and protected ancestor/cache/leaf dirs must be refused.
    local bad=""
    for bad in \
        "${WORKSPACE}/" \
        "${WORKSPACE}//" \
        "${WORKSPACE}//matrixos" \
        "${MATRIXOS_DIR}" \
        "${MATRIXOS_DIR}/out" \
        "${MATRIXOS_DIR}//out" \
        "${MATRIXOS_DIR}/out/seeder" \
        "${MATRIXOS_DIR}/out//seeder" \
        "${MATRIXOS_DIR}/out/seeder/binpkgs" \
        "${MATRIXOS_DIR}/out/seeder//binpkgs" \
        "${MATRIXOS_DIR}/out/seeder/binpkgs/sub" \
        "${MATRIXOS_DIR}/out/seeder/distfiles" \
        "${MATRIXOS_DIR}/out/seeder/downloads" \
        "${MATRIXOS_DIR}/private" \
        "${MATRIXOS_DIR}//private" \
        "${MATRIXOS_DIR}/private/sub" \
        "${MATRIXOS_DIR}/logs"$'\n'"extra"; do
        run _assert_safe_workspace_dir "${bad}"
        [ "${status}" -ne 0 ]
    done
}

@test "_resolve_workspace_cfg_dir uses vector cfg within workspace and safely falls back" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    mkdir -p "${MATRIXOS_DIR}/vector" "${MATRIXOS_DIR}/custom/imgs"

    # Missing vector binary -> default fallback.
    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [ "${output}" = "${MATRIXOS_DIR}/out/images" ]

    # Custom path inside workspace (relative and trailing slash).
    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
echo "Imager.ImagesDir=custom/imgs/"
EOF
    chmod +x "${MATRIXOS_DIR}/vector/vector"
    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [ "${output}" = "${MATRIXOS_DIR}/custom/imgs" ]

    # Escaping absolute path -> fallback.
    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
echo "Imager.ImagesDir=/etc"
EOF
    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"${MATRIXOS_DIR}/out/images" ]]

    # Dotdot traversal -> fallback.
    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
echo "Imager.ImagesDir=../escape"
EOF
    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"${MATRIXOS_DIR}/out/images" ]]

    # Symlinked directory -> fallback.
    ln -s "${TMPDIR_TEST}/outside" "${MATRIXOS_DIR}/sym-imgs"
    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
echo "Imager.ImagesDir=sym-imgs"
EOF
    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"${MATRIXOS_DIR}/out/images" ]]
}

@test "_parse_run_env validates enter and list-chroots actions" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=enter
ENTER_TARGET=bedrock-20261221
ENTER_TERM=xterm-256color
ENTER_ROWS=40
ENTER_COLS=120
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "enter" ]
    [ "${ENTER_TARGET}" = "bedrock-20261221" ]
    [ "${ENTER_TERM}" = "xterm-256color" ]
    [ "${ENTER_ROWS}" = "40" ]
    [ "${ENTER_COLS}" = "120" ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=enter
ENTER_TARGET=../escape
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=check
ENTER_TARGET=00-bedrock
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]

    ENTER_TARGET=""
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=list-chroots
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "list-chroots" ]

    # Reject leading-zero octal edge cases (08, 09, 0999) and zero/overflow sizes.
    for bad in 0 08 09 0999 501; do
        run _validate_enter_params "00-bedrock" "xterm-256color" "${bad}" "80"
        [ "${status}" -ne 0 ]
        run _validate_enter_params "00-bedrock" "xterm-256color" "24" "${bad}"
        [ "${status}" -ne 0 ]
    done
}

# PTY tests for _live_shell_loop live in stage0_pty_test.go (run via go test ./dev/appimage/stage0/...).

@test "_emit_chroots_list delegates to vector dev enter --list and filters output" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    mkdir -p "${MATRIXOS_DIR}/vector"

    # Missing vector binary -> empty list.
    run _emit_chroots_list
    [ "${status}" -eq 0 ]
    [ "${output}" = "__MATRIXOS_CHROOTS=" ]

    # Stub vector dev enter --list with valid and invalid entries.
    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
if [[ "$*" == "dev enter --list" ]]; then
    printf 'bedrock-20261221:done\n'
    printf 'server-20261221:partial\n'
    printf '../escape:done\n'
    printf 'bad status:unknown\n'
    printf 'noise line\n'
    exit 0
fi
exit 1
EOF
    chmod +x "${MATRIXOS_DIR}/vector/vector"

    run _emit_chroots_list
    [ "${status}" -eq 0 ]
    [ "${output}" = "__MATRIXOS_CHROOTS=bedrock-20261221:done,server-20261221:partial" ]
}

@test "_load_kvm_module selects kvm_amd/kvm_intel from cpuinfo flags and skips when absent" {
    mkdir -p "${TMPDIR_TEST}/bin"
    local log="${TMPDIR_TEST}/modprobe.log"
    cat > "${TMPDIR_TEST}/bin/modprobe" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${log}"
EOF
    chmod 0755 "${TMPDIR_TEST}/bin/modprobe"
    local orig_path="${PATH}"
    PATH="${TMPDIR_TEST}/bin:${orig_path}"

    # AMD-V (svm) loads kvm_amd only.
    printf 'model name\t: Test CPU\nflags\t\t: fpu svm avx\n' > "${TMPDIR_TEST}/cpuinfo"
    _load_kvm_module "${TMPDIR_TEST}/cpuinfo" "${TMPDIR_TEST}/no-kvm"
    [ "$(cat "${log}")" = "kvm_amd" ]

    # Intel VT-x (vmx) loads kvm_intel only.
    rm -f "${log}"
    printf 'model name\t: Test CPU\nflags\t\t: fpu vmx avx\n' > "${TMPDIR_TEST}/cpuinfo"
    _load_kvm_module "${TMPDIR_TEST}/cpuinfo" "${TMPDIR_TEST}/no-kvm"
    [ "$(cat "${log}")" = "kvm_intel" ]

    # Non-flag lines and partial flag names must not trigger modprobe.
    rm -f "${log}"
    printf 'model name\t: AMD svm vmx\nflags\t\t: fpu svm_lock foo-vmx\n' > "${TMPDIR_TEST}/cpuinfo"
    _load_kvm_module "${TMPDIR_TEST}/cpuinfo" "${TMPDIR_TEST}/no-kvm"
    [ ! -e "${log}" ]

    # Existing /dev/kvm skips modprobe even when svm is present.
    printf 'flags\t\t: fpu svm avx\n' > "${TMPDIR_TEST}/cpuinfo"
    touch "${TMPDIR_TEST}/kvm"
    _load_kvm_module "${TMPDIR_TEST}/cpuinfo" "${TMPDIR_TEST}/kvm"
    [ ! -e "${log}" ]

    PATH="${orig_path}"
}

@test "_emit_chroots_list and _resolve_workspace_cfg_dir ignore stdout on non-zero vector exit" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    mkdir -p "${MATRIXOS_DIR}/vector"

    cat > "${MATRIXOS_DIR}/vector/vector" <<'EOF'
#!/bin/bash
echo "Usage: vector dev enter [--list | ...]"
echo "bedrock-20261221:done"
echo "Imager.ImagesDir=bogus"
exit 2
EOF
    chmod +x "${MATRIXOS_DIR}/vector/vector"

    run _emit_chroots_list
    [ "${status}" -eq 0 ]
    [ "${output}" = "__MATRIXOS_CHROOTS=" ]

    run _resolve_workspace_cfg_dir "Imager.ImagesDir" "${MATRIXOS_DIR}/out/images"
    [ "${status}" -eq 0 ]
    [ "${output}" = "${MATRIXOS_DIR}/out/images" ]
}

@test "_parse_run_env validates CLEAN_CHROOTS and ACTION=shell" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=chroots,logs
CLEAN_CHROOTS=bedrock-20261221,server-20261221
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "clean" ]
    [ "${CLEAN_TARGETS}" = "chroots,logs" ]
    [ "${CLEAN_CHROOTS}" = "bedrock-20261221,server-20261221" ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=logs
CLEAN_CHROOTS=bedrock-20261221
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"CLEAN_CHROOTS is only valid"* ]]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
CLEAN_CHROOTS=bedrock-20261221
EOF
    CLEAN_TARGETS=""
    CLEAN_CHROOTS=""
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"CLEAN_CHROOTS is only valid"* ]]

    local bad=""
    for bad in "bedrock-20261221," "../evil" "a/b" "bedrock..20261221" "bad;id" "bedrock-20261221.ostree_rootfs"; do
        cat > "${TMPDIR_TEST}/run.env" <<EOF
ACTION=clean
CLEAN_TARGETS=chroots
CLEAN_CHROOTS=${bad}
EOF
        CLEAN_TARGETS=""
        CLEAN_CHROOTS=""
        run _parse_run_env "${TMPDIR_TEST}/run.env"
        [ "${status}" -ne 0 ]
    done

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=shell
ENTER_TERM=xterm-256color
ENTER_ROWS=30
ENTER_COLS=100
EOF
    CLEAN_TARGETS=""
    CLEAN_CHROOTS=""
    ENTER_TARGET=""
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "shell" ]
    [ "${ENTER_ROWS}" = "30" ]
    [ "${ENTER_COLS}" = "100" ]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=shell
ENTER_TARGET=00-bedrock
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"ENTER_TARGET is only valid"* ]]

    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=shell
ENTER_TERM=xterm;id
EOF
    run _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid ENTER_* terminal parameters"* ]]
}

@test "_run_clean with CLEAN_CHROOTS removes only selected chroots and refuses symlinks" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    local chroots_dir="${MATRIXOS_DIR}/out/seeder/chroots"
    mkdir -p "${chroots_dir}/bedrock-20261221" "${chroots_dir}/server-20261221" "${chroots_dir}/bedrock-20261221.ostree_rootfs" "${MATRIXOS_DIR}/out/seeder/binpkgs"
    touch "${chroots_dir}/bedrock-20261221/marker" "${chroots_dir}/server-20261221/keep" "${chroots_dir}/bedrock-20261221.ostree_rootfs/stage" "${MATRIXOS_DIR}/out/seeder/binpkgs/pkg.tbz2"

    CLEAN_TARGETS="chroots"
    CLEAN_CHROOTS="bedrock-20261221,missing-20261221"
    run _run_clean
    [ "${status}" -eq 0 ]
    [ ! -e "${chroots_dir}/bedrock-20261221" ]
    [ -f "${chroots_dir}/server-20261221/keep" ]
    [ -f "${chroots_dir}/bedrock-20261221.ostree_rootfs/stage" ]
    [ -f "${MATRIXOS_DIR}/out/seeder/binpkgs/pkg.tbz2" ]
    [[ "${output}" == *"not found"* ]]

    local outside="${TMPDIR_TEST}/outside"
    mkdir -p "${outside}"
    touch "${outside}/secret"
    ln -s "${outside}" "${chroots_dir}/evil-symlink"
    CLEAN_CHROOTS="server-20261221,evil-symlink"
    run _run_clean
    [ "${status}" -ne 0 ]
    [ -f "${chroots_dir}/server-20261221/keep" ]
    [ -f "${outside}/secret" ]
}

@test "_parse_run_env validates CLEAN_IMAGES, _emit_stage0_images_list filters, and _run_clean removes only selected files" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=clean
CLEAN_TARGETS=images,logs
CLEAN_IMAGES=keep-20261221.img.xz,drop-20261221.img.xz
EOF
    CLEAN_TARGETS=""
    CLEAN_CHROOTS=""
    CLEAN_IMAGES=""
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${CLEAN_IMAGES}" = "keep-20261221.img.xz,drop-20261221.img.xz" ]

    for bad_env in \
        $'ACTION=clean\nCLEAN_TARGETS=logs\nCLEAN_IMAGES=a.img.xz' \
        $'ACTION=build\nCLEAN_IMAGES=a.img.xz' \
        $'ACTION=clean\nCLEAN_TARGETS=images\nCLEAN_IMAGES=a.img.xz,' \
        $'ACTION=clean\nCLEAN_TARGETS=images\nCLEAN_IMAGES=../evil.img' \
        $'ACTION=clean\nCLEAN_TARGETS=images\nCLEAN_IMAGES=bad;id'; do
        printf '%s\n' "${bad_env}" > "${TMPDIR_TEST}/run.env"
        CLEAN_TARGETS=""
        CLEAN_CHROOTS=""
        CLEAN_IMAGES=""
        run _parse_run_env "${TMPDIR_TEST}/run.env"
        [ "${status}" -ne 0 ]
    done

    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    local img_dir="${MATRIXOS_DIR}/out/images"
    local outside="${TMPDIR_TEST}/outside-img"
    mkdir -p "${img_dir}/subdir" "${outside}"
    printf 'hello' > "${img_dir}/keep-20261221.img.xz"
    printf 'bye!!' > "${img_dir}/drop-20261221.img.xz"
    printf 'sneak' > "${img_dir}/"$'junk\nkeep-20261221.img.xz'
    printf 'ext' > "${outside}/ext.img"
    ln -s "${outside}/ext.img" "${img_dir}/evil-link.img"

    run _emit_stage0_images_list
    [ "${status}" -eq 0 ]
    [ "${output}" = "__MATRIXOS_STAGE0_IMAGES=drop-20261221.img.xz:5,keep-20261221.img.xz:5" ]

    # Preflight rejects symlink without removing earlier valid entry.
    CLEAN_TARGETS="images"
    CLEAN_CHROOTS=""
    CLEAN_IMAGES="keep-20261221.img.xz,evil-link.img"
    run _run_clean
    [ "${status}" -ne 0 ]
    [ -f "${img_dir}/keep-20261221.img.xz" ]
    [ -f "${outside}/ext.img" ]

    # Preflight rejects directory without removing earlier valid entry.
    CLEAN_IMAGES="keep-20261221.img.xz,subdir"
    run _run_clean
    [ "${status}" -ne 0 ]
    [ -f "${img_dir}/keep-20261221.img.xz" ]
    [ -d "${img_dir}/subdir" ]

    # Valid selection deletes only chosen file and skips missing entry.
    CLEAN_IMAGES="drop-20261221.img.xz,missing.img"
    run _run_clean
    [ "${status}" -eq 0 ]
    [ ! -e "${img_dir}/drop-20261221.img.xz" ]
    [ -f "${img_dir}/keep-20261221.img.xz" ]
    [ -d "${img_dir}/subdir" ]
    [[ "${output}" == *"not found"* ]]
}

@test "_assert_safe_workspace_dir rejects active submounts without prefix collisions" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    MATRIXOS_DIR="${WORKSPACE}/matrixos"
    local chroots_dir="${MATRIXOS_DIR}/out/seeder/chroots"
    mkdir -p "${chroots_dir}/bedrock-1" "${chroots_dir}/bedrock-10" "${TMPDIR_TEST}/bin"

    cat > "${TMPDIR_TEST}/bin/findmnt" <<EOF
#!/bin/bash
list_mode=false
for arg in "\$@"; do
    case "\${arg}" in
        -l|--list) list_mode=true ;;
    esac
done
if [[ "\${list_mode}" == "true" ]]; then
    printf '%s\n' "${chroots_dir}/bedrock-10/proc"
else
    printf '└─%s\n' "${chroots_dir}/bedrock-10/proc"
fi
EOF
    chmod 0755 "${TMPDIR_TEST}/bin/findmnt"
    local orig_path="${PATH}"
    PATH="${TMPDIR_TEST}/bin:${orig_path}"

    # bedrock-1 must NOT collide with bedrock-10/proc.
    run _assert_safe_workspace_dir "${chroots_dir}/bedrock-1"
    [ "${status}" -eq 0 ]

    # bedrock-10 MUST be rejected because bedrock-10/proc is mounted.
    run _assert_safe_workspace_dir "${chroots_dir}/bedrock-10"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"active submounts"* ]]

    PATH="${orig_path}"
}


@test "_emit_workspace_space emits total and free bytes when mounted" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    mkdir -p "${WORKSPACE}"
    local stub_bin="${TMPDIR_TEST}/bin"
    mkdir -p "${stub_bin}"
    local orig_path="${PATH}"
    PATH="${stub_bin}:${PATH}"

    cat > "${stub_bin}/mountpoint" <<'EOF'
#!/bin/bash
exit 0
EOF
    cat > "${stub_bin}/df" <<'EOF'
#!/bin/bash
printf '      1B-blocks          Avail\n322122547200 280000000000\n'
EOF
    chmod +x "${stub_bin}/mountpoint" "${stub_bin}/df"

    run _emit_workspace_space
    [ "${status}" -eq 0 ]
    [ "${output}" = "__MATRIXOS_WORKSPACE_SPACE=322122547200:280000000000" ]

    # Malformed df output produces nothing.
    cat > "${stub_bin}/df" <<'EOF'
#!/bin/bash
printf 'bad output\n'
EOF
    run _emit_workspace_space
    [ "${status}" -eq 0 ]
    [ "${output}" = "" ]

    # avail > total is rejected.
    cat > "${stub_bin}/df" <<'EOF'
#!/bin/bash
printf '      1B-blocks          Avail\n100 200\n'
EOF
    run _emit_workspace_space
    [ "${status}" -eq 0 ]
    [ "${output}" = "" ]

    # Unmounted workspace produces nothing.
    cat > "${stub_bin}/mountpoint" <<'EOF'
#!/bin/bash
exit 1
EOF
    cat > "${stub_bin}/df" <<'EOF'
#!/bin/bash
printf '      1B-blocks          Avail\n322122547200 280000000000\n'
EOF
    run _emit_workspace_space
    [ "${status}" -eq 0 ]
    [ "${output}" = "" ]

    PATH="${orig_path}"
}

@test "_mount_workspace triggers btrfs filesystem resize max" {
    grep -q 'btrfs filesystem resize max "${WORKSPACE}"' "${BATS_TEST_DIRNAME}/stage0-init.sh"
    grep -q '_resize_workspace_fs false' "${BATS_TEST_DIRNAME}/stage0-init.sh"
}

@test "_parse_run_env accepts grow-workspace action" {
    ENTER_TARGET=""
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=grow-workspace
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ACTION}" = "grow-workspace" ]
}

@test "_resize_workspace_fs strict and non-strict behavior" {
    WORKSPACE="${TMPDIR_TEST}/ws"
    mkdir -p "${WORKSPACE}"
    local stub_bin="${TMPDIR_TEST}/bin"
    mkdir -p "${stub_bin}"
    local orig_path="${PATH}"
    PATH="${stub_bin}:${PATH}"

    # Strict mode logs output on success.
    cat > "${stub_bin}/btrfs" <<'EOF'
#!/bin/bash
echo "Resize device id 1 (/dev/vda) from 20.00GiB to max"
EOF
    chmod +x "${stub_bin}/btrfs"
    run _resize_workspace_fs true
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Resize device id 1"* ]]

    # Strict mode fails when btrfs fails.
    cat > "${stub_bin}/btrfs" <<'EOF'
#!/bin/bash
echo "ERROR: resize failed" >&2
exit 1
EOF
    run _resize_workspace_fs true
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"btrfs filesystem resize max failed"* ]]

    # Non-strict mode warns and exits 0 when btrfs fails.
    run _resize_workspace_fs false
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"WARN: btrfs resize max failed"* ]]

    # Strict mode fails when btrfs binary is absent.
    rm -f -- "${stub_bin}/btrfs"
    PATH="${stub_bin}"
    run _resize_workspace_fs true
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"btrfs tool not available"* ]]

    # Non-strict mode returns 0 silently when btrfs binary is absent.
    run _resize_workspace_fs false
    [ "${status}" -eq 0 ]

    PATH="${orig_path}"
}

@test "_mount_workspace refuses to format /dev/vda during grow-workspace" {
    grep -q 'refusing to format during grow-workspace' "${BATS_TEST_DIRNAME}/stage0-init.sh"
}

@test "_exec_stage1_build omits positional all and calls vector directly for stage subcommands" {
    MATRIXOS_DIR="${TMPDIR_TEST}/matrixos"
    mkdir -p "${MATRIXOS_DIR}/dev" "${MATRIXOS_DIR}/vector"
    local log="${TMPDIR_TEST}/exec.log"

    cat > "${MATRIXOS_DIR}/dev/build.sh" <<EOF
#!/bin/bash
printf 'build.sh:%s\n' "\$*" >> "${log}"
EOF
    cat > "${MATRIXOS_DIR}/vector/vector" <<EOF
#!/bin/bash
printf 'vector:%s\n' "\$*" >> "${log}"
EOF
    chmod +x "${MATRIXOS_DIR}/dev/build.sh" "${MATRIXOS_DIR}/vector/vector"

    (
        cd "${MATRIXOS_DIR}"
        SUBCMD="all"
        CLI_ARGS=("--only-seeders=00-bedrock" "--verbose")
        _exec_stage1_build
        SUBCMD="all"
        CLI_ARGS=()
        _exec_stage1_build
        SUBCMD="seeds"
        CLI_ARGS=("--only-seeders=00-bedrock")
        _exec_stage1_build
        SUBCMD="releases"
        CLI_ARGS=("--only-seeders=00-bedrock")
        _exec_stage1_build
        SUBCMD="images"
        CLI_ARGS=("--local-ostree")
        _exec_stage1_build
    ) > "${TMPDIR_TEST}/exec.stdout"
    [ "$(sed -n '1p' "${log}")" = "build.sh:--only-seeders=00-bedrock --verbose" ]
    [ "$(sed -n '2p' "${log}")" = "build.sh:" ]
    [ "$(sed -n '2p' "${TMPDIR_TEST}/exec.stdout")" = "[stage0] Starting Stage 1: ./dev/build.sh" ]
    [ "$(sed -n '3p' "${log}")" = "vector:build seeds --only-seeders=00-bedrock" ]
    [ "$(sed -n '4p' "${log}")" = "vector:build releases --only-seeders=00-bedrock" ]
    [ "$(sed -n '5p' "${log}")" = "vector:build images --local-ostree" ]
}

@test "_parse_run_env validates ONLY_VARIANTS and SKIP_VARIANTS and filters CLI args" {
    cat > "${TMPDIR_TEST}/run.env" <<'EOF'
ACTION=build
SUBCMD=all
ONLY_VARIANTS=gnome-htpc,server-nas
SKIP_VARIANTS=kde-lite
EOF
    _parse_run_env "${TMPDIR_TEST}/run.env"
    [ "${ONLY_VARIANTS}" = "gnome-htpc,server-nas" ]
    [ "${SKIP_VARIANTS}" = "kde-lite" ]
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--only-variants=gnome-htpc,server-nas"* ]]
    [[ "${CLI_ARGS[*]}" == *"--skip-variants=kde-lite"* ]]

    SUBCMD=releases
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--only-variants=gnome-htpc,server-nas"* ]]
    [[ "${CLI_ARGS[*]}" == *"--skip-variants=kde-lite"* ]]

    SUBCMD=seeds
    _build_cli_args
    [[ "${CLI_ARGS[*]}" != *"variants"* ]]

    SUBCMD=images
    _build_cli_args
    [[ "${CLI_ARGS[*]}" != *"variants"* ]]

    cat > "${TMPDIR_TEST}/bad-var.env" <<'EOF'
ACTION=build
SUBCMD=all
ONLY_VARIANTS=gnome-htpc;id
EOF
    run _parse_run_env "${TMPDIR_TEST}/bad-var.env"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"invalid ONLY_VARIANTS"* ]]
}

@test "_setup_custom_profile copies profile files and skips symlinks" {
    local src="${TMPDIR_TEST}/src"
    local overlay="${TMPDIR_TEST}/overlay"
    local merged="${TMPDIR_TEST}/merged"
    mkdir -p "${src}/usr" "${src}/opt" "${overlay}"
    ln -s /tmp "${src}/etc"
    echo "[Profile]" > "${overlay}/profile.conf"
    ln -s /etc/passwd "${overlay}/flatpaks.txt"

    _setup_custom_profile "${src}" "${overlay}" "${merged}"
    [ -f "${merged}/profile.conf" ]
    [ ! -e "${merged}/flatpaks.txt" ]
    [ -d "${merged}/usr" ]
    [ -d "${merged}/opt" ]
    [ ! -e "${merged}/etc" ]
}

@test "_parse_run_env validates IMAGES_LOCAL_OSTREE, INCLUDE_FULL_BRANCHES, and ONLY_RELEASES" {
    cat > "${TMPDIR_TEST}/images-remote.env" <<'EOF'
ACTION=build
SUBCMD=images
IMAGES_LOCAL_OSTREE=false
INCLUDE_FULL_BRANCHES=true
ONLY_RELEASES=gnome,gnome-htpc,origin:matrixos/amd64/dev/kde
EOF
    _parse_run_env "${TMPDIR_TEST}/images-remote.env"
    [ "${IMAGES_LOCAL_OSTREE}" = "false" ]
    [ "${INCLUDE_FULL_BRANCHES}" = "true" ]
    [ "${ONLY_RELEASES}" = "gnome,gnome-htpc,origin:matrixos/amd64/dev/kde" ]
    _build_cli_args
    [[ "${CLI_ARGS[*]}" != *"--local-ostree"* ]]
    [[ "${CLI_ARGS[*]}" == *"--include-full-branches"* ]]
    [[ "${CLI_ARGS[*]}" == *"--only-releases=gnome,gnome-htpc,origin:matrixos/amd64/dev/kde"* ]]

    IMAGES_LOCAL_OSTREE=true
    INCLUDE_FULL_BRANCHES=false
    ONLY_RELEASES=""
    _build_cli_args
    [[ "${CLI_ARGS[*]}" == *"--local-ostree"* ]]
    [[ "${CLI_ARGS[*]}" != *"--include-full-branches"* ]]
    [[ "${CLI_ARGS[*]}" != *"--only-releases"* ]]

    local bad=""
    for bad in "gnome," "-gnome" "gnome,-kde" "gnome..kde" "gnome;id" "gnome kde"; do
        cat > "${TMPDIR_TEST}/bad-rel.env" <<EOF
ACTION=build
SUBCMD=images
ONLY_RELEASES=${bad}
EOF
        ONLY_RELEASES=""
        run _parse_run_env "${TMPDIR_TEST}/bad-rel.env"
        [ "${status}" -ne 0 ]
        [[ "${output}" == *"invalid ONLY_RELEASES"* ]]
    done
}

@test "_exec_cancellable_stage1 sends SIGTERM and lets trap run on stop-requested" {
    STOP_REQUESTED_FILE="${TMPDIR_TEST}/stop-requested"
    local ready="${TMPDIR_TEST}/ready"
    local cleaned="${TMPDIR_TEST}/cleaned"
    local child="${TMPDIR_TEST}/child.sh"
    cat > "${child}" <<EOF
#!/bin/bash
trap 'touch "${cleaned}"; exit 0' TERM
touch "${ready}"
while true; do
    sleep 0.1
done
EOF
    chmod +x "${child}"

    (
        for _ in $(seq 1 50); do
            if [[ -f "${ready}" ]]; then
                touch "${STOP_REQUESTED_FILE}"
                exit 0
            fi
            sleep 0.05
        done
    ) &
    local trigger_pid="${!}"

    run _exec_cancellable_stage1 "${child}"
    wait "${trigger_pid}" || true
    [ "${status}" -eq 130 ]
    [ -f "${cleaned}" ]
}
