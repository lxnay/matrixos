#!/bin/bash
set -eu

# Extract the kernel release string directly from the Linux x86 bzImage header
# (HdrS magic at 514, u16 kernel_version offset at 526 relative to 512) without
# executing target chroot binaries or requiring host `file`.
_vmlinuz_kernel_ver() {
    local vmlinuz="${1}"
    local magic=""
    magic=$(dd if="${vmlinuz}" bs=1 skip=514 count=4 status=none 2>/dev/null || true)
    if [ "${magic}" != "HdrS" ]; then
        echo "ERROR: ${vmlinuz} is not a valid Linux x86 bzImage (missing HdrS magic)." >&2
        return 1
    fi
    local ver_off=""
    ver_off=$(od -An -tu2 -j 526 -N 2 -- "${vmlinuz}" | tr -d '[:space:]')
    if ! [[ "${ver_off}" =~ ^[0-9]+$ ]] || [ "${ver_off}" -eq 0 ]; then
        echo "ERROR: ${vmlinuz} has invalid kernel_version header offset '${ver_off}'." >&2
        return 1
    fi
    dd if="${vmlinuz}" bs=1 skip=$((ver_off + 512)) count=128 status=none \
        | tr '\0' '\n' | head -n 1 | awk '{print $1}'
}


release_common.check_kernel_and_external_module() {
    local imagedir="${1}"
    local module_name="${2}"
    if [ -z "${module_name}" ] || [ -z "${imagedir}" ]; then
        echo "release_common.check_kernel_and_external_module: missing parameters imagedir and module name" >&2
        return 1
    fi

    local modulesdir="${imagedir}/lib/modules"

    local vmlinuzes=
    vmlinuzes=$(ls -1 "${imagedir}/lib/modules"/*/vmlinuz)
    local vmlinuz_count=0
    for vmlinuz in ${vmlinuzes}; do
        echo "Found kernel: ${vmlinuz}"
        vmlinuz_count=$((vmlinuz_count+1))
    done

    local initramfses=
    initramfses=$(ls -1 "${imagedir}/lib/modules"/*/initramfs)
    local initramfs_count=0
    for initramfs in ${initramfses}; do
        echo "Found initramfs: ${initramfs}"
        initramfs_count=$((initramfs_count+1))
    done

    if [ "${vmlinuz_count}" = "0" ]; then
        echo "No kernel found. Refusing to release." >&2
        return 1
    fi
    if [ "${initramfs_count}" = "0" ]; then
        echo "No initramfs found. Refusing to release." >&2
        return 1
    fi
    if [ "${vmlinuz_count}" != "${initramfs_count}" ]; then
        echo "vmlinuz found: ${vmlinuz_count} -- initramfs found: ${initramfs_count}. Refusing to release." >&2
        return 1
    fi

    local kernel_mods=
    mapfile -t kernel_mods < <(find "${modulesdir}" -type f -name "${module_name}")
    if [[ "${#kernel_mods[@]}" -eq 0 ]]; then
        echo "No ${module_name} found in ${modulesdir}" >&2
        return 1
    fi

    local kernel_mod=
    local kernel_mod_vermagic=
    local module_kernel_ver=
    local corresponding_vmlinuz=
    local vmlinuz_kernel_ver=
    local mod_count=0
    local failure=
    for kernel_mod in "${kernel_mods[@]}"; do
        kernel_mod="${kernel_mod#${imagedir%/}}"
        mod_count=$((mod_count+1))
        echo "Testing module: ${kernel_mod}"

        kernel_mod_vermagic=$(modinfo -F vermagic "${imagedir%/}${kernel_mod}")
        module_kernel_ver=$(echo "${kernel_mod_vermagic}" | awk '{print $1}')
        echo "${kernel_mod}: vermagic is: ${kernel_mod_vermagic}, kernel ver is: ${module_kernel_ver}"

        corresponding_vmlinuz="${modulesdir}/${module_kernel_ver}/vmlinuz"
        if [ ! -e "${corresponding_vmlinuz}" ]; then
            echo "${corresponding_vmlinuz} not found for related ${kernel_mod}. Refusing to release." >&2
            failure=1
            continue
        fi

        vmlinuz_kernel_ver=$(_vmlinuz_kernel_ver "${corresponding_vmlinuz}")
        if [ "${vmlinuz_kernel_ver}" != "${module_kernel_ver}" ]; then
            echo "${kernel_mod}: mismatch in kernel ver: (M) ${module_kernel_ver} vs (K) ${vmlinuz_kernel_ver}" >&2
            failure=1
            continue
        fi
    done
    if [ -n "${failure}" ]; then
        return 1
    fi

    if [ "${mod_count}" != "${vmlinuz_count}" ]; then
        echo "Unexpected number of ${module_name} files found! Refusing to release." >&2
        echo "Number of ${module_name} modules: ${mod_count} -- vmlinuz found: ${vmlinuz_count}" >&2
        echo "${kernel_mods[@]}" >&2
        return 1
    fi
}

release_common.check_nvidia_module() {
    local imagedir="${1}"
    if [ -z "${imagedir}" ]; then
        echo "release_common.check_nvidia_module: missing parameter imagedir" >&2
        return 1
    fi
    if [ ! -d "${imagedir}" ]; then
        echo "release_common.check_nvidia_module: ${imagedir} is not a directory" >&2
        return 1
    fi

    if [ ! -d "${imagedir}"/var/db/pkg/x11-drivers/nvidia-drivers* ]; then
        echo "x11-drivers/nvidia-drivers* not installed, skipping QA check"
        return 0
    fi
    release_common.check_kernel_and_external_module "${imagedir}" "nvidia.ko*"
}

