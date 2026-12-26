#!/usr/bin/env bats

setup() {
    SCRIPT_DIR="$(cd "${BATS_TEST_DIRNAME}" && pwd)"
}

@test "build.sh --help prints usage" {
    run "${SCRIPT_DIR}/build.sh" --help
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Usage:"* ]]
}

@test "build.sh rejects unknown flag" {
    run "${SCRIPT_DIR}/build.sh" --bogus
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unknown argument"* ]]
}

@test "build.sh rejects missing --output-dir value" {
    run "${SCRIPT_DIR}/build.sh" --output-dir
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"requires a path"* ]]
}

@test "build.sh rejects comma in --output-dir" {
    run "${SCRIPT_DIR}/build.sh" --output-dir /tmp/a,b
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"commas"* ]]
}

@test "AppRun exports MATRIXOS_APPIMAGE_ASSETS and execs gui binary" {
    local appdir
    appdir="$(mktemp -d)"
    mkdir -p "${appdir}/usr/bin"
    cp "${SCRIPT_DIR}/packaging/AppRun" "${appdir}/AppRun"
    chmod +x "${appdir}/AppRun"
    cat > "${appdir}/usr/bin/matrixos-builder-gui" <<'EOF'
#!/bin/bash
echo "ASSETS=${MATRIXOS_APPIMAGE_ASSETS}"
echo "ARGS=${*}"
EOF
    chmod +x "${appdir}/usr/bin/matrixos-builder-gui"

    run env -u APPDIR -u MATRIXOS_APPIMAGE_ASSETS "${appdir}/AppRun" --headless --action=check
    rm -rf "${appdir}"
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"usr/share/matrixos-builder"* ]]
    [[ "${output}" == *"--headless --action=check"* ]]
}

