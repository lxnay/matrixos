#!/bin/sh
# initramfs-init.sh - Minimal busybox initramfs mounting read-only squashfs + ephemeral tmpfs overlay.
set -eu

mount -t proc proc /proc
mount -t sysfs sysfs /sys
mount -t devtmpfs devtmpfs /dev 2>/dev/null || mount -t tmpfs tmpfs /dev

for mod in virtio_pci virtio_blk virtio_net 9pnet 9pnet_virtio 9p squashfs overlay; do
    modprobe "${mod}" 2>/dev/null || true
done

i=0
while [ ! -b /dev/vda ] && [ "${i}" -lt 50 ]; do
    mdev -s 2>/dev/null || true
    sleep 0.1
    i=$((i + 1))
done
if [ ! -b /dev/vda ]; then
    echo "FATAL: /dev/vda rootfs block device did not appear" >&2
    poweroff -f
fi

mkdir -p /mnt/lower /mnt/rw /mnt/root
mount -t squashfs -o ro /dev/vda /mnt/lower
mount -t tmpfs -o size=75% tmpfs /mnt/rw
mkdir -p /mnt/rw/upper /mnt/rw/work
mount -t overlay overlay -o lowerdir=/mnt/lower,upperdir=/mnt/rw/upper,workdir=/mnt/rw/work /mnt/root

mkdir -p /mnt/root/proc /mnt/root/sys /mnt/root/dev
mount --move /proc /mnt/root/proc
mount --move /sys /mnt/root/sys
mount --move /dev /mnt/root/dev

exec switch_root /mnt/root /usr/local/sbin/vm-init.sh
