#!/bin/bash
# mkinitramfs.sh - Build a minimal busybox + virtio/9p/btrfs initramfs for Stage 0.
set -eu

if [[ "${#}" -lt 2 ]]; then
    echo "Usage: ${0} <kver> <output-initrd.img>" >&2
    exit 1
fi

KVER="${1}"
OUT_IMG="$(realpath -m -- "${2}")"
INIT_SCRIPT="$(dirname -- "$(realpath -- "${0}")")/initramfs-init.sh"
MOD_DIR="/lib/modules/${KVER}"

if [[ ! -d "${MOD_DIR}" ]]; then
    echo "ERROR: kernel modules directory not found: ${MOD_DIR}" >&2
    exit 1
fi
if [[ ! -x /bin/busybox ]]; then
    echo "ERROR: /bin/busybox not found (install busybox-static)." >&2
    exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

mkdir -p "${WORK}"/{bin,sbin,etc,proc,sys,dev,mnt/lower,mnt/rw,mnt/root}
mkdir -p "${WORK}${MOD_DIR}"

cp -a /bin/busybox "${WORK}/bin/busybox"
chmod 0755 "${WORK}/bin/busybox"

for cmd in sh mount umount mkdir sleep switch_root insmod modprobe mdev cat echo test '[' poweroff; do
    ln -sf busybox "${WORK}/bin/${cmd}"
done
ln -sf ../bin/busybox "${WORK}/sbin/modprobe"
ln -sf ../bin/busybox "${WORK}/sbin/switch_root"
ln -sf ../bin/busybox "${WORK}/sbin/poweroff"

# Resolve module dependency closure dynamically for this kernel.
REQUESTED_MODS=(
    virtio_pci
    virtio_blk
    virtio_net
    9pnet
    9pnet_virtio
    9p
    squashfs
    overlay
    btrfs
)

for mod in "${REQUESTED_MODS[@]}"; do
    resolved=0
    while read -r kind modpath _; do
        if [[ "${kind}" == "builtin" ]]; then
            resolved=1
            continue
        fi
        if [[ "${kind}" != "insmod" ]] || [[ -z "${modpath}" ]] || [[ ! -f "${modpath}" ]]; then
            continue
        fi
        resolved=1
        rel="${modpath#*/modules/${KVER}/}"
        mkdir -p -- "${WORK}${MOD_DIR}/$(dirname -- "${rel}")"
        cp -a -- "${modpath}" "${WORK}${MOD_DIR}/${rel}"
    done < <(modprobe -S "${KVER}" --show-depends "${mod}" 2>/dev/null || true)
    case "${mod}" in
        virtio_pci|virtio_blk|9pnet|9pnet_virtio|9p|squashfs|overlay|btrfs)
            if [[ "${resolved}" -eq 0 ]]; then
                echo "ERROR: required Stage 0 initramfs module not found: ${mod}" >&2
                exit 1
            fi
            ;;
    esac
done

for meta in modules.order modules.builtin modules.builtin.modinfo modules.dep modules.dep.bin modules.alias modules.alias.bin modules.symbols modules.symbols.bin; do
    if [[ -f "${MOD_DIR}/${meta}" ]]; then
        cp -a "${MOD_DIR}/${meta}" "${WORK}${MOD_DIR}/${meta}"
    fi
done
if command -v depmod >/dev/null 2>&1; then
    depmod -b "${WORK}" "${KVER}" 2>/dev/null || true
fi

cp -a "${INIT_SCRIPT}" "${WORK}/init"
chmod 0755 "${WORK}/init"

mkdir -p -- "$(dirname -- "${OUT_IMG}")"
(
    cd "${WORK}"
    find . -print0 | sort -z | cpio --null -o --format=newc --quiet | zstd -19 -T0 -f -o "${OUT_IMG}"
)
echo "Built Stage 0 initramfs: ${OUT_IMG} ($(du -h "${OUT_IMG}" | cut -f1))"
