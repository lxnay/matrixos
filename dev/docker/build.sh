#!/bin/bash
# build.sh - Run dev/build.sh inside the rootless Docker build container.
set -eu

_run_cfg_capture() {
    local err_file="${1}"
    shift
    "${@}" 2>"${err_file}"
}

_is_config_validation_error() {
    local err_file="${1}"
    grep -qE 'invalid Seeder\.(MaxMemoryGiB|MaxCores)' "${err_file}" 2>/dev/null
}

_build_compose_args() {
    local compose_file="${1}"
    local -n _out_compose_args="${2}"
    _out_compose_args=(-f "${compose_file}")
    if [ -n "${MATRIXOS_DOCKER_COMPOSE_EXTRA:-}" ]; then
        if [ ! -f "${MATRIXOS_DOCKER_COMPOSE_EXTRA}" ]; then
            echo "ERROR: MATRIXOS_DOCKER_COMPOSE_EXTRA is not a regular file: ${MATRIXOS_DOCKER_COMPOSE_EXTRA}" >&2
            return 1
        fi
        if [ ! -r "${MATRIXOS_DOCKER_COMPOSE_EXTRA}" ]; then
            echo "ERROR: MATRIXOS_DOCKER_COMPOSE_EXTRA is not readable: ${MATRIXOS_DOCKER_COMPOSE_EXTRA}" >&2
            return 1
        fi
        _out_compose_args+=(-f "${MATRIXOS_DOCKER_COMPOSE_EXTRA}")
    fi
}

_query_matrixos_cfg() {
    local -n _cfg_compose_args="${1}"
    local repo_root="${2}"
    shift 2

    local err_file=""
    err_file="$(mktemp)"
    local out=""
    local rc=0

    if [ -n "${VECTOR_CMD:-}" ]; then
        if out="$(_run_cfg_capture "${err_file}" "${VECTOR_CMD}" cfg get "${@}")"; then
            rm -f "${err_file}"
            printf '%s\n' "${out}"
            return 0
        fi
        if _is_config_validation_error "${err_file}"; then
            cat "${err_file}" >&2
            rm -f "${err_file}"
            return 2
        fi
        if [ -s "${err_file}" ]; then
            cat "${err_file}" >&2
        fi
        rm -f "${err_file}"
        return 1
    fi

    if command -v go >/dev/null 2>&1 && [ -x "${repo_root}/vector/vector" ]; then
        if out="$(_run_cfg_capture "${err_file}" "${repo_root}/vector/vector" cfg get "${@}")"; then
            rm -f "${err_file}"
            printf '%s\n' "${out}"
            return 0
        fi
        if _is_config_validation_error "${err_file}"; then
            cat "${err_file}" >&2
            rm -f "${err_file}"
            return 2
        fi
    fi

    if out="$(_run_cfg_capture "${err_file}" docker compose "${_cfg_compose_args[@]}" run --rm -T --no-deps --pull never matrixos-builder ./vector/vector cfg get "${@}")"; then
        rm -f "${err_file}"
        printf '%s\n' "${out}"
        return 0
    fi
    if _is_config_validation_error "${err_file}"; then
        cat "${err_file}" >&2
        rm -f "${err_file}"
        return 2
    fi
    rc=1
    if [ -s "${err_file}" ]; then
        cat "${err_file}" >&2
    fi
    rm -f "${err_file}"
    return "${rc}"
}

_validate_canonical_limit() {
    local key="${1}"
    local val="${2}"
    if [ -z "${val}" ]; then
        return 0
    fi
    if ! [[ "${val}" =~ ^(0|[1-9][0-9]*)$ ]]; then
        echo "ERROR: unexpected non-integer ${key}='${val}' from vector cfg get." >&2
        return 1
    fi
}

