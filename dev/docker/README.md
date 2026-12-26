# matrixOS Rootless Docker Build Environment

Minimal **Debian Trixie slim** container for running the **Seeder -> Releaser -> Imager** pipeline rootless. The repository is mounted directly at `/matrixos`, so all configuration comes from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`).

## Files

- [Dockerfile](Dockerfile) — Single-stage `debian:trixie-slim` image with `golang-go` from `trixie-backports` and the packages required for seeding, releasing, imaging, and QEMU/KVM smoke tests.
- [compose.yml](compose.yml) — Non-privileged Compose setup with `cgroup: private`, minimal capabilities dropped to zero via `setpriv --inh-caps=-all` before running `builder`, [seccomp.json](seccomp.json) denylist, `apparmor=unconfined` + `systempaths=unconfined` (required for unprivileged `unshare` and fresh `/proc` mounts), `/dev/kvm`, and a single `../..:/matrixos` bind mount.
- [seccomp.json](seccomp.json) — Lean seccomp denylist (`SCMP_ACT_ALLOW` default, denying high-risk host-kernel syscalls such as `io_uring_*`, `bpf`, `userfaultfd`, `perf_event_open`, `keyctl`, `kexec_*`, `*_module`, and clock/quota syscalls).
- [entrypoint.sh](entrypoint.sh) — Matches `builder` UID/GID to the mounted `/matrixos` checkout, delegates private cgroup v2 `builder.slice/session.scope`, aligns `/dev/kvm` group access, and drops to `builder` before `exec`ing the command.
- [build.sh](build.sh) — Thin wrapper around `docker compose run --rm matrixos-builder ./dev/build.sh`.
- [entrypoint_test.bats](entrypoint_test.bats) — BATS unit tests for `entrypoint.sh` cgroup delegation (`_setup_cgroup_delegation`) and UID/GID resolution (`_resolve_builder_ids`).
- [build_test.bats](build_test.bats) — BATS unit tests for `build.sh` argument forwarding, container invocation, and `seccomp.json` profile validation.

## Usage

From the repository root, use [build.sh](build.sh):

```bash
./dev/docker/build.sh
./dev/docker/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
./dev/docker/build.sh releases --only-seeders=00-bedrock,10-server
./dev/docker/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Rebuild the container image after changing Dockerfile:
docker compose -f dev/docker/compose.yml build
```

The workspace must live on a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`), checked automatically by `./dev/install.sh --check`. On hosts without KVM (or L1 VMs without nested virtualization), remove `devices:` in `compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf`.
