#!/bin/bash
# build.sh is a script that allows you to build a matrixOS image yourself, using the configs
# in this repository. It's basically a BYOD (Build Your Own Distro) script for the best
# Linux distribution out there, Gentoo Linux.
# This script is a wrapper around vector that helps with the provisioning of important
# private keys and configs.
set -e

if [ -e /etc/profile ]; then
    source /etc/profile
fi

set -eu

_ensure_sbin_in_path() {
    local dir=""
    for dir in /usr/sbin /sbin; do
        case ":${PATH:-}:" in
            *":${dir}:"*) ;;
            *) PATH="${PATH:+${PATH}:}${dir}" ;;
        esac
    done
    export PATH
}
# Debian/Ubuntu's /etc/profile drops /usr/sbin and /sbin for non-root users,
# hiding chroot, sgdisk, sfdisk, mkfs.*, and cryptsetup.
_ensure_sbin_in_path

if [ -z "${MATRIXOS_DEV_DIR:-}" ]; then
    MATRIXOS_DEV_DIR="$(realpath "$(dirname "${0}")/../")"
fi



_is_help_arg() {
    local arg="${1:-}"
    case "${arg}" in
        -h|--help)
            return 0
            ;;
        *)
            return 1
            ;;
    esac
}

_is_help_in_args() {
    for arg in "${@}"; do
        if _is_help_arg "${arg}"; then
            return 0
        fi
    done
    return 1
}

_print_build_warning() {
    echo "ATTENTION PLEASE"
    echo "Using matrixOS.GitRepo from conf/matrixos.conf."
    echo "If you want to make changes to the build configs, it's preferred to fork the official repo"
    echo "and > edit conf/matrixos.conf GitRepo parameter, setting the URL to your git repo fork."
    echo
    echo "Alternatively, use UseLocalGitRepoInsideChroot and optionally also DeleteDotGitFromGitRepo conf/matrixos.conf"
    echo "settings, to do a local clone of the git repository inside the chroot for bootstrapping."
    echo "In both cases, the repo will be cloned inside seed chroots via git clone. This means that all uncommitted"
    echo "changes will NOT be picked up by the build process. The build will start in 5 seconds ..."
    echo
    sleep 5
}

_check_prerequisites() {
    local uid=
    uid=$(id -u)
    if [ "${uid}" = "0" ]; then
        return 0
    fi
    local install_script="${MATRIXOS_DEV_DIR}/dev/install.sh"
    if [ ! -x "${install_script}" ]; then
        echo "ERROR: ${install_script} not found or not executable." >&2
        return 1
    fi
    if ! "${install_script}" --check; then
        return 1
    fi
}

main() {
    local subcmd="all"
    case "${1:-}" in
        all|seeds|release|releases|image|images)
            subcmd="${1}"
            shift
            ;;
    esac

    if ! _is_help_in_args "${@}"; then
        _check_prerequisites
        if [ "${MATRIXOS_SKIP_BUILD_WARNING:-}" != "1" ]; then
            _print_build_warning
        fi
    fi

    cd "${MATRIXOS_DEV_DIR}"
    VECTOR_EXEC="${MATRIXOS_DEV_DIR}/vector/vector"

    if [ "${subcmd}" != "all" ]; then
        exec "${VECTOR_EXEC}" build "${subcmd}" "${@}"
    fi
    local all_args=(--on-build-server)
    if [ "${MATRIXOS_ENABLE_SEND_MAIL:-}" != "1" ]; then
        all_args+=(--disable-send-mail)
    fi
    exec "${VECTOR_EXEC}" build all "${all_args[@]}" "${@}"
}

main "${@}"
