# matrixOS Rootless Docker Build Environment

Minimal **Debian Trixie slim** container for running the **Seeder -> Releaser -> Imager** pipeline rootless. The repository is mounted directly at `/matrixos`, so all configuration comes from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`).

## Files

- [Dockerfile](Dockerfile) — Single-stage `debian:trixie-slim` image with `golang-go` from `trixie-backports`, packages required for seeding, releasing, imaging, build-result mail (`mutt`, `msmtp-mta`), and QEMU/KVM smoke tests, all setuid/setgid regular-file bits stripped, and file-capability `newuidmap`/`newgidmap` (`cap_setuid+ep` / `cap_setgid+ep`).
- [compose.yml](compose.yml) — Non-privileged Compose setup with `cgroup: private`, optional `mem_limit`/`cpus` driven by `MATRIXOS_DOCKER_MEMORY`/`MATRIXOS_DOCKER_CPUS` (default `0` = unlimited), no `DAC_OVERRIDE`, minimal `cap_add` (`SETUID`/`SETGID`, plus startup-only `CHOWN`, `SETPCAP`, and optional `SYS_ADMIN` for hard cgroup limits — removable for soft worker limits) permanently locked down via `setpriv --inh-caps=-all --bounding-set=-all,+setuid,+setgid`, [seccomp.json](seccomp.json) default-deny allowlist (`SCMP_ACT_ERRNO` / `ENOSYS`), `apparmor=unconfined` + `systempaths=unconfined` (required for unprivileged `unshare` and fresh `/proc` mounts), `/dev/kvm`, and a single `../..:/matrixos` bind mount.
- [seccomp-overlay.json](seccomp-overlay.json) — Tiny delta over the SHA-256-pinned upstream `moby/profiles` `seccomp/default.json` (`add` rootless mount/namespace syscalls, `remove` high-risk defaults, `dropCapConditionalRules: true`, `ENOSYS` fallback).
- [genseccomp/](genseccomp/main.go) — Deterministic generator (Go stdlib only) that fetches or reads a pinned Moby `default.json`, verifies its SHA-256, strips capability-conditional rules (so startup-only `SYS_ADMIN` never unlocks `bpf`/`setns`/`perf_event_open`/etc.) and any extra-rule entries named in `overlay.add`/`overlay.remove` (such as Moby's `clone`/`clone3` rules), merges [seccomp-overlay.json](seccomp-overlay.json), and writes [seccomp.json](seccomp.json). Supports `--base <path>` and `--check`.
- [seccomp.json](seccomp.json) — Default-deny allowlist (`SCMP_ACT_ERRNO`, `defaultErrnoRet: 38` / `ENOSYS`) committed for offline/hermetic `docker compose` runs. Inherits Moby's `archMap`, `personality`, and `socket`/`socketpair` AF filters while adding rootless mount/namespace syscalls and dropping capability-conditional rules.
- [entrypoint.sh](entrypoint.sh) — Matches `builder` UID/GID to the mounted `/matrixos` checkout, delegates private cgroup v2 `builder.slice/session.scope` (moving PID 1 before `chown` so zero `DAC_OVERRIDE` is needed), aligns `/dev/kvm` group access, and drops to `builder` with zero effective/permitted/inheritable caps and `CapBnd` locked to `SETUID`/`SETGID` before `exec`ing the command.
- [build.sh](build.sh) — Thin wrapper around `docker compose run --rm matrixos-builder ./dev/build.sh` that resolves `Seeder.MaxMemoryGiB` and `Seeder.MaxCores` via `vector cfg get`, exports `MATRIXOS_DOCKER_MEMORY`/`MATRIXOS_DOCKER_CPUS`, and supports optional `MATRIXOS_DOCKER_COMPOSE_EXTRA`, `MATRIXOS_SKIP_BUILD_WARNING`, and `MATRIXOS_ENABLE_SEND_MAIL`.
- [entrypoint_test.bats](entrypoint_test.bats) — BATS unit tests for `entrypoint.sh` cgroup delegation (`_setup_cgroup_delegation`, write-before-`chown`, `chown`-failure `NOTE`), UID/GID resolution (`_resolve_builder_ids`), and `setpriv` `CapBnd` lock.
- [build_test.bats](build_test.bats) — BATS unit tests for `build.sh` argument forwarding, resource-limit inheritance (`Seeder.MaxMemoryGiB`/`Seeder.MaxCores` via `vector cfg get`), `MATRIXOS_DOCKER_COMPOSE_EXTRA` and env-var forwarding, container invocation, and `compose.yml` seccomp/`mem_limit`/`cpus` wiring (`seccomp.json`, `compose.yml` capability policy, and `genseccomp` merge/`--check`/SHA-256 tests live in [genseccomp/main_test.go](genseccomp/main_test.go)).

## Usage

From the repository root, use [build.sh](build.sh):

```bash
./dev/docker/build.sh
./dev/docker/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
./dev/docker/build.sh releases --only-seeders=00-bedrock,10-server
./dev/docker/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Rebuild the container image after changing Dockerfile:
docker compose -f dev/docker/compose.yml build

