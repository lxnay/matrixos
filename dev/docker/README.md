# matrixOS Rootless Docker Build Environment

This directory provides a minimal **Debian Trixie slim** container image and Docker Compose setup to run the full **Seeder -> Releaser -> Imager** pipeline rootless inside a container on a standard distro Docker daemon (`dockerd`).

## Files

- [Dockerfile](Dockerfile) — Multi-stage image (`golang:1.27-trixie` toolchain copied into `debian:trixie-slim`) with only the packages required for seeding, releasing, imaging, and QEMU/KVM smoke tests.
- [compose.yml](compose.yml) — Non-privileged Compose configuration with `cgroup: private`, minimal capabilities (`SETUID`, `SETGID`, `CHOWN`, `DAC_OVERRIDE`), tight custom seccomp profile, `/dev/kvm`, unified `/data` bind mount, and read-only `/data/private`.
- [seccomp.json](seccomp.json) — Tight seccomp whitelist allowing only the extra syscalls needed for rootless user-namespace chrooting (`unshare`, `clone`, `clone3`, `mount`, `umount2`, `chroot`, `pivot_root`, `setns`, `sethostname`, `setdomainname`) while blocking dangerous host syscalls (`kexec_load`, `init_module`, `bpf`, `reboot`, `swapon`, etc.).
- [entrypoint.sh](entrypoint.sh) — Sets up private cgroup v2 delegation (`builder.slice`), ensures top-level `/data` directories are owned non-recursively by `BUILD_UID:BUILD_GID`, aligns `/dev/kvm` group access, drops permanently to `BUILD_USER` via `setpriv --inh-caps=-all`, checks reflink support on `/data/out`, optionally syncs `matrixos.git`, and writes `conf/matrixos.conf.d/99-docker.conf`.
- [.env.example](.env.example) — Example environment file.

## Host Prerequisites

1. **Reflink-capable filesystem**: `MATRIXOS_DATA_DIR` **must** live on **btrfs**, **XFS** (`reflink=1`), or **bcachefs** so OSTree, chroots, binpkgs, distfiles, and images share reflinks on a single filesystem. The entrypoint probes `cp --reflink=always` and exits immediately if unsupported.
2. **KVM / Nested Virtualization** (for `Imager.ImageTests=true`):
   - On bare metal, ensure `vmx` (Intel) or `svm` (AMD) is enabled in firmware and `/dev/kvm` exists.
   - Inside a VM (e.g. AMD Ryzen 5950X / 5700), enable nested virtualization on the L0 hypervisor (`kvm_amd.nested=1` with `host-passthrough` / `-cpu host`).
   - If `/dev/kvm` is unavailable, remove the `devices:` block from `compose.yml` and set `MATRIXOS_IMAGER_TESTS=false`.
3. **Private keys repo**: Place your private GPG/SecureBoot repo at `MATRIXOS_PRIVATE_DIR` (mounted read-only at `/data/private`).

## Usage

```bash
cd dev/docker
cp .env.example .env
# Edit .env (directory paths are HOST paths, relative to dev/docker/, or absolute):
#   MATRIXOS_DATA_DIR=../../docker-data   # mounted at /data (must be btrfs/XFS reflink=1/bcachefs)
#   MATRIXOS_PRIVATE_DIR=../../private      # mounted read-only at /data/private
#   BUILD_UID=$(id -u)
#   BUILD_GID=$(id -g)
#   MATRIXOS_GIT_BRANCH=userspace   # or main once merged

docker compose build

# Verify environment inside the container first:
docker compose run --rm matrixos-builder ./dev/install.sh --check
docker compose run --rm matrixos-builder ./vector/vector dev check

# Run individual stages via dev/build.sh:
docker compose run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
docker compose run --rm matrixos-builder ./dev/build.sh releases --only-seeders=00-bedrock,10-server
docker compose run --rm matrixos-builder ./dev/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Or run the full default pipeline (./dev/build.sh all):
docker compose up
```

Note: `entrypoint.sh` drops privileges permanently to unprivileged `BUILD_USER` (`setpriv --inh-caps=-all`) before `exec`ing `./dev/build.sh`, so `./dev/install.sh --check` runs automatically inside the container.

All outputs live on the host under `MATRIXOS_DATA_DIR`:
- `repo/` — Git checkout of `matrixos.git` (with auto-generated gitignored `conf/matrixos.conf.d/99-docker.conf`)
- `out/seeder/{chroots,binpkgs,distfiles,downloads,repos,gpg-keys}/`
- `out/images/` — Final `.img.qcow2`, `.img.xz`, `.sha256`, `.asc`, `.packages.txt`
- `ostree/repo/` — Signed OSTree repository
- `locks/`, `logs/`
