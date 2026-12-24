# syntax=docker/dockerfile:1
# Rootless matrixOS build container (Debian Trixie slim + Go 1.27 toolchain).
# Build context: repository root (see dev/docker/compose.yml).

ARG GO_IMAGE=golang:1.27-trixie
FROM ${GO_IMAGE} AS go-toolchain

FROM debian:trixie-slim

ARG DEBIAN_FRONTEND=noninteractive
ARG BUILD_USER=builder
ARG BUILD_UID=1000
ARG BUILD_GID=1000

COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH="/usr/local/go/bin:${PATH}"

RUN apt-get update && apt-get install -y --no-install-recommends \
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
    && rm -rf /var/lib/apt/lists/*

RUN set -eu; \
    if ! getent group "${BUILD_GID}" >/dev/null 2>&1; then \
        groupadd -g "${BUILD_GID}" "${BUILD_USER}"; \
    fi; \
    BUILD_GROUP="$(getent group "${BUILD_GID}" | cut -d: -f1)"; \
    if ! id -- "${BUILD_USER}" >/dev/null 2>&1; then \
        useradd -m -s /bin/bash -u "${BUILD_UID}" -g "${BUILD_GROUP}" "${BUILD_USER}"; \
    fi; \
    printf '%s:100000:65536\n' "${BUILD_USER}" > /etc/subuid; \
    printf '%s:100000:65536\n' "${BUILD_USER}" > /etc/subgid; \
    chmod 0644 /etc/subuid /etc/subgid; \
    mkdir -p /matrixos; \
    chown "${BUILD_UID}:${BUILD_GID}" /matrixos

ENV MATRIXOS_BUILD_USER="${BUILD_USER}" \
    MATRIXOS_BUILD_UID="${BUILD_UID}" \
    MATRIXOS_BUILD_GID="${BUILD_GID}" \
    MATRIXOS_WORKSPACE="/matrixos"

COPY dev/docker/entrypoint.sh /usr/local/bin/matrixos-entrypoint.sh
RUN chmod 0755 /usr/local/bin/matrixos-entrypoint.sh

WORKDIR /matrixos
ENTRYPOINT ["/usr/local/bin/matrixos-entrypoint.sh"]
CMD ["./dev/build.sh", "all"]