_trim_ws() {
    local s="${1}"
    s="${s%$'\r'}"
    s="${s#"${s%%[![:space:]]*}"}"
    s="${s%"${s##*[![:space:]]}"}"
    printf '%s' "${s}"
}

_norm_ignore() {
    local p="${1}"
    p="${p#/}"
    p="${p%/}"
    printf '%s' "${p}"
}

_segment_matches() {
    local w_seg="${1}"
    local p_seg="${2}"
    if [[ "${w_seg}" == "${p_seg}" ]]; then
        return 0
    fi
    # Neither segment contains '/', so single-segment glob matching cannot cross '/'.
    # shellcheck disable=SC2053
    if [[ "${w_seg}" == ${p_seg} ]]; then
        return 0
    fi
    return 1
}

_dockerignore_covers() {
    local want="${1}"
    shift
    local -a w_segs=()
    local -a p_segs=()
    local IFS=/
    read -r -a w_segs <<< "${want}"
    local pat=""
    local i=0
    local matched=0
    for pat in "${@}"; do
        p_segs=()
        read -r -a p_segs <<< "${pat}"
        if [[ "${#p_segs[@]}" -gt "${#w_segs[@]}" ]]; then
            continue
        fi
        matched=1
        for ((i = 0; i < ${#p_segs[@]}; i++)); do
            if ! _segment_matches "${w_segs[i]}" "${p_segs[i]}"; then
                matched=0
                break
            fi
        done
        if [[ "${matched}" -eq 1 ]]; then
            return 0
        fi
    done
    return 1
}

@test "_dockerignore_covers matches segments without cross-slash globs" {
    _dockerignore_covers "conf/*.conf.d/*.conf" "conf/*.conf.d"
    _dockerignore_covers "build/seeders/00-bedrock/portage/savedconfig" "build/seeders/*/portage/savedconfig"
    run _dockerignore_covers "conf/matrixos.conf.d/99-local.conf" "conf/*.conf"
    [ "${status}" -ne 0 ]
}

@test "Dockerfile.dockerignore covers all tracked .gitignore files" {
    local repo_root=""
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"

    local -a docker_pats=()
    local -a negations=()
    local line=""
    local norm=""
    while IFS= read -r line || [[ -n "${line}" ]]; do
        line="$(_trim_ws "${line}")"
        if [[ -z "${line}" ]] || [[ "${line}" == \#* ]]; then
            continue
        fi
        if [[ "${line}" == \!* ]]; then
            negations+=("${line}")
            continue
        fi
        norm="$(_norm_ignore "${line}")"
        if [[ -n "${norm}" ]]; then
            docker_pats+=("${norm}")
        fi
    done < "${SCRIPT_DIR}/Dockerfile.dockerignore"

    if [[ "${#negations[@]}" -gt 0 ]]; then
        echo "Dockerfile.dockerignore must not use negation rules: ${negations[*]}" >&2
        return 1
    fi

    local -a missing=()
    local req=""
    for req in ".git" "private"; do
        if ! _dockerignore_covers "${req}" "${docker_pats[@]}"; then
            missing+=("${req} (required)")
        fi
    done

    local file=""
    local dir=""
    local prefix=""
    while IFS= read -r file; do
        if [[ -z "${file}" ]]; then
            continue
        fi
        dir="$(dirname "${file}")"
        prefix=""
        if [[ "${dir}" != "." ]]; then
            prefix="${dir}/"
        fi
        while IFS= read -r line || [[ -n "${line}" ]]; do
            line="$(_trim_ws "${line}")"
            if [[ -z "${line}" ]] || [[ "${line}" == \#* ]] || [[ "${line}" == \!* ]]; then
                continue
            fi
            norm="$(_norm_ignore "${line}")"
            if [[ -z "${norm}" ]]; then
                continue
            fi
            if ! _dockerignore_covers "${prefix}${norm}" "${docker_pats[@]}"; then
                missing+=("${prefix}${norm}")
            fi
        done < "${repo_root}/${file}"
    done < <(git -C "${repo_root}" ls-files -- '.gitignore' '*/.gitignore')

    if [[ "${#missing[@]}" -gt 0 ]]; then
        echo "Uncovered .gitignore entries in Dockerfile.dockerignore: ${missing[*]}" >&2
        return 1
    fi
}

_make_fake_appimage() {
    local dir="${1}"
    local repo_root="${2}"
    local mode="${3:-ok}" # ok | leak | fail | sleep
    local app="${dir}/fake.AppImage"
    cat > "${app}" <<EOF
#!/bin/bash
set -eu
if [[ "\${1:-}" != "--appimage-extract" ]] || [[ "\${2:-}" != "usr/share/matrixos-builder/repo" ]]; then
    echo "unexpected extract args: \$*" >&2
    exit 1
fi
case "\${PWD}" in
    "${repo_root}/out/t/"*/extract) ;;
    *)
        echo "unexpected extract PWD: \${PWD}" >&2
        exit 1
        ;;
esac
case "\${TMPDIR:-}" in
    "${repo_root}/out/t/"*/tmp) ;;
    *)
        echo "unexpected TMPDIR: \${TMPDIR:-}" >&2
        exit 1
        ;;
esac
printf '%s\n' "\${TMPDIR%/tmp}" > "${dir}/run-dir.txt"
if [[ "${mode}" == "fail" ]]; then
    echo "simulated extract failure" >&2
    exit 1
fi
if [[ "${mode}" == "sleep" ]]; then
    touch "${dir}/ready"
    exec sleep 30
fi
repo="squashfs-root/usr/share/matrixos-builder/repo"
mkdir -p -- "\${repo}/conf" "\${repo}/build/seeders"
touch -- "\${repo}/.matrixos" "\${repo}/conf/matrixos.conf"
if [[ "${mode}" == "leak" ]]; then
    mkdir -p -- "\${repo}/private"
fi
EOF
    chmod 0755 "${app}"
    (
        cd "${dir}"
        sha256sum fake.AppImage > fake.AppImage.sha256
    )
    printf '%s' "${app}"
}

_run_verify_appimage_case() {
    local mode="${1}"
    local repo_root=""
    local work_dir="${BATS_TEST_TMPDIR}/work"
    local sentinel_tmp="${BATS_TEST_TMPDIR}/sentinel"
    local fake_app=""
    mkdir -p -- "${work_dir}" "${sentinel_tmp}"
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    fake_app="$(_make_fake_appimage "${work_dir}" "${repo_root}" "${mode}")"

    run env TMPDIR="${sentinel_tmp}" "${SCRIPT_DIR}/test.sh" --skip-unit --verify-appimage --appimage="${fake_app}"
    RECORDED_RUN_DIR=""
    if [[ -f "${work_dir}/run-dir.txt" ]]; then
        RECORDED_RUN_DIR="$(cat "${work_dir}/run-dir.txt")"
    fi
    SENTINEL_CONTENTS="$(find "${sentinel_tmp}" -mindepth 1 2>/dev/null || true)"
}

@test "test.sh --verify-appimage uses disk-backed out/t and cleans up on exit" {
    _run_verify_appimage_case "ok"
    [ "${status}" -eq 0 ]
    [ -n "${RECORDED_RUN_DIR}" ]
    [ ! -e "${RECORDED_RUN_DIR}" ]
    [ -z "${SENTINEL_CONTENTS}" ]
}

@test "test.sh --verify-appimage cleans up out/t on verification failure" {
    _run_verify_appimage_case "leak"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"forbidden path leaked"* ]]
    [ -n "${RECORDED_RUN_DIR}" ]
    [ ! -e "${RECORDED_RUN_DIR}" ]
    [ -z "${SENTINEL_CONTENTS}" ]
}

@test "test.sh --verify-appimage cleans up out/t on extract failure" {
    _run_verify_appimage_case "fail"
    [ "${status}" -ne 0 ]
    [ -n "${RECORDED_RUN_DIR}" ]
    [ ! -e "${RECORDED_RUN_DIR}" ]
    [ -z "${SENTINEL_CONTENTS}" ]
}

@test "test.sh --verify-appimage cleans up out/t on SIGTERM" {
    local repo_root=""
    local work_dir="${BATS_TEST_TMPDIR}/work"
    local sentinel_tmp="${BATS_TEST_TMPDIR}/sentinel"
    local fake_app=""
    mkdir -p -- "${work_dir}" "${sentinel_tmp}"
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    fake_app="$(_make_fake_appimage "${work_dir}" "${repo_root}" "sleep")"

    setsid env TMPDIR="${sentinel_tmp}" "${SCRIPT_DIR}/test.sh" --skip-unit --verify-appimage --appimage="${fake_app}" >/dev/null 2>&1 &
    local pid=$!
    local waited=0
    while [[ ! -f "${work_dir}/ready" ]] && [[ "${waited}" -lt 50 ]]; do
        sleep 0.1
        waited=$((waited + 1))
    done
    [ -f "${work_dir}/ready" ]
    kill -TERM -- "-${pid}"
    local rc=0
    wait "${pid}" || rc=$?
    local recorded=""
    recorded="$(cat "${work_dir}/run-dir.txt")"
    local sentinel_contents=""
    sentinel_contents="$(find "${sentinel_tmp}" -mindepth 1 2>/dev/null || true)"

    [ "${rc}" -eq 143 ]
    [ -n "${recorded}" ]
    [ ! -e "${recorded}" ]
    [ -z "${sentinel_contents}" ]
}

_assert_shot_cleaned() {
    local runtime_dir="${1}"
    local repo_root="${2}"
    local shot_root=""
    [[ "${runtime_dir}" == "${repo_root}/out/t/shot."*"/tmp/ui."*"/run" ]]
    shot_root="${runtime_dir%/tmp/*}"
    [ ! -e "${shot_root}" ]
}

_make_fake_screenshot_env() {
    local work_dir="${1}"
    local mode="${2:-ok}"
    local bin_dir="${work_dir}/bin"
    local app="${work_dir}/fake.AppImage"
    mkdir -p -- "${bin_dir}"

    cat > "${app}" <<EOF
#!/bin/bash
set -eu
if [[ "\${1:-}" != "--appimage-extract" ]]; then
    exit 2
fi
mkdir -p -- squashfs-root
cat > squashfs-root/AppRun <<'INNER'
#!/bin/bash
printf '%s\n' "\${GTK_THEME:-}" >> "${work_dir}/themes.log"
printf '%s\n' "\${XDG_RUNTIME_DIR:-}" >> "${work_dir}/runtime-dirs.log"
if [[ "${mode}" == "sleep" ]]; then
    touch -- "${work_dir}/ready"
fi
sleep 10
INNER
chmod 0755 squashfs-root/AppRun
EOF
    chmod 0755 "${app}"

    cat > "${bin_dir}/xvfb-run" <<'EOF'
#!/bin/bash
set -eu
while [[ "${#}" -gt 0 ]]; do
    case "${1}" in
        -a) shift ;;
        -s) shift 2 ;;
        *) break ;;
    esac