release_common.check_ryzen_smu_module() {
    local imagedir="${1}"
    if [ -z "${imagedir}" ]; then
        echo "release_common.check_ryzen_smu_module: missing parameter imagedir" >&2
        return 1
    fi
    if [ ! -d "${imagedir}" ]; then
        echo "release_common.check_ryzen_smu_module: ${imagedir} is not a directory" >&2
        return 1
    fi

    if [ ! -d "${imagedir}"/var/db/pkg/app-admin/ryzen_smu* ]; then
        echo "app-admin/ryzen_smu* not installed, skipping QA check"
        return 0
    fi

    release_common.check_kernel_and_external_module "${imagedir}" "ryzen_smu.ko*"
}

release_common.list_top_packages() {
    local imagedir="${1}"
    if [ -z "${imagedir}" ]; then
        echo "release_common.list_top_packages: missing parameter imagedir" >&2
        return 1
    fi
    if [ ! -d "${imagedir}" ]; then
        echo "release_common.list_top_packages: ${imagedir} is not a directory" >&2
        return 1
    fi

    echo "Listing the top 20 largest packages:"
    local pkg_dir="${imagedir%/}/var/db/pkg"
    if [ -d "${pkg_dir}" ]; then
        find "${pkg_dir}" -mindepth 3 -maxdepth 3 -name SIZE -type f -print0 \
            | xargs -0 -r awk -v root="${pkg_dir}/" '
                index(FILENAME, root) == 1 && $1 ~ /^[0-9]+$/ {
                    pkg = substr(FILENAME, length(root) + 1)
                    sub(/\/SIZE$/, "", pkg)
                    print $1, pkg
                }
            ' | sort -n | numfmt --to=iec-i | tail -n 20
    fi
}

release_common.check_leaking_buckets() {
    local imagedir="${1}"
    if [ -z "${imagedir}" ]; then
        echo "release_common.check_leaking_buckets: missing parameter imagedir" >&2
        return 1
    fi
    if [ ! -d "${imagedir}" ]; then
        echo "release_common.check_leaking_buckets: ${imagedir} is not a directory" >&2
        return 1
    fi

    local failure=

    local private_git_repo_path="${imagedir}/${DEFAULT_PRIVATE_GIT_REPO_PATH}"
    if [ -d "${private_git_repo_path}" ] && [ "$(ls -A "${private_git_repo_path}")" ]; then
        echo "ERROR: Leaking files found in private git repo path: ${DEFAULT_PRIVATE_GIT_REPO_PATH}" >&2
        echo "Leaking files:" >&2
        ls -la "${private_git_repo_path}" >&2
        failure=1
    fi

    # Scan for PEM-encoded private keys (SSH, GPG, X.509/secureboot, EC, etc.)
    # -I skips binary files (ELF, .so, firmware) that embed PEM strings in code.
    local self_basename="${BASH_SOURCE[0]##*/}"
    local leaking_key_files=()
    mapfile -t leaking_key_files < <(
        grep -rlFI \
            --exclude='*.xml' \
            --exclude='*.go' \
            --exclude='*.pem' \
            --exclude='*.html' \
            --exclude="${self_basename}" \
            --exclude-dir='firmware' \
            --exclude-dir='doc' \
            -e '-----BEGIN OPENSSH PRIVATE KEY-----' \
            -e '-----BEGIN RSA PRIVATE KEY-----' \
            -e '-----BEGIN DSA PRIVATE KEY-----' \
            -e '-----BEGIN EC PRIVATE KEY-----' \
            -e '-----BEGIN PRIVATE KEY-----' \
            -e '-----BEGIN ENCRYPTED PRIVATE KEY-----' \
            -e '-----BEGIN PGP PRIVATE KEY BLOCK-----' \
            "${imagedir}" |
        grep -v \
            -E '.*usr/lib64/ruby/gems.*' \
            -E '.*usr/lib64/node_modules/npm/node_modules/npm/.*' \
        2>/dev/null || true
    )
    if [ "${#leaking_key_files[@]}" -gt 0 ]; then
        echo "ERROR: Files containing private key material found:" >&2
        printf '  %s\n' "${leaking_key_files[@]}" >&2
        failure=1
    fi

    # Check for GnuPG private key storage (binary keybox format, not PEM)
    local gpg_private_dirs=()
    mapfile -t gpg_private_dirs < <(
        find "${imagedir}" -type d -name 'private-keys-v1.d' 2>/dev/null || true
    )
    local gpg_dir=
    for gpg_dir in "${gpg_private_dirs[@]}"; do
        if [ -n "$(ls -A "${gpg_dir}" 2>/dev/null)" ]; then
            echo "ERROR: GnuPG private keys found in: ${gpg_dir}" >&2
            ls -la "${gpg_dir}" >&2
            failure=1
        fi
    done

    # Check for well-known SSH private key filenames
    local ssh_key_files=()
    mapfile -t ssh_key_files < <(
        find "${imagedir}" -type f \
            \( -name 'id_rsa' -o -name 'id_ecdsa' -o -name 'id_ecdsa_sk' \
               -o -name 'id_ed25519' -o -name 'id_ed25519_sk' -o -name 'id_dsa' \
               -o -name 'ssh_host_*_key' \) \
            2>/dev/null || true
    )
    if [ "${#ssh_key_files[@]}" -gt 0 ]; then
        echo "ERROR: SSH private key files found:" >&2
        printf '  %s\n' "${ssh_key_files[@]}" >&2
        failure=1
    fi

    if [ -n "${failure}" ]; then
        return 1
    fi
}
