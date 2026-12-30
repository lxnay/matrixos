#!/bin/bash
# Executed inside the chroot after the seeder has been built.
set -e
if [ -e /etc/profile ]; then
    source /etc/profile
fi
set -eu

source "${MATRIXOS_DEV_DIR}/build/seeders/lib/chroots_lib.sh"


kde_poster.clean_artifacts() {
    chroots_lib.default_clean_temporary_artifacts

    # Clean stale distfiles
    chroots_lib.clean_old_distfiles
    # Clean stale binary packages
    chroots_lib.clean_old_binpkgs
}

main() {
    cd /

    chroots_lib.setup

    local phases=(
        kde_poster.clean_artifacts
    )

    # Pre-run tests to check that for every phase we have a function declared
    for phase in "${phases[@]}"; do
        if ! declare -F "${phase}"; then
            echo "Function ${phase} does not exist." >&2
            return 1
        fi
    done

    for phase_f in "${phases[@]}"; do
        if ! chroots_lib.is_phase_done "${phase_f}"; then
            echo "Executing phase: ${phase_f} ..."
            "${phase_f}"
            chroots_lib.touch_done_phase "${phase_f}"
        else
            echo "${phase_f} already finished."
        fi
    done
}

main "${@}"
