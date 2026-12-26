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
