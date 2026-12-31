# syntax=docker/dockerfile:1
# Rootless matrixOS build container (Debian Trixie slim + Go 1.27 via trixie-backports).
FROM debian:trixie-slim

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
        squashfs-tools \
        flatpak \
        mutt \
        msmtp-mta \
        qemu-utils \
        qemu-system-x86 \
    && apt-get install -y --no-install-recommends -t trixie-backports \
        golang-go \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -M -s /bin/bash -U builder \
    && install -d -m 0755 /home/builder \
    && printf 'builder:100000:65536\n' | tee /etc/subuid /etc/subgid >/dev/null \
    && find / -xdev -type f -perm /6000 -exec chmod a-s {} + \
    && setcap cap_setuid+ep /usr/bin/newuidmap \
    && setcap cap_setgid+ep /usr/bin/newgidmap \
    && caps="$(getcap -r /usr | sort)" \
    && expected_caps="$(printf '/usr/bin/newgidmap cap_setgid=ep\n/usr/bin/newuidmap cap_setuid=ep')" \
    && test "${caps}" = "${expected_caps}" \
    && mkdir -p /matrixos

COPY --chmod=0755 dev/docker/entrypoint.sh /usr/local/bin/matrixos-entrypoint.sh

WORKDIR /matrixos
ENTRYPOINT ["/usr/local/bin/matrixos-entrypoint.sh"]
CMD ["./dev/build.sh", "all"]
