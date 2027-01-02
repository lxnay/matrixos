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
  - **Rollout & rollback**: `Releaser.GenerateStaticDeltas=true` is enabled on `devel` in `c5229f9` for `daily` build soak (before promoting to `main` / weekly `official`).
    - Disable deltas only: `git revert c5229f9`
    - Full revert (soak refinement + deltas + regular-branch lineage): `git revert 18e334f c5229f9 2e2ea81`
  - **First soak-run refinement (`18e334f`, 2027-01-01, `/tmp/build-20261231-230130.log`)**: All 4 existing regular branches (`bedrock`, `server`, `gnome`, `cosmic`) chained cleanly to their own previous commits with ~127–167 MB incremental deltas, while first-ever `kde`/`kde-full` commits generated 9.74 GB of `--empty` LZMA deltas while holding `LockRepo` (~2h stall). Updated `GenerateStaticDelta()` to skip branches without a parent commit (and missing/unreadable parent objects with a warning; no `--empty` deltas) and released `LockRepo` before `GenerateStaticDelta()` when `DeferFinalize` is set (`ParallelRelease` / `Build`).
- [x] **P0.3 — Incremental `--no-traverse` R2 push** (`3e36314`, `1bcd30c`, `b314de5`, `b4da62c`; `dev/cdn_pusher.example.sh`, `dev/cdn_pusher_example_test.bats`, mirrored to `felicia.polsa.me` @ `a312fdd`):
  - Track the last successful push with `${LOCAL_OSTREE_REPO}/.last-r2-push`, created *before* uploading objects/deltas and atomically moved into place *only after* `summary{,.sig}` succeeds.
  - Default weekly pushes upload only files whose `ctime` is newer than `.last-r2-push` (`find -cnewer`) via `rclone copy --files-from-raw --no-traverse` (zero R2 bucket `LIST` calls across 100k+ immutable objects).
  - Auto-run a full GC `rclone sync --delete-during` every 30 days via `.last-r2-full-sync` (override with `MATRIXOS_R2_FULL_SYNC=0|1` or `MATRIXOS_R2_FULL_SYNC_DAYS`).
  - Exclude `.last-r2-push`, `.last-r2-push.*`, and `.last-r2-full-sync` from metadata sync.
- [x] **P0.4 — Update `README.md` and sync stale flavor docs** (`README.md`, `build/README.md`, `AGENTS.md`, `docs/designs/rootless-build.md`):
  - Add **KDE Plasma** (`matrixos/amd64/dev/kde`) and `22-kde` across docs, update AppImage feature bullets, and replace the `bootc` migration invite with OSTree tooling and custom flavor contributions.

### P1 — Clean Customization & Derived Flavors (No `bootc`, Full Rootless Support)

- [x] **P1.1 — Generalize parent-seeder cloning** (`53a9520`; `build/seeders/lib/preppers_lib.sh` + BATS tests):
  - Add `preppers_lib.find_latest_parent_chroot_dir <seeder>` and `preppers_lib.clone_from_parent`, keeping `find_latest_bedrock_chroot_dir` and `rsync_from_bedrock` as thin backwards-compatible wrappers.
  - Lets `30-<custom>` seeds with `SEEDER_DEPENDS="20-gnome"` / `"22-kde"` / `"10-server"` reflink-clone in seconds instead of rebuilding from `00-bedrock`.
