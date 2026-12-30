# syntax=docker/dockerfile:1
# Multi-stage build producing matrixOS-Builder-x86_64.AppImage (Wails v2 + Stage 0 MicroVM).

FROM debian:trixie-slim AS stage0-rootfs
ARG DEBIAN_FRONTEND=noninteractive

RUN printf 'Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie-backports\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
        > /etc/apt/sources.list.d/trixie-backports.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        gawk \
        bzip2 \
        xz-utils \
        zstd \
        git \
        wget \
        curl \
        gnupg \
        openssl \
        openssh-client \
        util-linux \
        fdisk \
        uidmap \
        attr \
        libcap2-bin \
        kmod \
        libglib2.0-bin \
        systemd \
        btrfs-progs \
        dosfstools \
        e2fsprogs \
        mtools \
        gdisk \
        parted \
        udev \
        cryptsetup-bin \
        ostree \
        qemu-utils \
        qemu-system-x86 \
        iproute2 \
        busybox-static \
        linux-image-amd64 \
    && apt-get install -y --no-install-recommends -t trixie-backports \
        golang-go \
    && rm -rf /var/lib/apt/lists/*

# Ensure rootless user namespace tooling is configured inside Stage 0.
RUN printf 'root:100000:65536\n' | tee /etc/subuid /etc/subgid >/dev/null

COPY --chmod=0755 dev/appimage/stage0/stage0-init.sh /usr/local/sbin/stage0-init.sh
COPY --chmod=0755 dev/appimage/stage0/initramfs-init.sh /tmp/stage0/initramfs-init.sh
COPY --chmod=0755 dev/appimage/stage0/mkinitramfs.sh /tmp/stage0/mkinitramfs.sh

RUN KVER="$(ls -1 /lib/modules | sort -V | tail -n 1)" \
    && mkdir -p /stage0-boot \
    && cp "/boot/vmlinuz-${KVER}" /stage0-boot/vmlinuz \
    && /tmp/stage0/mkinitramfs.sh "${KVER}" /stage0-boot/initrd.img \
    && rm -rf /tmp/stage0

FROM debian:trixie-slim AS qemu-bundle
ARG DEBIAN_FRONTEND=noninteractive
RUN apt-get update \
    && apt-get install -y --no-install-recommends qemu-system-x86 qemu-utils zstd \
    && rm -rf /var/lib/apt/lists/*
COPY --chmod=0755 dev/appimage/packaging/bundle-qemu.sh /tmp/bundle-qemu.sh
RUN /tmp/bundle-qemu.sh /bundle

FROM debian:trixie-slim AS gui-builder
ARG DEBIAN_FRONTEND=noninteractive
RUN printf 'Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie-backports\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
        > /etc/apt/sources.list.d/trixie-backports.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        ca-certificates \
        gcc \
        libc6-dev \
        pkg-config \
        libgtk-3-dev \
        libwebkit2gtk-4.1-dev \
    && apt-get install -y --no-install-recommends -t trixie-backports \
        golang-go \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src
COPY go.mod go.sum ./
COPY vector/ ./vector/
COPY dev/appimage/gui/ ./dev/appimage/gui/
WORKDIR /src/dev/appimage/gui
RUN go build -tags "desktop,production,webkit2_41" -ldflags="-s -w" -o /matrixos-builder-gui .

FROM debian:trixie-slim AS packager
ARG DEBIAN_FRONTEND=noninteractive
ARG APPIMAGE_RUNTIME_VERSION=20251108
ARG APPIMAGE_RUNTIME_URL=https://github.com/AppImage/type2-runtime/releases/download/${APPIMAGE_RUNTIME_VERSION}/runtime-x86_64
ARG APPIMAGE_RUNTIME_SHA256=2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl squashfs-tools \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /pkg
RUN --mount=type=bind,from=stage0-rootfs,source=/,target=/mnt/stage0-rootfs \
    mkdir -p /pkg/AppDir/usr/share/matrixos-builder \
    && cp /mnt/stage0-rootfs/stage0-boot/vmlinuz /mnt/stage0-rootfs/stage0-boot/initrd.img \
        /pkg/AppDir/usr/share/matrixos-builder/ \
    && mksquashfs /mnt/stage0-rootfs /pkg/AppDir/usr/share/matrixos-builder/rootfs.squashfs \
        -comp zstd -noappend -all-root -e proc sys dev tmp run stage0-boot
COPY --chmod=0755 dev/appimage/packaging/AppRun /pkg/AppDir/AppRun
COPY dev/appimage/packaging/matrixos-builder.desktop /pkg/AppDir/matrixos-builder.desktop
COPY dev/appimage/gui/frontend/dist/logo.svg /pkg/AppDir/matrixos-builder.svg
COPY --from=gui-builder /matrixos-builder-gui /pkg/AppDir/usr/bin/matrixos-builder-gui
COPY --from=qemu-bundle /bundle/usr /pkg/AppDir/usr
COPY vector/tests/data/OVMF_CODE.fd vector/tests/data/OVMF_VARS.fd /pkg/AppDir/usr/share/matrixos-builder/ovmf/
COPY . /pkg/AppDir/usr/share/matrixos-builder/repo/

RUN mkdir -p /pkg/AppDir/usr/share/icons/hicolor/scalable/apps \
    && cp /pkg/AppDir/matrixos-builder.svg /pkg/AppDir/usr/share/icons/hicolor/scalable/apps/matrixos-builder.svg \
    && ln -sf matrixos-builder.svg /pkg/AppDir/.DirIcon \
    && for forbidden in private .git .vscode out ostree locks logs dev/docker/.env vector/bin dev/appimage/screenshots; do \
        if [ -e "/pkg/AppDir/usr/share/matrixos-builder/repo/${forbidden}" ] || [ -L "/pkg/AppDir/usr/share/matrixos-builder/repo/${forbidden}" ]; then \
            echo "ERROR: forbidden path leaked into AppDir: ${forbidden}" >&2; exit 1; \
        fi; \
    done \
    && if find /pkg/AppDir/usr/share/matrixos-builder/repo/conf -mindepth 1 -maxdepth 1 -name '*.conf.d' 2>/dev/null | grep -q .; then \
        echo "ERROR: local conf/*.conf.d leaked into AppDir" >&2; exit 1; \
    fi \
    && if find /pkg/AppDir/usr/share/matrixos-builder/repo/build/seeders -mindepth 3 -maxdepth 3 -path '*/portage/savedconfig' 2>/dev/null | grep -q .; then \
        echo "ERROR: build/seeders/*/portage/savedconfig leaked into AppDir" >&2; exit 1; \
    fi \
    && curl -fsSL "${APPIMAGE_RUNTIME_URL}" -o /pkg/runtime-x86_64 \
    && printf '%s  %s\n' "${APPIMAGE_RUNTIME_SHA256}" /pkg/runtime-x86_64 | sha256sum -c - \
    && mksquashfs /pkg/AppDir /pkg/appdir.squashfs -comp zstd -noappend -all-root \
    && mkdir -p /out \
    && cat /pkg/runtime-x86_64 /pkg/appdir.squashfs > /out/matrixOS-Builder-x86_64.AppImage \
    && chmod 0755 /out/matrixOS-Builder-x86_64.AppImage \
    && (cd /out && sha256sum matrixOS-Builder-x86_64.AppImage > matrixOS-Builder-x86_64.AppImage.sha256)

FROM scratch AS export
COPY --from=packager /out/matrixOS-Builder-x86_64.AppImage /matrixOS-Builder-x86_64.AppImage
COPY --from=packager /out/matrixOS-Builder-x86_64.AppImage.sha256 /matrixOS-Builder-x86_64.AppImage.sha256
