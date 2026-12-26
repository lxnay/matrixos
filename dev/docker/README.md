# matrixOS Rootless Docker Build Environment

Minimal **Debian Trixie slim** container for running the **Seeder -> Releaser -> Imager** pipeline rootless. The repository is mounted directly at `/matrixos`, so all configuration comes from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`).

## Files

- [Dockerfile](Dockerfile) — Single-stage `debian:trixie-slim` image with `golang-go` from `trixie-backports`, packages required for seeding, releasing, imaging, and QEMU/KVM smoke tests, all setuid/setgid regular-file bits stripped, and file-capability `newuidmap`/`newgidmap` (`cap_setuid+ep` / `cap_setgid+ep`).
- [compose.yml](compose.yml) — Non-privileged Compose setup with `cgroup: private`, no `DAC_OVERRIDE`, minimal `cap_add` (`SETUID`/`SETGID`, plus startup-only `CHOWN`, `SETPCAP`, and optional `SYS_ADMIN` for hard cgroup limits — removable for soft worker limits) permanently locked down via `setpriv --inh-caps=-all --bounding-set=-all,+setuid,+setgid`, [seccomp.json](seccomp.json) default-deny allowlist (`SCMP_ACT_ERRNO` / `ENOSYS`), `apparmor=unconfined` + `systempaths=unconfined` (required for unprivileged `unshare` and fresh `/proc` mounts), `/dev/kvm`, and a single `../..:/matrixos` bind mount.
- [seccomp.json](seccomp.json) — Default-deny seccomp allowlist (`SCMP_ACT_ERRNO`, `defaultErrnoRet: 38` / `ENOSYS`) covering `x86_64` (`x86`/`x32`) and `aarch64` (`arm`), allowing glibc/Go/QEMU/rootless-mount syscalls (with `personality` argument-filtered) while blocking everything else in-kernel (`io_uring_*`, `bpf`, `userfaultfd`, `perf_event_open`, `ptrace`, `process_vm_*`, `vmsplice`, `keyctl`, `kexec_*`, `*_module`, `pivot_root`, `sethostname`, NUMA, and clock-adjust/set/quota syscalls).
- [entrypoint.sh](entrypoint.sh) — Matches `builder` UID/GID to the mounted `/matrixos` checkout, delegates private cgroup v2 `builder.slice/session.scope` (moving PID 1 before `chown` so zero `DAC_OVERRIDE` is needed), aligns `/dev/kvm` group access, and drops to `builder` with zero effective/permitted/inheritable caps and `CapBnd` locked to `SETUID`/`SETGID` before `exec`ing the command.
- [build.sh](build.sh) — Thin wrapper around `docker compose run --rm matrixos-builder ./dev/build.sh`.
- [entrypoint_test.bats](entrypoint_test.bats) — BATS unit tests for `entrypoint.sh` cgroup delegation (`_setup_cgroup_delegation`, write-before-`chown`, `chown`-failure `NOTE`), UID/GID resolution (`_resolve_builder_ids`), and `setpriv` `CapBnd` lock.
- [build_test.bats](build_test.bats) — BATS unit tests for `build.sh` argument forwarding, container invocation, `compose.yml` capability scoping, and `seccomp.json` profile validation.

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

For why `dev/docker/` runs rootless natively instead of booting Stage 0 inside Docker (security boundary & L2/L3 nested-virtualization tradeoffs), see [docs/designs/rootless-build.md](../../docs/designs/rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker).
