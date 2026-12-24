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

Use this workflow to run the full **Seeder -> Releaser -> Imager** pipeline rootless inside the **Debian Trixie slim** container under [dev/docker/](../../../dev/docker/).

The repository root is mounted directly at `/matrixos`, so **all build settings and paths come strictly from `conf/matrixos.conf` (and `conf/matrixos.conf.d/*.conf`)**.

Reference docs: [dev/docker/README.md](../../../dev/docker/README.md) and [README.md](../../../README.md).

> **Never** read, print, copy, or commit anything under `private/`. Only verify that the directory exists.

## Step 1: Host Pre-Flight Checks

Verify host prerequisites before building or running the container:

1. **Docker Compose**:
   ```bash
   docker --version
   docker compose version
   ```
2. **Reflink-capable filesystem for the repo checkout** (must be **btrfs**, **XFS** formatted with `reflink=1`, or **bcachefs**):
   ```bash
   stat -f -c '%T' .
   probe="$(mktemp -d ./.reflink-check.XXXXXX)" && \
     dd if=/dev/urandom of="${probe}/a" bs=4096 count=1 status=none && \
     cp --reflink=always -- "${probe}/a" "${probe}/b" && \
     rm -rf -- "${probe}"
   ```
   If this fails, stop and ask the user to move the checkout onto a reflink-capable filesystem.
3. **KVM / Nested Virtualization** (needed when `Imager.ImageTests=true` in `conf/matrixos.conf`):
   ```bash
   grep -oE '\b(vmx|svm)\b' /proc/cpuinfo | sort -u
   ls -l /dev/kvm
   ```
   If `vmx`/`svm` or `/dev/kvm` is missing, warn the user that VM smoke tests will fail unless nested virt is enabled (e.g. `kvm_amd.nested=1` on AMD Ryzen or `kvm_intel.nested=1` on Intel with `host-passthrough` / `-cpu host`), or set `Imager.ImageTests=false` in `conf/matrixos.conf` (or a drop-in under `conf/matrixos.conf.d/`) and remove the `devices:` block in `dev/docker/compose.yml`.
4. **Private signing keys directory**: Confirm `private/` exists (do **not** inspect its contents).

## Step 2: Gather Build Options Interactively

If the user did not already specify them, ask concisely using `ask_question`:

1. **Build stage:**
   - `Full pipeline (docker compose up / ./dev/build.sh all)`
   - `Seeds only` (e.g. `00-bedrock,10-server`)
   - `Releases only`
   - `Images only` or single `--ref matrixos/amd64/dev/<flavor>`
2. **Optional `dev/docker/.env` settings:** `BUILD_UID`/`BUILD_GID` (to match host user) and `MATRIXOS_GIT_PULL` (`false` for local dev, `true` for auto-pull on a clean build server).

## Step 3: Optional `.env`, Build Image, and Run Container Checks

1. Optionally create `dev/docker/.env` (gitignored) to match host UID/GID:
   ```bash
   cd dev/docker
   cp .env.example .env
   ```
2. Build the container image:
   ```bash
   docker compose build
   ```
3. Run pre-flight checks inside the container:
   ```bash
   docker compose run --rm matrixos-builder ./dev/install.sh --check
   docker compose run --rm matrixos-builder ./vector/vector dev check
   ```
   Note: `entrypoint.sh` delegates `builder.slice/session.scope`, aligns `/dev/kvm` group access, and drops privileges permanently to unprivileged `builder` via `setpriv --inh-caps=-all` before `exec`ing `./dev/build.sh` or `vector`, so `./dev/install.sh --check` runs automatically as `builder`.

## Step 4: Run Builds via `dev/build.sh`

```bash
# Individual stages:
docker compose run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
docker compose run --rm matrixos-builder ./dev/build.sh releases --only-seeders=00-bedrock,10-server
docker compose run --rm matrixos-builder ./dev/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Or full default pipeline (./dev/build.sh all):
docker compose up
```

## Step 5: Post-Build Verification

All outputs stay in the standard repo directories configured by `conf/matrixos.conf`:
- `out/seeder/{chroots,binpkgs,distfiles,downloads,repos,gpg-keys}/`
- `ostree/repo/` — signed OSTree repository
- `out/images/` — `.img.qcow2`, `.img.xz`, `.sha256`, `.asc`, `.packages.txt`, `.pubkey.asc`
- `logs/` — build and VM smoke-test logs

Verify checksums under `out/images/` and check the newest VM log under `logs/` for `TEST_RESULT:0` and `SUCCESS: Tests passed.`

## Troubleshooting

- **Entrypoint fails with `does not support reflinks`:** The repo filesystem is not btrfs, XFS (`reflink=1`), or bcachefs. Move the repo onto a reflink-capable filesystem.
- **No `/dev/kvm` or nested virt error:** Enable `kvm_amd.nested=1` (AMD Ryzen) or `kvm_intel.nested=1` (Intel) with `host-passthrough` / `-cpu host` on the L0 hypervisor, or comment out `devices:` in `dev/docker/compose.yml` and set `Imager.ImageTests=false` in `conf/matrixos.conf` / `conf/matrixos.conf.d/`.
- **Entrypoint fails with `has uncommitted changes`:** Commit/stash changes or set `MATRIXOS_GIT_PULL=false` in `dev/docker/.env`.
- **Cgroup v2 soft limits fallback:** `entrypoint.sh` delegates `/sys/fs/cgroup/builder.slice` (placing the container process in `builder.slice/session.scope`), which `vector/lib/cgroups` uses directly via `tryDirectDelegatedParentCgroup` without systemd. Parallel seeders only fall back to `SEEDER_MAX_PROCS` / `SEEDER_MAX_MEM_GIB` soft limits if `/sys/fs/cgroup` is read-only or lacks the `memory` controller.
- **Permission denied deleting subuid-owned trees on the host:** Use `./vector/vector dev janitor`, or on the host:
  ```bash
  unshare --user --map-auto --map-root-user --setgroups=allow -- rm -rf -- <path>
  ```
- **Validate Compose/seccomp/entrypoint changes:**
  ```bash
  bash -n dev/docker/entrypoint.sh
  python3 -m json.tool dev/docker/seccomp.json >/dev/null
  docker compose -f dev/docker/compose.yml config >/dev/null
  bats dev/docker/entrypoint_test.bats
  ```
