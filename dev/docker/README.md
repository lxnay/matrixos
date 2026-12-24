# matrixOS Rootless Docker Build Environment

Minimal **Debian Trixie slim** container for running the **Seeder -> Releaser -> Imager** pipeline rootless. The repository is mounted directly at `/matrixos`, so all configuration comes from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`).

## Files

- [Dockerfile](Dockerfile) — Single-stage `debian:trixie-slim` image with `golang-go` from `trixie-backports` and the packages required for seeding, releasing, imaging, and QEMU/KVM smoke tests.
- [compose.yml](compose.yml) — Non-privileged Compose setup with `cgroup: private`, minimal capabilities dropped to zero via `setpriv --inh-caps=-all` before running `builder`, `/dev/kvm`, and a single `../..:/matrixos` bind mount.
- [entrypoint.sh](entrypoint.sh) — Matches `builder` UID/GID to the mounted `/matrixos` checkout, delegates private cgroup v2 `builder.slice/session.scope`, aligns `/dev/kvm` group access, and drops to `builder` before `exec`ing the command.

## Usage

```bash
cd dev/docker
docker compose build

docker compose run --rm matrixos-builder ./dev/install.sh --check
docker compose run --rm matrixos-builder ./vector/vector dev check

docker compose run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
docker compose run --rm matrixos-builder ./dev/build.sh releases --only-seeders=00-bedrock,10-server
docker compose run --rm matrixos-builder ./dev/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Or full pipeline:
docker compose up
```

The workspace must live on a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`), checked automatically by `./dev/install.sh --check`. On hosts without KVM (or L1 VMs without nested virtualization), remove `devices:` in `compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf`.
