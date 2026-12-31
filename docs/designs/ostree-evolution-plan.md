# OSTree Evolution & Customization Master Plan

## Status

Active roadmap (decided 2026-12-31).

## Architecture Decision: Stay on OSTree Archive (No `bootc` / OCI Migration)

After evaluating migrating matrixOS from OSTree `archive` repositories to OCI/`bootc`, matrixOS is **staying on OSTree**.

### Why Staying on OSTree Wins for matrixOS

- **Gentoo Seeder stays native**: `build/seeders/` already solves Gentoo-specific requirements (`make.profile`, global `USE` flags, circular dependencies, shared `binpkgs`/`distfiles`, phase-level `--resume`, `nosync-chroot` with crash-safe dirty markers, cgroup v2 worker limits, and read-only `private/` bind mounts). Rewriting into `Containerfile`s would lose these capabilities.
- **Rootless userspace Imager stays intact**: `vector/lib/imager/pack.go` builds GPT + FAT32 ESP + `/boot` + Btrfs `/` + offline LUKS2 disk images completely unprivileged without loop mounts, enabling native rootless builds, the hardened non-privileged `dev/docker/Dockerfile`, and the Stage 0 AppImage (`dev/appimage/Dockerfile`). `bootc install to-disk` and `bootc-image-builder` require root/`--privileged` and have weaker dual-boot/LUKS2 ergonomics.
- **Single signing ecosystem**: Keeps the existing GPG commit/image signing key and UEFI SecureBoot `db`/`KEK` chain without adding a second Cosign/Sigstore + `/etc/containers/policy.json` trust layer.
- **Rich `vector` client UX remains clean**: Pre-deploy Portage package diffs (`vector/lib/ostree/packages.go`), 3-way `/etc` diffs (`vector/lib/ostree/etc_diff.go`), `--update-bootloader` with `sbverify`, `readwrite [--permanent]`, `branch pin/unpin`, and `jailbreak`.
- **Cross-flavor deduplication is free**: OSTree's SHA256 content-addressed store automatically deduplicates unchanged files across `bedrock`, `server`, `gnome`, `cosmic`, `kde`, and derived seeds—no `chunkah` layer tuning required.

### Kernel Readiness for Future Sealed Rootfs (`composefs` / `fs-verity`)

`~/repos/matrixos-kernel/matrixos/configs/amd64.config` already enables the required filesystem features for native `libostree` `composefs` + `fs-verity` (without needing `bootc`):

- `CONFIG_BTRFS_FS=y` (`CONFIG_BTRFS_FS_POSIX_ACL=y`)
- `CONFIG_FS_VERITY=y` (`# CONFIG_FS_VERITY_BUILTIN_SIGNATURES is not set`)
- `CONFIG_OVERLAY_FS=m` (`CONFIG_OVERLAY_FS_REDIRECT_ALWAYS_FOLLOW=y`)
- `CONFIG_EROFS_FS=m` (with `XATTR`, `POSIX_ACL`, `SECURITY`, `BACKED_BY_FILE`, `ZIP`, `LZMA`, `DEFLATE`, `ZSTD`, `ACCEL`)

### Note on Weekly ~1.x GB `vector upgrade` Pulls

OSTree already skips unchanged files by SHA256 hash. A ~1.x GB weekly `20-gnome` pull reflects actual changed binaries (kernel, Mesa, GNOME/browser updates, etc.). What static deltas fix is **HTTP request fan-out and reliability**: turning thousands of individual `.filez` GET requests against R2 into ~15–20 resumable 64 MB chunk GETs—while fixing branch lineage repairs `ostree log`, `--depth=5` pruning, and `ref^` delta generation.

---

## Prioritized Roadmap

### P0 — Immediate: Reliability, R2 Push Speed, Rollback-Safe Static Deltas

- [x] **P0.1 + P0.2 (single revertible commit `2e2ea81`)**:
  - **Regular-branch parent lineage** (`vector/lib/releaser/release.go`): Stop setting `ParentRev = fullRev` on the stripped/regular branch commit so `r.ref` chains to its own previous release instead of `<ref>-full`. Keep `ParentBranch` in the commit body for provenance. Cross-branch SHA256 deduplication with `-full` remains automatic.
  - **Chunked static deltas** (`vector/lib/ostree/repo.go`): Remove `--inline` from `GenerateStaticDelta()` so `--max-chunk-size=64` actually emits separate 64 MB chunk files (`superblock`, `0`, `1`, …) instead of a monolithic multi-GB `superblock` that caused the Feb 2026 `felicia`/R2 issues. Add `--if-not-exists` for idempotent retries.
  - **Safe opt-in rollout**: Keep `Releaser.GenerateStaticDeltas=false` in `conf/matrixos.conf` so production/default behavior is unchanged until validated on `felicia` via local override (`conf/matrixos.conf.d/99-local.conf`).
  - **Tests**: Unit assertions on `GenerateStaticDelta()` flags and a real local-HTTP integration test (`ostree pull --require-static-deltas`) verifying chunked part files and v1 → v2 delta pull under `ostree 2025.7`.
  - **Rollback**: Flip `GenerateStaticDeltas=false` and/or `git revert 2e2ea81`.
