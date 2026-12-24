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

Reference docs: [dev/docker/README.md](../../../dev/docker/README.md) and [README.md](../../../README.md).

> **Never** read, print, copy, or commit anything under `MATRIXOS_PRIVATE_DIR` (`private/`). Only verify that the directory exists and mount it read-only at `/data/private`.

## Step 1: Host Pre-Flight Checks

Verify host prerequisites before building or running the container:

1. **Docker Compose**:
   ```bash
   docker --version
   docker compose version
   ```
2. **Reflink-capable filesystem for `MATRIXOS_DATA_DIR`** (must be **btrfs**, **XFS** formatted with `reflink=1`, or **bcachefs**):
   ```bash
   stat -f -c '%T' "${MATRIXOS_DATA_DIR}"
   probe="$(mktemp -d "${MATRIXOS_DATA_DIR}/.reflink-check.XXXXXX")" && \
     dd if=/dev/urandom of="${probe}/a" bs=4096 count=1 status=none && \
     cp --reflink=always -- "${probe}/a" "${probe}/b" && \
     rm -rf -- "${probe}"
   ```
   If this fails, stop and ask the user to move `MATRIXOS_DATA_DIR` onto a reflink-capable filesystem.
3. **KVM / Nested Virtualization** (needed when `Imager.ImageTests=true`):
   ```bash
   grep -oE '\b(vmx|svm)\b' /proc/cpuinfo | sort -u
   ls -l /dev/kvm
   ```
   If `vmx`/`svm` or `/dev/kvm` is missing, warn the user that VM smoke tests will fail unless nested virt is enabled (e.g. `kvm_amd.nested=1` on AMD Ryzen or `kvm_intel.nested=1` on Intel with `host-passthrough` / `-cpu host`), or disable tests via `MATRIXOS_IMAGER_TESTS=false` (and remove the `devices:` block in `dev/docker/compose.yml`).
4. **Private signing keys directory**: Confirm `MATRIXOS_PRIVATE_DIR` exists (do **not** inspect its contents).

## Step 2: Gather Build Options Interactively

If the user did not already specify them, ask concisely using `ask_question`:

1. **Host data directory (`MATRIXOS_DATA_DIR`)** on a btrfs/XFS(`reflink=1`)/bcachefs mount.
2. **Private keys repo path (`MATRIXOS_PRIVATE_DIR`)** mounted read-only at `/data/private`.
3. **Git source mode:**
   - `(Recommended) Sync from remote repo (MATRIXOS_GIT_SYNC=true)` — ask which branch (`main` vs `userspace`).
   - `Use existing checkout in ${MATRIXOS_DATA_DIR}/repo (MATRIXOS_GIT_SYNC=false)`.
4. **Build stage:**
   - `Full pipeline (docker compose up / ./dev/build.sh all)`
   - `Seeds only` (e.g. `00-bedrock,10-server`)
   - `Releases only`
   - `Images only` or single `--ref matrixos/amd64/dev/<flavor>`
5. **Optional overrides:** `MATRIXOS_IMAGER_ENCRYPTION` (`true`/`false`), `MATRIXOS_IMAGER_TESTS` (`true`/`false`), `MATRIXOS_SEEDER_PARALLELISM`.

## Step 3: Configure `.env`, Build Image, and Run Container Checks

1. Create and edit `dev/docker/.env` (gitignored):
   ```bash
   cd dev/docker
   cp .env.example .env
   ```
   Set `MATRIXOS_DATA_DIR`, `MATRIXOS_PRIVATE_DIR`, `BUILD_UID=$(id -u)`, `BUILD_GID=$(id -g)`, `MATRIXOS_GIT_BRANCH`, and any optional overrides.
2. Build the container image:
   ```bash
   docker compose build
   ```
3. Run pre-flight checks inside the container:
   ```bash
   docker compose run --rm matrixos-builder ./dev/install.sh --check
   docker compose run --rm matrixos-builder ./vector/vector dev check
   ```
   Note: `entrypoint.sh` sets up `builder.slice`, aligns `/dev/kvm` group access, and drops privileges permanently to unprivileged `builder` via `setpriv --inh-caps=-all` before `exec`ing `./dev/build.sh` or `vector`, so `./dev/install.sh --check` runs automatically as `builder`.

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

All outputs are persisted on the host under `${MATRIXOS_DATA_DIR}`:
- `repo/conf/matrixos.conf.d/99-docker.conf` — auto-generated gitignored override config
- `out/seeder/{chroots,binpkgs,distfiles,downloads,repos,gpg-keys}/`
- `ostree/repo/` — signed OSTree repository
- `out/images/` — `.img.qcow2`, `.img.xz`, `.sha256`, `.asc`, `.packages.txt`, `.pubkey.asc`
- `logs/` — build and VM smoke-test logs

Verify checksums under `${MATRIXOS_DATA_DIR}/out/images/` and check the newest VM log under `${MATRIXOS_DATA_DIR}/logs/` for `TEST_RESULT:0` and `SUCCESS: Tests passed.`

## Troubleshooting

- **Entrypoint fails with `does not support reflinks`:** `MATRIXOS_DATA_DIR` is not on btrfs, XFS (`reflink=1`), or bcachefs. Move it onto a reflink-capable filesystem.
- **No `/dev/kvm` or nested virt error:** Enable `kvm_amd.nested=1` (AMD Ryzen) or `kvm_intel.nested=1` (Intel) with `host-passthrough` / `-cpu host` on the L0 hypervisor, or comment out `devices:` in `dev/docker/compose.yml` and set `MATRIXOS_IMAGER_TESTS=false`.
- **Entrypoint fails with `has uncommitted changes`:** Commit/stash changes inside `${MATRIXOS_DATA_DIR}/repo` or set `MATRIXOS_GIT_SYNC=false`.
- **Cgroup v2 soft limits fallback:** `entrypoint.sh` delegates `/sys/fs/cgroup/builder.slice` (placing the container process in `builder.slice/session.scope`), which `vector/lib/cgroups` uses directly via `tryDirectDelegatedParentCgroup` without systemd. Parallel seeders only fall back to `SEEDER_MAX_PROCS` / `SEEDER_MAX_MEM_GIB` soft limits if `/sys/fs/cgroup` is read-only or lacks the `memory` controller.
- **Permission denied deleting subuid-owned trees on the host:** Use `./vector/vector dev janitor` inside the container, or on the host:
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
