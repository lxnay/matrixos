#!/bin/sh
# initramfs-init.sh - Minimal Stage 0 initramfs /init for matrixOS AppImage.
set -eu

export PATH=/bin:/sbin:/usr/bin:/usr/sbin

mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev

_load_mod() {
    modprobe -q "${1}" 2>/dev/null || true
}

for mod in virtio_pci virtio_blk virtio_net 9pnet 9pnet_virtio 9p squashfs overlay btrfs; do
    _load_mod "${mod}"
done

# Populate any newly discovered block devices.
if command -v mdev >/dev/null 2>&1; then
    mdev -s || true
fi

# Wait up to 10s for /dev/vdb (bundled read-only rootfs.squashfs).
i=0
while [ ! -b /dev/vdb ] && [ "${i}" -lt 100 ]; do
    sleep 0.1
    if command -v mdev >/dev/null 2>&1; then
        mdev -s || true
    fi
    i=$((i + 1))
done

if [ ! -b /dev/vdb ]; then
    echo "ERROR: Stage 0 rootfs device /dev/vdb did not appear." >&2
    if command -v poweroff >/dev/null 2>&1; then
        poweroff -f || true
    fi
    echo o > /proc/sysrq-trigger || true
    exit 1
fi

mkdir -p /mnt/lower /mnt/rw /mnt/root
mount -t squashfs -o ro /dev/vdb /mnt/lower
mount -t tmpfs -o mode=0755 tmpfs /mnt/rw
mkdir -p /mnt/rw/upper /mnt/rw/work
mount -t overlay -o lowerdir=/mnt/lower,upperdir=/mnt/rw/upper,workdir=/mnt/rw/work overlay /mnt/root

mkdir -p /mnt/root/proc /mnt/root/sys /mnt/root/dev
mount --move /proc /mnt/root/proc
mount --move /sys /mnt/root/sys
mount --move /dev /mnt/root/dev

exec switch_root /mnt/root /usr/local/sbin/stage0-init.sh