done
exec "${@}"
EOF
    cat > "${bin_dir}/dbus-run-session" <<'EOF'
#!/bin/bash
set -eu
if [[ "${1:-}" == "--" ]]; then
    shift
fi
exec "${@}"
EOF
    cat > "${bin_dir}/xdotool" <<'EOF'
#!/bin/bash
set -eu
if [[ "${1:-}" == "search" ]]; then
    echo "12345"
fi
exit 0
EOF
    cat > "${bin_dir}/scrot" <<EOF
#!/bin/bash
set -eu
if [[ "${mode}" == "fail" ]]; then
    echo "simulated scrot failure" >&2
    exit 1
fi
out_path=""
while [[ "\${#}" -gt 0 ]]; do
    case "\${1}" in
        -o|--) shift ;;
        *) out_path="\${1}"; shift ;;
    esac
done
printf 'fake-png-data' > "\${out_path}"
EOF
    chmod 0755 "${bin_dir}/xvfb-run" "${bin_dir}/dbus-run-session" "${bin_dir}/xdotool" "${bin_dir}/scrot"
}

@test "screenshots.sh --help prints usage and all 5 shot names" {
    run "${SCRIPT_DIR}/screenshots.sh" --help
    [ "${status}" -eq 0 ]
    [[ "${output}" == *"Usage:"* ]]
    [[ "${output}" == *"build-dark,build-light,boot-test,flash-usb,cleanup"* ]]
}

