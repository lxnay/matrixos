#!/bin/bash
# kde.sh (hook) - Execute a customization script right before committing the
#                 root filesystem (CHROOT_DIR) to the local ostree repository.
set -e

source "${MATRIXOS_DEV_DIR}/release/hooks/matrixos/amd64/common.sh"


setup_sddm() {
    local imagedir="${1}"
    local sddm_dir="${imagedir%/}/etc/sddm.conf.d"
    mkdir -p "${sddm_dir}"
    cat > "${sddm_dir}/10-wayland.conf" << EOF
[General]
DisplayServer=wayland
GreeterEnvironment=QT_WAYLAND_SHELL_INTEGRATION=layer-shell

[Wayland]
CompositorCommand=kwin_wayland --drm --no-lockscreen --no-global-shortcuts --locale1

[Theme]
Current=breeze
CursorTheme=breeze_cursors
EOF
}

main() {
    local funcs=(
        setup_sddm
        release_common.check_nvidia_module
        release_common.check_ryzen_smu_module
        release_common.list_top_packages
        release_common.check_leaking_buckets
    )
    local exit_code=0
    for func in "${funcs[@]}"; do
        if ! "${func}" "${CHROOT_DIR}"; then
            echo "${func} failed, exiting with error." >&2
            exit_code=1
        else
            echo "${func} completed successfully."
        fi
    done
    if [ "${exit_code}" != "0" ]; then
        return "${exit_code}"
    fi
}

main "${@}"
