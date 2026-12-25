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