@test "screenshots.sh rejects unknown flag" {
    run "${SCRIPT_DIR}/screenshots.sh" --bogus
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unknown argument"* ]]
}

@test "screenshots.sh rejects missing or empty option values" {
    run "${SCRIPT_DIR}/screenshots.sh" --appimage
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty path"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --appimage=
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty path"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --output-dir
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty path"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --output-dir=
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty path"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty comma-separated"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only=
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"non-empty comma-separated"* ]]
}

@test "screenshots.sh rejects invalid or empty --only shot names" {
    run "${SCRIPT_DIR}/screenshots.sh" --only=build-dark,bogus
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"unknown shot 'bogus'"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only=build-dark,
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"empty or multiline shot name"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only=,build-dark
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"empty or multiline shot name"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only=build-dark,,cleanup
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"empty or multiline shot name"* ]]

    run "${SCRIPT_DIR}/screenshots.sh" --only=$'build-dark\nbogus'
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"empty or multiline shot name"* ]]
}

@test "screenshots.sh rejects missing AppImage" {
    run "${SCRIPT_DIR}/screenshots.sh" --appimage="${BATS_TEST_TMPDIR}/does-not-exist.AppImage"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"AppImage not found or not executable"* ]]
}

@test "screenshots.sh --only=build-dark runs only dark pass and cleans up out/t" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-dark"
    local out_dir="${work_dir}/out"
    local sentinel_tmp="${work_dir}/sentinel"
    local repo_root=""
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    mkdir -p -- "${out_dir}" "${sentinel_tmp}"
    touch -- "${out_dir}/keep-me.png"
    _make_fake_screenshot_env "${work_dir}" "ok"

    run env PATH="${work_dir}/bin:${PATH}" TMPDIR="${sentinel_tmp}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark
    [ "${status}" -eq 0 ]
    [ -s "${out_dir}/build-dark.png" ]
    [ ! -e "${out_dir}/build-light.png" ]
    [ -e "${out_dir}/keep-me.png" ]

    [ "$(cat "${work_dir}/themes.log")" = "Adwaita:dark" ]
    _assert_shot_cleaned "$(cat "${work_dir}/runtime-dirs.log")" "${repo_root}"
    [ -z "$(find "${sentinel_tmp}" -mindepth 1 2>/dev/null || true)" ]
}