- [x] **P0.3 — Incremental `--no-traverse` R2 push** (`3e36314` + `-cnewer`/guard hardening; `dev/cdn_pusher.example.sh`, `dev/cdn_pusher_example_test.bats`):
  - Track the last successful push with `${LOCAL_OSTREE_REPO}/.last-r2-push`, created *before* uploading objects/deltas and atomically moved into place *only after* `summary{,.sig}` succeeds.
  - Default weekly pushes upload only files whose `ctime` is newer than `.last-r2-push` (`find -cnewer`) via `rclone copy --files-from-raw --no-traverse` (zero R2 bucket `LIST` calls across 100k+ immutable objects).
  - Support `MATRIXOS_R2_FULL_SYNC=1` (and first-time runs with no stamp file) for periodic GC `rclone sync --delete-during`.
  - Exclude `.last-r2-push` and `.last-r2-push.*` from metadata sync.
  - Mirror the updated logic to the private `~/repos/felicia.polsa.me/bin/matrixos-push.sh` pusher (external repo, updated separately).
- [x] **P0.4 — Update `README.md` and sync stale flavor docs** (`README.md`, `build/README.md`, `AGENTS.md`, `docs/designs/rootless-build.md`):
  - Add **KDE Plasma** (`matrixos/amd64/dev/kde`) and `22-kde` across docs, update AppImage feature bullets, and replace the `bootc` migration invite with OSTree tooling and custom flavor contributions.

### P1 — Clean Customization & Derived Flavors (No `bootc`, Full Rootless Support)

- [ ] **P1.1 — Generalize parent-seeder cloning** (`build/seeders/lib/preppers_lib.sh` + BATS tests):
  - Add `preppers_lib.find_latest_parent_chroot_dir <seeder>` and `preppers_lib.clone_from_parent`, keeping `find_latest_bedrock_chroot_dir` and `rsync_from_bedrock` as thin backwards-compatible wrappers.
  - Lets `30-<custom>` seeds with `SEEDER_DEPENDS="20-gnome"` / `"22-kde"` / `"10-server"` reflink-clone in seconds instead of rebuilding from `00-bedrock`.
- [ ] **P1.2 — Imager-level declarative customization surviving `vector upgrade`**:
  - Add an optional declarative profile hook in `vector/lib/imager/` (no Gentoo seeding required; pulls prebuilt OSTree branch and builds an image):
    - `usr/` overlay packed rootlessly via `mksquashfs` into `/var/lib/extensions/matrixos-custom.raw` (`systemd-sysext`).
    - `etc/` overlay packed into `/var/lib/confexts/matrixos-custom.raw` (`systemd-confext`).
    - `flatpaks.txt` installed cleanly via Flatpak preinstall declaration / first-boot oneshot.
    - Enable `systemd-sysext.service` / `systemd-confext.service`.
  - Because `/var` persists across `vector upgrade` and `vector branch switch`, these customizations survive upgrades without hacks to `ostree`.
  - Scope boundary: ideal for self-contained binaries, scripts, units, themes, configs, and Flatpaks; dynamically linked Gentoo packages tracking rolling `glibc`/soname ABIs still belong in a derived Seeder or Flatpak/Distrobox.
  - Verify end-to-end in `vector dev vm` across a simulated upgrade.
- [ ] **P1.3 — Agent skill alignment**:
  - `.agents/skills/matrixos-custom-flavor/SKILL.md` and `.agents/skills/matrixos-seeding/SKILL.md` were added in commit `d5c726b`. Cross-check and update them once P1.1 and P1.2 land.

### P2 — Optional / Future Enhancements

- [ ] **P2.1 — Releaser multi-variant overlays (1 Seed → N OSTree Branches)**:
  - Build only if multiple first-party boot-level personas emerge (`gnome-htpc`, `server-k3s`, `server-nas`) where a `BaseSeeder` + additive `rootfs/` + additive `services.conf` + fallback `image/` configs avoids duplicating seeders.
- [ ] **P2.2 — Static-delta-only R2 experiment**:
  - After P0.1–P0.3 soak on `felicia`, optionally benchmark omitting loose `*.filez` from R2 (retaining `deltas/`, `refs/`, `config`, `*.commit`, `*.commitmeta`, `summary{,.sig}`) if R2 storage cost warrants it.
- [ ] **P2.3 — Signed UKIs (`ukify`) + native `libostree` `composefs` + `fs-verity`**:
  - Full cryptographic chain of trust from UEFI SecureBoot → signed UKI → verified EROFS/`composefs` rootfs using native `libostree` without `bootc`.
  - Requires bundling `erofs`/`overlay` in initramfs, enabling `composefs` in `dev-util/ostree`, and updating `vector jailbreak` (`cloneToSysroot`) to materialize via `ostree checkout` instead of `cpio`.
