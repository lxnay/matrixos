# syntax=docker/dockerfile:1
# Rootless matrixOS build container (Debian Trixie slim + Go 1.27 via trixie-backports).
# Build context: repository root (see dev/docker/compose.yml).

FROM debian:trixie-slim

ARG DEBIAN_FRONTEND=noninteractive
ARG BUILD_USER=builder

RUN printf 'Types: deb\nURIs: http://deb.debian.org/debian\nSuites: trixie-backports\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
        > /etc/apt/sources.list.d/trixie-backports.sources \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
        bash \
        ca-certificates \
        coreutils \
        findutils \
        grep \
        sed \
        gawk \
        tar \
        gzip \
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
    && apt-get install -y --no-install-recommends -t trixie-backports \
        golang-go \
    && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    if ! id -- "${BUILD_USER}" >/dev/null 2>&1; then \
        useradd -m -s /bin/bash -U "${BUILD_USER}"; \
    fi; \
    printf '%s:100000:65536\n' "${BUILD_USER}" > /etc/subuid; \
    printf '%s:100000:65536\n' "${BUILD_USER}" > /etc/subgid; \
    chmod 0644 /etc/subuid /etc/subgid; \
    mkdir -p /matrixos; \
    chown "${BUILD_USER}:${BUILD_USER}" /matrixos

ENV MATRIXOS_BUILD_USER="${BUILD_USER}" \
    MATRIXOS_WORKSPACE="/matrixos"

COPY dev/docker/entrypoint.sh /usr/local/bin/matrixos-entrypoint.sh
RUN chmod 0755 /usr/local/bin/matrixos-entrypoint.sh

WORKDIR /matrixos
ENTRYPOINT ["/usr/local/bin/matrixos-entrypoint.sh"]
CMD ["./dev/build.sh", "all"]
