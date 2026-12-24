# matrixOS Rootless Docker Build Environment

This directory provides a minimal **Debian Trixie slim** container image and Docker Compose setup to run the full **Seeder -> Releaser -> Imager** pipeline rootless inside a container on a standard distro Docker daemon (`dockerd`).

The repository root is mounted directly at `/matrixos`, so **all build settings and paths come strictly from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`)** — there is no second layer of configuration variables or generated override files.

## Files

- [Dockerfile](Dockerfile) — Single-stage `debian:trixie-slim` image (with `golang-go` from `trixie-backports`) containing only the packages required for seeding, releasing, imaging, and QEMU/KVM smoke tests.
- [compose.yml](compose.yml) — Non-privileged Compose configuration with `cgroup: private` (remounted `rw` inside the container's own private namespace — never bind-mounting host `/sys/fs/cgroup`), minimal capabilities (`SETUID`, `SETGID`, `CHOWN`, `DAC_OVERRIDE`, `SYS_ADMIN` — dropped to zero effective/permitted/inheritable caps via `setpriv --inh-caps=-all` before running `builder`), tight custom seccomp profile, `/dev/kvm`, and a single `../..:/matrixos` bind mount.
- [seccomp.json](seccomp.json) — Tight seccomp whitelist allowing only the extra syscalls needed for rootless user-namespace chrooting (`unshare`, `clone`, `clone3`, `mount`, `umount2`, `chroot`, `pivot_root`, `setns`, `sethostname`, `setdomainname`) while blocking dangerous host syscalls (`kexec_load`, `init_module`, `bpf`, `reboot`, `swapon`, etc.).
- [entrypoint.sh](entrypoint.sh) — Auto-detects the host UID/GID from the mounted `/matrixos` workspace owner (no `.env` or hardcoded `1000:1000` needed), aligns the `builder` user/group at startup, delegates private cgroup v2 `builder.slice/session.scope`, ensures top-level runtime dirs (`out/`, `ostree/`, `locks/`, `logs/`) are owned non-recursively by that UID/GID (never touching `.git/` or `private/`), aligns `/dev/kvm` group access, drops permanently to `builder` via `setpriv --inh-caps=-all`, checks reflink support on `/matrixos/out`, and optionally runs `git pull --ff-only` when `MATRIXOS_GIT_PULL=true`.

## Host Prerequisites

1. **Reflink-capable filesystem**: The repository (and `matrixOS.ArtifactsRoot` / `Ostree.RepoDir`) **must** live on **btrfs**, **XFS** (`reflink=1`), or **bcachefs**. The entrypoint probes `cp --reflink=always` on `/matrixos/out` and exits immediately if unsupported.
2. **KVM / Nested Virtualization** (for `Imager.ImageTests=true`):
   - On bare metal, ensure `vmx` (Intel) or `svm` (AMD) is enabled in firmware and `/dev/kvm` exists.
   - Inside a VM (e.g. AMD Ryzen 5950X / 5700), enable nested virtualization on the L0 hypervisor (`kvm_amd.nested=1` with `host-passthrough` / `-cpu host`).
   - If `/dev/kvm` is unavailable, remove the `devices:` block from `compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf` (or a drop-in under `conf/matrixos.conf.d/`).
3. **Private keys repo**: Place your private GPG/SecureBoot repo at `matrixOS.PrivateGitRepoPath` (defaults to `private/` inside the repo).

## Usage

```bash
cd dev/docker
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

No `.env` file is required — `entrypoint.sh` automatically matches `builder`'s UID/GID to the owner of the mounted `/matrixos` checkout (or set `MATRIXOS_GIT_PULL=true` on a clean build server to run `git pull --ff-only` before building). `entrypoint.sh` drops privileges permanently to `builder` (`setpriv --inh-caps=-all`) before `exec`ing `./dev/build.sh`, so `./dev/install.sh --check` runs automatically inside the container.
