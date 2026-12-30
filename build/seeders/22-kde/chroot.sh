#!/bin/bash
# Main script executed inside the chroot for the 22-kde seeder.
set -e
if [ -e /etc/profile ]; then
    source /etc/profile
fi
set -eu

source "${MATRIXOS_DEV_DIR}/build/seeders/lib/chroots_lib.sh"

BUILD_KERNEL_PACKAGES=(
    sys-kernel/matrixos-initramfs::matrixos
)
UPSTREAM_PORTAGE_REPOS=(
    steam-overlay
    guru
)

_seeder_name=$(basename "$(dirname "${0}")")


kde.buildenv_bootstrap() {
    chroots_lib.default_buildenv_bootstrap "${_seeder_name}"
}

kde.portage_bootstrap() {
    chroots_lib.default_portage_bootstrap "${UPSTREAM_PORTAGE_REPOS[@]}"
}

kde.build_everything() {
    chroots_lib.default_build_everything "${_seeder_name}"
    # Trigger a rebuild of the kernel so that we bundle the latest and
    # correct initramfs setup.
    chroots_lib.generic_forced_rebuild "${BUILD_KERNEL_PACKAGES[@]}"
    chroots_lib.detect_broken_packages
}

kde.clean_temporary_artifacts() {
    chroots_lib.default_clean_temporary_artifacts
}

kde.tweak_nsswitch() {
    # make the default /etc/nsswitch.conf a bit less dumb
    # and add support for dns and mdns resolution.
    # This is done here because it's tied to the portage setup.
    sed -i '/^hosts:/c\hosts:      files myhostname mymachines dns mdns_minimal [NOTFOUND=return] resolve [!UNAVAIL=return]' \
        "/etc/nsswitch.conf"
}

kde.tweak_resolved() {
    # Disable multicast DNS support in systemd-resolved as atm
    # avahi-daemon is providing it.
    local resolved_conf="/etc/systemd/resolved.conf"
    if [ -f "${resolved_conf}" ]; then
        echo "# matrixOS uses avahi for Multicast DNS." >> "${resolved_conf}"
        echo "MulticastDNS=no" >> "${resolved_conf}"
    fi
}

kde.update_dconf() {
    chroots_lib.update_dconf
}

main() {
    cd /

    chroots_lib.setup

    local phases=(
        kde.buildenv_bootstrap
        kde.portage_bootstrap
        kde.build_everything
        kde.tweak_nsswitch
        kde.tweak_resolved
        kde.update_dconf
        kde.clean_temporary_artifacts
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