@test "screenshots.sh --only=build-light runs only light pass and cleans up out/t" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-light"
    local out_dir="${work_dir}/out"
    local sentinel_tmp="${work_dir}/sentinel"
    local repo_root=""
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    mkdir -p -- "${out_dir}" "${sentinel_tmp}"
    _make_fake_screenshot_env "${work_dir}" "ok"

    run env PATH="${work_dir}/bin:${PATH}" TMPDIR="${sentinel_tmp}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-light
    [ "${status}" -eq 0 ]
    [ -s "${out_dir}/build-light.png" ]
    [ ! -e "${out_dir}/build-dark.png" ]

    [ "$(cat "${work_dir}/themes.log")" = "Adwaita:light" ]
    _assert_shot_cleaned "$(cat "${work_dir}/runtime-dirs.log")" "${repo_root}"
    [ -z "$(find "${sentinel_tmp}" -mindepth 1 2>/dev/null || true)" ]
}

@test "screenshots.sh captures all 5 shots by default and deduplicates --only" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-all"
    local out_dir="${work_dir}/out"
    mkdir -p -- "${out_dir}"
    _make_fake_screenshot_env "${work_dir}" "ok"

    run env PATH="${work_dir}/bin:${PATH}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}"
    [ "${status}" -eq 0 ]
    for shot in build-dark build-light boot-test flash-usb cleanup; do
        [ -s "${out_dir}/${shot}.png" ]
    done
    local themes=""
    themes="$(tr '\n' ',' < "${work_dir}/themes.log")"
    [ "${themes}" = "Adwaita:dark,Adwaita:light," ]

    rm -f -- "${work_dir}/themes.log" "${work_dir}/runtime-dirs.log" "${out_dir}"/*.png
    run env PATH="${work_dir}/bin:${PATH}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark,build-dark,cleanup
    [ "${status}" -eq 0 ]
    [ -s "${out_dir}/build-dark.png" ]
    [ -s "${out_dir}/cleanup.png" ]
    [ ! -e "${out_dir}/boot-test.png" ]
    [ "$(cat "${work_dir}/themes.log")" = "Adwaita:dark" ]
}

@test "screenshots.sh cleans up out/t and writes no output on capture failure" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-fail"
    local out_dir="${work_dir}/out"
    local repo_root=""
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    mkdir -p -- "${out_dir}"
    _make_fake_screenshot_env "${work_dir}" "fail"

    run env PATH="${work_dir}/bin:${PATH}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"simulated scrot failure"* ]]
    [ ! -e "${out_dir}/build-dark.png" ]
    _assert_shot_cleaned "$(cat "${work_dir}/runtime-dirs.log")" "${repo_root}"
}

@test "screenshots.sh cleans up out/t on SIGTERM" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-term"
    local out_dir="${work_dir}/out"
    local repo_root=""
    repo_root="$(cd "${SCRIPT_DIR}/../.." && pwd)"
    mkdir -p -- "${out_dir}"
    _make_fake_screenshot_env "${work_dir}" "sleep"

    setsid env PATH="${work_dir}/bin:${PATH}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark >/dev/null 2>&1 &
    local pid=$!
    local waited=0
    while [[ ! -f "${work_dir}/ready" ]] && [[ "${waited}" -lt 50 ]]; do
        sleep 0.1
        waited=$((waited + 1))
    done
    [ -f "${work_dir}/ready" ]
    kill -TERM -- "-${pid}"
    local rc=0
    wait "${pid}" || rc=$?

    [ "${rc}" -eq 143 ]
    _assert_shot_cleaned "$(cat "${work_dir}/runtime-dirs.log")" "${repo_root}"
    [ ! -e "${out_dir}/build-dark.png" ]
}

@test "screenshots.sh errors cleanly when neither native tools nor docker exist" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-notools"
    local bin_dir="${work_dir}/bin"
    local out_dir="${work_dir}/out"
    mkdir -p -- "${bin_dir}" "${out_dir}"
    _make_fake_screenshot_env "${work_dir}" "ok"
    rm -f -- "${bin_dir}/xvfb-run" "${bin_dir}/xdotool" "${bin_dir}/dbus-run-session" "${bin_dir}/scrot"
    # Provide minimal core tools without docker or Xvfb tools.
    local tool=""
    for tool in bash dirname realpath mktemp mkdir cp mv rm rmdir chmod stat cat sleep; do
        ln -sf -- "$(command -v "${tool}")" "${bin_dir}/${tool}"
    done

    run env PATH="${bin_dir}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"xvfb-run+xdotool+dbus-run-session+scrot or a reachable Docker daemon"* ]]
    # Backend check must fail before extracting the AppImage.
    [[ "${output}" != *"Extracting AppImage"* ]]
}

@test "screenshots.sh Docker fallback uses --user, :ro mounts, and --no-cache on --rebuild-ui-image" {
    local work_dir="${BATS_TEST_TMPDIR}/shot-docker"
    local bin_dir="${work_dir}/bin"
    local out_dir="${work_dir}/out"
    local docker_log="${work_dir}/docker.log"
    mkdir -p -- "${bin_dir}" "${out_dir}"
    _make_fake_screenshot_env "${work_dir}" "ok"
    rm -f -- "${bin_dir}/xvfb-run" "${bin_dir}/xdotool" "${bin_dir}/dbus-run-session" "${bin_dir}/scrot"

    # Provide minimal core tools plus a stubbed docker binary so native tools are never found.
    local tool=""
    for tool in bash dirname realpath mktemp mkdir cp mv rm rmdir chmod stat cat id; do
        ln -sf -- "$(command -v "${tool}")" "${bin_dir}/${tool}"
    done

    cat > "${bin_dir}/docker" <<EOF
#!/bin/bash
set -eu
printf '%s\n' "\${*}" >> "${docker_log}"
case "\${1:-}" in
    info) exit 0 ;;
    image)
        if [[ -f "${work_dir}/rev" ]]; then
            cat -- "${work_dir}/rev"
        else
            echo "1"
        fi
        exit 0
        ;;
    build)
        cat >/dev/null
        echo "2" > "${work_dir}/rev"
        exit 0
        ;;
    run)
        host_out=""
        prev=""
        for arg in "\${@}"; do
            if [[ "\${prev}" == "-v" ]] && [[ "\${arg}" == *:/out ]]; then
                host_out="\${arg%:/out}"
            fi
            prev="\${arg}"
        done
        if [[ -z "\${host_out}" ]]; then
            echo "missing :/out mount" >&2
            exit 1
        fi
        printf 'docker-png' > "\${host_out}/build-dark.png"
        exit 0
        ;;
esac
exit 1
EOF
    chmod 0755 "${bin_dir}/docker"

    # Mismatched rev (1 != 2) triggers docker build without --no-cache.
    run env PATH="${bin_dir}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark
    [ "${status}" -eq 0 ]
    [ -s "${out_dir}/build-dark.png" ]
    grep -qF -- "build --label matrixos.ui_helper_rev=2 -t matrixos-appimage-ui-test:trixie -" "${docker_log}"
    ! grep -qF -- "--no-cache" "${docker_log}"
    grep -qF -- "run --rm --init" "${docker_log}"
    grep -qF -- "--user $(id -u):$(id -g)" "${docker_log}"
    grep -qF -- ":/appdir:ro" "${docker_log}"
    grep -qF -- ":/ui_test_lib.sh:ro" "${docker_log}"
    grep -qF -- ":/capture-action.sh:ro" "${docker_log}"

    # --rebuild-ui-image forces rebuild with --no-cache even when rev matches (2).
    : > "${docker_log}"
    run env PATH="${bin_dir}" \
        "${SCRIPT_DIR}/screenshots.sh" \
        --appimage="${work_dir}/fake.AppImage" \
        --output-dir="${out_dir}" \
        --only=build-dark \
        --rebuild-ui-image
    [ "${status}" -eq 0 ]
    grep -qF -- "build --label matrixos.ui_helper_rev=2 -t matrixos-appimage-ui-test:trixie --no-cache -" "${docker_log}"
}