_resolve_docker_resource_limits() {
    local compose_args_ref="${1}"
    local repo_root="${2}"
    local need_mem=true
    local need_cpus=true
    local keys=()

    if [ -n "${MATRIXOS_DOCKER_MEMORY+x}" ]; then
        need_mem=false
    else
        keys+=("Seeder.MaxMemoryGiB")
    fi
    if [ -n "${MATRIXOS_DOCKER_CPUS+x}" ]; then
        need_cpus=false
    else
        keys+=("Seeder.MaxCores")
    fi
    if [ "${#keys[@]}" -eq 0 ]; then
        return 0
    fi

    local cfg_out=""
    local rc=0
    cfg_out="$(_query_matrixos_cfg "${compose_args_ref}" "${repo_root}" "${keys[@]}")" || rc=$?
    if [ "${rc}" -eq 2 ]; then
        return 1
    elif [ "${rc}" -ne 0 ]; then
        echo "WARNING: unable to read ${keys[*]} via vector cfg get; using unconstrained container limits." >&2
        return 0
    fi

    local raw_mem=""
    local raw_cpus=""
    local line=""
    while IFS= read -r line; do
        line="${line%$'\r'}"
        case "${line}" in
            Seeder.MaxMemoryGiB=*)
                raw_mem="${line#Seeder.MaxMemoryGiB=}"
                ;;
            Seeder.MaxCores=*)
                raw_cpus="${line#Seeder.MaxCores=}"
                ;;
        esac
    done <<< "${cfg_out}"

    if [ "${need_mem}" = true ]; then
        _validate_canonical_limit "Seeder.MaxMemoryGiB" "${raw_mem}"
    fi
    if [ "${need_cpus}" = true ]; then
        _validate_canonical_limit "Seeder.MaxCores" "${raw_cpus}"
    fi

    local inherited_parts=()
    if [ "${need_mem}" = true ] && [[ "${raw_mem}" =~ ^[1-9][0-9]*$ ]]; then
        export MATRIXOS_DOCKER_MEMORY="${raw_mem}g"
        inherited_parts+=("memory=${MATRIXOS_DOCKER_MEMORY}")
    fi
    if [ "${need_cpus}" = true ] && [[ "${raw_cpus}" =~ ^[1-9][0-9]*$ ]]; then
        export MATRIXOS_DOCKER_CPUS="${raw_cpus}"
        inherited_parts+=("cpus=${MATRIXOS_DOCKER_CPUS}")
    fi
    if [ "${#inherited_parts[@]}" -gt 0 ]; then
        echo "[docker] Inherited container limits from matrixos.conf: ${inherited_parts[*]}" >&2
    fi
}

main() {
    if ! command -v docker >/dev/null 2>&1; then
        echo "ERROR: docker is not installed or not in PATH." >&2
        exit 1
    fi

    local script_dir=""
    script_dir="$(dirname "$(realpath "${0}")")"
    local compose_file="${script_dir}/compose.yml"
    local repo_root=""
    repo_root="$(realpath "${script_dir}/../..")"

    local compose_args=()
    _build_compose_args "${compose_file}" compose_args

    _resolve_docker_resource_limits compose_args "${repo_root}"

    local env_args=()
    if [ -n "${MATRIXOS_SKIP_BUILD_WARNING:-}" ]; then
        env_args+=(-e "MATRIXOS_SKIP_BUILD_WARNING=${MATRIXOS_SKIP_BUILD_WARNING}")
    fi
    if [ -n "${MATRIXOS_ENABLE_SEND_MAIL:-}" ]; then
        env_args+=(-e "MATRIXOS_ENABLE_SEND_MAIL=${MATRIXOS_ENABLE_SEND_MAIL}")
    fi
    if [ -n "${SEEDER_DATE_CADENCE:-}" ]; then
        env_args+=(-e "SEEDER_DATE_CADENCE=${SEEDER_DATE_CADENCE}")
    fi

    local run_args=(compose "${compose_args[@]}" run --rm)
    if [ "${#env_args[@]}" -gt 0 ]; then
        run_args+=("${env_args[@]}")
    fi
    run_args+=(matrixos-builder ./dev/build.sh "${@}")
    exec docker "${run_args[@]}"
}

if [[ "${BASH_SOURCE[0]}" == "${0}" ]]; then
    main "${@}"
fi