- [x] **P1.2 — Imager-level declarative customization surviving `vector upgrade`**:
  - Added optional declarative profile support (`--custom-dir` on `vector build image`/`images`/`flash`, `Imager.CustomDir` in `conf/matrixos.conf`) implemented in `vector/lib/imager/custom.go` (no Gentoo seeding required; pulls prebuilt OSTree branch):
    - `profile.conf` (`[Profile]`): `Hostname`, `Kargs`, `FlatpakMode` (`bundle` default / `firstboot` optional), `FlatpakRemoteName`, `FlatpakRemoteURL`.
    - `usr/` + `opt/` overlays packed rootlessly via `mksquashfs -comp zstd -noappend -all-root` into persistent `<sysroot>/ostree/deploy/<os>/var/lib/extensions/matrixos-custom.raw` (`systemd-sysext` with `ID=matrixos`, `VERSION_ID=_any`, `EXTENSION_RELOAD_MANAGER=1`).
    - `etc/` merged directly into deployed `<rootfs>/etc` (preserving OSTree's native read-write 3-way `/etc` merge instead of read-only `systemd-confext`).
    - `flatpaks.txt` bundled offline into persistent `/var/lib/flatpak` by default (`bundle`), or installed on first boot via idempotent `matrixos-custom-flatpaks.service` (`firstboot`).
    - Enabled `systemd-sysext.service` in `release/services/matrixos/amd64/*.conf` and via host-side `systemctl --root=` (with `SYSTEMCTL_SKIP_SYSV=1`) in Imager; added `squashfs-tools` and `flatpak` to `dev/docker/Dockerfile` and `dev/appimage/Dockerfile` (`stage0-rootfs`).
    - Added `test.custom_profile` to `vector/tests/vm-suite/main.sh` plus comprehensive unit/integration tests.
  - Scope boundary: ideal for self-contained binaries, scripts, units, themes, configs, `kargs`, `hostname`, and Flatpaks; dynamically linked Gentoo packages tracking rolling `glibc`/soname ABIs still belong in a derived Seeder (P1.1), `[Seeder.ExtraPackages]`, or Flatpak/Distrobox.
- [x] **P1.3 — Human docs & agent skill alignment**:
  - Added user guide `docs/custom-images.md`, linked from `README.md` and `build/README.md`, and updated `.agents/skills/matrixos-custom-flavor/SKILL.md` with `--custom-dir` workflow, decision guide, and gotchas.
- [ ] **P1.4 — Upgrade `dev-util/ostree` from `2025.7-r4` to `2026.8`** ([ostree-2026.8-upgrade-plan.md](ostree-2026.8-upgrade-plan.md)):
  - Shrink custom overlay patch stack from **7 → 3** (drop upstreamed `0001`, `0008`, and musl `stdint.h` patch; collapse `systemd-boot` + `0005` into a fresh export of rebased upstream PR `#3359`).
  - Pick up static-delta hardening & perf (`GHSA-7cgc-gp99-6jmm`, `#3679`, `#3695`, `#3554`, `#3724`), client boot/sysroot fixes (`#3687`, `#3688`, `#3690`, `#3583`, `#3716`), staging-dir race fix (`#3725`), and `composefs` prep (`P2.3`).
  - Optionally carry the 4 concurrency fix patches from `lxnay/ostree` (`repo-locking-fixes`) once reviewed.
- [ ] **P1.5 — `matrixos/nether`: Self-Hosted Minimal Container Base & Debian Trixie Replacement**:
  - **Goal**: Replace `debian:trixie-slim` in `dev/docker/Dockerfile` and `dev/appimage/Dockerfile` (`stage0-rootfs`) with our own Gentoo-built minimal matrixOS images published to **GHCR** (`ghcr.io/lxnay/matrixos-nether:{latest,devel}` and `ghcr.io/lxnay/matrixos-builder:{latest,devel}`), using the existing **Seeder → Releaser → Imager** pipeline (no bespoke side-pipeline).
  - **Why not `00-bedrock`**: Measured `matrixos/amd64/dev/bedrock` is **4,659 MiB** uncompressed (vs ~75 MiB `debian:trixie-slim`), dominated by 32/64-bit LLVM+Mesa (`~1.12 GiB` from `abi_x86_32` + `VIDEO_CARDS`), `linux-firmware` (`849 MiB`), GCC/binutils/Python/Perl (`~560 MiB`), QEMU (`358 MiB`), all glibc locales (`345 MiB`), Docker/containerd (`275 MiB`), full hardware kernel modules (`238 MiB`), and GRUB/Plymouth/PipeWire (`~180 MiB`).
  - **Pipeline integration (Seeder → Releaser → Imager)**:
    - **Seeder**: Uses `00-bedrock` as the host build chroot to run `ROOT=/target emerge` with a minimal glibc `make.conf` (`-march=x86-64-v2`, no `abi_x86_32`, no `VIDEO_CARDS`/LLVM/firmware/Python/Perl/GCC/Portage inside target, `C.UTF-8` only, `INSTALL_MASK` stripping docs/man/headers/static libs), producing two clean layers:
      1. `nether` (`~40–60 MiB` uncompressed / `~15–25 MiB` compressed): `glibc`, `busybox`/`coreutils`, `bash`, `ca-certificates`, `openssl`, `curl`, `zstd`, `tar`, `shadow`.
      2. `nether-builder` (on top of `nether`): `app-admin/vector`, our patched `dev-util/ostree-2026.8`, `go`, `btrfs-progs`, `cryptsetup`, `dosfstools`, `e2fsprogs`, `parted`, `gptfdisk`, `squashfs-tools`, `flatpak`, `qemu-system-x86_64`, `mutt`/`msmtp`, `systemd` tools.
    - **Releaser**: Publishes `nether` (and `nether-builder`) as standard OSTree refs (`matrixos/amd64/dev/nether`, etc.).
    - **Imager + CDN hook**: Builds canonical image(s) and, via an imager/pusher hook, packs OCI container artifacts and pushes `:latest` (weekly) / `:devel` (daily) to **`ghcr.io/lxnay/...`** using a GitHub `write:packages` PAT stored in `private/` (no separate GHCR account registration needed beyond existing GitHub account).
    - **AppImage Stage 0**: Switches `stage0-rootfs` to `FROM ghcr.io/lxnay/matrixos-builder` + a tiny virtio-only `matrixos-nether-kernel` (~15–20 MiB vs Debian's ~110 MiB generic kernel), shrinking the AppImage from ~327 MiB toward ~180–220 MiB. Keep `gui-builder` on Debian for now (glibc ABI floor for Ubuntu 24.04 / Debian 12–13 hosts); revisit moving `gui-builder` to `nether` (with an older pinned glibc) once the rest is settled.
  - **Package manager note**: Do **not** adopt Alpine's `apk` (musl-coupled or requires rebuilding a parallel `.apk` ecosystem). If `nether` later wants tiny binary package installs, use Gentoo's pure-C **`qmerge`** (`app-portage/portage-utils`, ~500 KB, zero Python) directly against our existing `.gpkg.tar` binpkgs on R2.

### P2 — Optional / Future Enhancements

- [x] **P2.1 — Releaser multi-variant overlays (1 Seed → N OSTree Branches)**:
  - Implemented under `Releaser.VariantsDir` (default `release/variants/<variant-name>/`, ignored when absent): `variant.conf` (`[Variant]` with `BaseSeeder` and optional `Hostname`), plus optional additive `rootfs/`, `services.conf` (now also supporting `unmask` before `enable`), and executable `hook.sh` (with `BASE_REF` and `VARIANT_NAME`).
  - Reuses extracted canonical helpers (`filesystems.MergeDirIntoRoot`, `filesystems.WriteConfinedFile`, `validation.ValidateHostname`, `ostree.BranchShortname`, `ostree.ReplaceBranchShortname`).
  - Isolated `<chroot>--<variant>.ostree_rootfs` staging dirs work automatically with existing cleaners; CLI adds `--only-variants`/`--skip-variants` (`vector build releases`) and `--variant` (`vector build release`); Imager falls back to base flavor `image/{boot,hooks,tests}/` configs automatically when variant overrides are absent.
  - Documented in `docs/release-variants.md` with unit and real-binary `ostree`/`systemctl --root=` integration tests.
- [ ] **P2.2 — Static-delta-only R2 experiment**:
  - After P0.1–P0.3 soak on `felicia`, optionally benchmark omitting loose `*.filez` from R2 (retaining `deltas/`, `refs/`, `config`, `*.commit`, `*.commitmeta`, `summary{,.sig}`) if R2 storage cost warrants it.
- [ ] **P2.3 — Signed UKIs (`ukify`) + native `libostree` `composefs` + `fs-verity`**:
  - Full cryptographic chain of trust from UEFI SecureBoot → signed UKI → verified EROFS/`composefs` rootfs using native `libostree` without `bootc`.
  - Requires bundling `erofs`/`overlay` in initramfs, enabling `composefs` in `dev-util/ostree`, and updating `vector jailbreak` (`cloneToSysroot`) to materialize via `ostree checkout` instead of `cpio`.
- [ ] **P2.4 — Audit 32-bit (`abi_x86_32`) & GPU stack placement in `00-bedrock`**:
  - Valve's Linux Steam client moved to 64-bit and modern Proton uses WoW64 for 32-bit Windows titles, **but** Valve still marks 64-bit-only hosts unsupported for native 32-bit Linux games and 32-bit host GL/Vulkan driver paths (unless Steam runs via Flatpak, which bundles its own 32-bit Freedesktop GL runtime).
  - Evaluate moving `abi_x86_32` and desktop `VIDEO_CARDS`/`VIDEO_USE` out of `00-bedrock` (saving ~1.1 GiB of 32/64-bit LLVM + Mesa + ICU in `00-bedrock` and `10-server`), or dropping `abi_x86_32` globally if desktop flavors switch to Steam Flatpak.
