# syntax=docker/dockerfile:1
# Self-contained ephemeral microVM rootfs for skill-eval.
# Pass --build-arg EXTRA_NPM_PACKAGES="@google/gemini-cli" (or claude-code/codex)
# to pre-install your preferred coding agent CLI inside the microVM.

FROM debian:trixie-slim AS rootfs
ARG DEBIAN_FRONTEND=noninteractive
ARG EXTRA_NPM_PACKAGES=""

RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        bash \
        busybox-static \
        ca-certificates \
        cpio \
        curl \
        git \
        iproute2 \
        jq \
        kmod \
        linux-image-amd64 \
        util-linux \
        zstd \
    && if [ -n "${EXTRA_NPM_PACKAGES}" ]; then \
        apt-get install -y --no-install-recommends nodejs npm \
        && npm install -g ${EXTRA_NPM_PACKAGES} \
        && npm cache clean --force; \
    fi \
    && useradd -m -s /bin/bash evaluser \
    && rm -rf /var/lib/apt/lists/*

COPY --chmod=0755 vm-init.sh /usr/local/sbin/vm-init.sh
COPY --chmod=0755 initramfs-init.sh /tmp/vm/initramfs-init.sh
COPY --chmod=0755 mkinitramfs.sh /tmp/vm/mkinitramfs.sh

RUN KVER="$(ls -1 /lib/modules | sort -V | tail -n 1)" \
    && mkdir -p /vm-boot \
    && cp "/boot/vmlinuz-${KVER}" /vm-boot/vmlinuz \
    && /tmp/vm/mkinitramfs.sh "${KVER}" /vm-boot/initrd.img \
    && rm -rf /tmp/vm

FROM debian:trixie-slim AS packager
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends squashfs-tools \
    && rm -rf /var/lib/apt/lists/*

RUN --mount=type=bind,from=rootfs,source=/,target=/mnt/rootfs \
    mkdir -p /out \
    && cp /mnt/rootfs/vm-boot/vmlinuz /mnt/rootfs/vm-boot/initrd.img /out/ \
    && mksquashfs /mnt/rootfs /out/rootfs.squashfs \
        -comp zstd -noappend -all-root -e proc sys dev tmp run vm-boot

FROM scratch AS export
COPY --from=packager /out/vmlinuz /vmlinuz
COPY --from=packager /out/initrd.img /initrd.img
COPY --from=packager /out/rootfs.squashfs /rootfs.squashfs
