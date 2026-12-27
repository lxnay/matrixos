---
name: matrixos-docker-build
description: >-
  End-to-end guide for setting up, verifying, and running rootless matrixOS builds
  (seeds, releases, images, or full pipeline) inside the Debian Trixie slim Docker /
  Docker Compose container under dev/docker/. Use this skill when the user asks to
  build matrixOS in Docker, set up a portable build server container, troubleshoot
  dev/docker/ builds, or run containerized dev/build.sh commands.
---

# matrixOS Rootless Docker Builds

Run the **Seeder -> Releaser -> Imager** pipeline rootless inside [dev/docker/](../../../dev/docker/). All build settings and paths come directly from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`) inside the mounted `/matrixos` checkout.

Reference docs: [dev/docker/README.md](../../../dev/docker/README.md) and [README.md](../../../README.md).

> **Never** read, print, copy, or commit anything under `private/`. Only verify that the directory exists.

## Step 1: Pre-Flight

1. Confirm Docker Compose is installed: `docker --version && docker compose version`.
2. Confirm the repo lives on a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`).
3. Confirm `vmx`/`svm` and `/dev/kvm` if `Imager.ImageTests=true` (otherwise remove `devices:` in `dev/docker/compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf`).
4. Confirm `private/` exists (do not inspect its contents).

## Step 2: Gather Build Stage

If unspecified, ask concisely which stage to run (`all`, `seeds`, `releases`, or `image --ref ...`). No `.env` file is needed.

## Step 3: Build Image & Verify

```bash
cd dev/docker
docker compose build
docker compose run --rm matrixos-builder ./dev/install.sh --check
docker compose run --rm matrixos-builder ./vector/vector dev check
```

The container runs under the default-deny `dev/docker/seccomp.json` allowlist (`SCMP_ACT_ERRNO` / `ENOSYS`) with zero setuid/setgid regular files (file-capability `newuidmap`/`newgidmap`) and no `DAC_OVERRIDE`; `entrypoint.sh` matches `builder` UID/GID to `/matrixos`, delegates private cgroup v2 `builder.slice/session.scope`, aligns `/dev/kvm` group access, and drops to `builder` with zero effective/permitted/inheritable caps and `CapBnd` permanently locked to `SETUID`/`SETGID` via `setpriv --inh-caps=-all --bounding-set=-all,+setuid,+setgid`. Remove `SYS_ADMIN` in `compose.yml` if soft worker limits are acceptable.

## Step 4: Run Builds

```bash
./dev/docker/build.sh
./dev/docker/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
./dev/docker/build.sh releases --only-seeders=00-bedrock,10-server
./dev/docker/build.sh image --ref matrixos/amd64/dev/server --local-ostree
```

Rebuild the container image with `docker compose -f dev/docker/compose.yml build` after changing `dev/docker/Dockerfile`. Outputs stay under the standard repo paths (`out/seeder/`, `ostree/repo/`, `out/images/`, `logs/`).

`./dev/docker/build.sh` automatically inherits `Seeder.MaxMemoryGiB` and `Seeder.MaxCores` from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`) via `vector cfg get` as container-level `mem_limit`/`cpus` caps (`0`/unset = unlimited). Override per run with `MATRIXOS_DOCKER_MEMORY` and `MATRIXOS_DOCKER_CPUS` (e.g., `MATRIXOS_DOCKER_MEMORY=16g MATRIXOS_DOCKER_CPUS=6 ./dev/docker/build.sh`, or `0` to disable).

## Troubleshooting

- **Reflink failure:** Move the checkout onto `btrfs`, `XFS` (`reflink=1`), or `bcachefs`.
- **No `/dev/kvm`:** Enable nested virt (`kvm_amd.nested=1` / `kvm_intel.nested=1` with `host-passthrough`), or remove `devices:` in `dev/docker/compose.yml` and set `Imager.ImageTests=false`.
- **Soft cgroup limits fallback:** Occurs when `SYS_ADMIN` is removed from `compose.yml`, `/sys/fs/cgroup` is read-only or lacks the `memory` controller, or cgroup delegation writes/chown fail (reported as a `NOTE:` by `entrypoint.sh`).
- **Deleting subuid-owned trees on host:** Run `./vector/vector dev janitor` or `unshare --user --map-auto --map-root-user --setgroups=allow -- rm -rf -- <path>`.
- **Validate edits:**
  ```bash
  bash -n dev/docker/entrypoint.sh
  docker compose -f dev/docker/compose.yml config >/dev/null
  bats dev/docker/entrypoint_test.bats dev/docker/build_test.bats
  ```
