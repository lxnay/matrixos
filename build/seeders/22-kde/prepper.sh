#!/bin/bash
# prepper.sh - Execute a prep script outside of the chroot, before the chroot is
#              ready to chroot into.
set -eu

_prepper_dir="$(dirname "${0}")"
_seeders_dir="$(dirname "${_prepper_dir}")"
_seeder_name="$(basename "${_prepper_dir}")"

source "${MATRIXOS_DEV_DIR}"/build/seeders/lib/preppers_lib.sh


kde_prepper.sync_from_bedrock() {
    local latest_bedrock=
    latest_bedrock=$(preppers_lib.find_latest_bedrock_chroot_dir)
    preppers_lib.sanity_check_latest_bedrock "${latest_bedrock}"

    echo "[${_seeder_name}] Starting prepper in ${CHROOT_DIR} using Bedrock: ${latest_bedrock} ..."
    preppers_lib.rsync_from_bedrock "${CHROOT_DIR}" "${latest_bedrock}"
}

main() {
    echo "[${_seeder_name}] Starting prepper ..."
    preppers_lib.sanity_check_chroot_dir "${CHROOT_DIR}" "${CHROOT_RESUME}" "${_seeder_name}"
    if [ ! -d "${CHROOT_DIR}" ]; then
        echo "[${_seeder_name}] Creating chroot dir: ${CHROOT_DIR} ..."
        mkdir -p "${CHROOT_DIR}"
    fi

    local prep_phases=(
        kde_prepper.sync_from_bedrock
    )
    local phase_f=
    for phase_f in "${prep_phases[@]}"; do
        local phase_name="${_seeder_name}/${phase_f}"

        if ! preppers_lib.is_prep_phase_done "${CHROOT_DIR}" "${phase_name}"; then
            echo "[${_seeder_name}] Executing prep phase: ${phase_f} ..."
            "${phase_f}"
            preppers_lib.touch_done_prep_phase "${CHROOT_DIR}" "${phase_name}"
        else
            echo "[${_seeder_name}] ${phase_f} already finished."
        fi
    done
}

main "${@}"