# Regenerate or verify seccomp.json from the pinned Moby default.json + overlay:
go run ./dev/docker/genseccomp
go run ./dev/docker/genseccomp --check
```

The workspace must live on a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`), checked automatically by `./dev/install.sh --check`. On hosts without KVM (or L1 VMs without nested virtualization), remove `devices:` in `compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf`.

## Resource Limits

[build.sh](build.sh) automatically inherits `Seeder.MaxMemoryGiB` and `Seeder.MaxCores` from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`) via `vector cfg get` and passes them to [compose.yml](compose.yml) as container-level limits:

- `Seeder.MaxMemoryGiB` → `MATRIXOS_DOCKER_MEMORY=<N>g` (`mem_limit`)
- `Seeder.MaxCores` → `MATRIXOS_DOCKER_CPUS=<N>` (`cpus`)
- Unset, `0`, or negative values in `conf/matrixos.conf` (normalized to `0` by `vector cfg get`) stay unlimited (omitted by Docker Compose). Direct env overrides should pass `0` or empty to disable.

This enforces the configured caps on the whole container — even when `SYS_ADMIN` is removed from `compose.yml` and worker cgroup delegation falls back to soft limits. Override per run with environment variables (set `0` to disable an inherited limit):

```bash
MATRIXOS_DOCKER_MEMORY=16g MATRIXOS_DOCKER_CPUS=6 ./dev/docker/build.sh seeds
MATRIXOS_DOCKER_MEMORY=0 MATRIXOS_DOCKER_CPUS=0 ./dev/docker/build.sh
```

Note: invoking `docker compose -f dev/docker/compose.yml run ...` directly does **not** run `build.sh`, so pass `MATRIXOS_DOCKER_MEMORY`/`MATRIXOS_DOCKER_CPUS` explicitly if you want container-level limits without `build.sh`.

For why `dev/docker/` runs rootless natively instead of booting Stage 0 inside Docker (security boundary & L2/L3 nested-virtualization tradeoffs), see [docs/designs/rootless-build.md](../../docs/designs/rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker).

## Optional Overrides

- `MATRIXOS_DOCKER_COMPOSE_EXTRA=/path/to/compose.extra.yml` — Append a local Compose override file (for example to mount `/etc/msmtprc`). Fails if missing, not a regular file, or unreadable. Use absolute paths for bind mounts inside the override (Compose resolves relative paths against `dev/docker/`).
- `MATRIXOS_SKIP_BUILD_WARNING=1` — Skip the 5-second warning printed by `dev/build.sh`.
- `MATRIXOS_ENABLE_SEND_MAIL=1` — Do not pass `--disable-send-mail` to `vector build all` (uses `mutt` + `msmtp-mta`). Mounted `/etc/msmtprc` must be readable by `builder` (setgid is stripped on `/usr/bin/msmtp` and `DAC_OVERRIDE` is dropped). Pass `--mail-user=<addr>` (or configure `mutt`), since `mutt` expands bare `root` to `root@<container-id>` and `msmtp` `aliases` only matches addresses without `@`.
