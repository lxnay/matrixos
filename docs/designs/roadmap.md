# matrixOS Master Roadmap (Single Source of Truth)

*Last updated: 2027-01-02*

This document is the single canonical roadmap tracking all matrixOS architecture decisions, completed milestones, and open workstreams. It supersedes the earlier separate `ostree-evolution-plan.md`, `ostree-2026.8-upgrade-plan.md`, and `appimage-gui-backlog.md` files.

---

## Architecture North Star

matrixOS stays on **OSTree `archive` repositories** (no `bootc` / OCI OS-image migration):

- **Native Gentoo Seeder**: Keeps `build/seeders/` (`make.profile`, global `USE` flags, circular dependency breaking, shared `binpkgs`/`distfiles`, phase-level `--resume`, `nosync-chroot`, cgroup v2 worker caps, and read-only `private/` bind mounts).
- **Rootless userspace Imager**: Keeps unprivileged GPT + FAT32 ESP + `/boot` + Btrfs `/` + offline LUKS2 image assembly (`vector/lib/imager/pack.go`) working natively, in Docker, and in Stage 0 AppImage.
- **Single signing chain**: Existing GPG commit/image signing + UEFI SecureBoot `db`/`KEK` chain without a second Cosign/Sigstore trust stack.
- **Rich `vector` UX & free cross-flavor dedup**: Portage package diffs, 3-way `/etc` diffs, `--update-bootloader` (`sbverify`), `readwrite`, `branch pin/unpin`, `jailbreak`, and automatic SHA256 dedup across `bedrock`, `server`, `gnome`, `cosmic`, `kde`, and variants.
- **Kernel readiness for future `composefs` + `fs-verity`**: `~/repos/matrixos-kernel/matrixos/configs/amd64.config` already enables `CONFIG_BTRFS_FS=y`, `CONFIG_FS_VERITY=y`, `CONFIG_OVERLAY_FS=m`, and `CONFIG_EROFS_FS=m`.

---

## At-a-Glance Workstream Status

| ID | Workstream | Priority | Status |
| --- | --- | --- | --- |
| **P0.1–P0.4** | Regular-branch lineage, chunked static deltas, incremental R2 push, KDE & docs sync | P0 | **Done** |
| **P1.1–P1.3** | Parent-seeder cloning, Imager `--custom-dir` profiles, human docs & agent skill sync | P1 | **Done** |
| **P2.1** | Releaser multi-variant overlays (`1 seed -> N OSTree branches`) | P2 | **Done** |
| **GUI `#1–#15`** | matrixOS Builder AppImage GUI backlog (flash, variants, tweaks, session, search, share, verify, keygen) | P1 | **Done** (`#7`, `#10` dropped) |
| **Skills & Ops** | Skill static lint (`dev/skills_test.bats`), standalone `dev/skill-eval/` microVM judge harness, build summary emails, `--force`, `subdaily` cadence, Releaser `/matrixos/.git` & doc trims | P1 | **Done** |
| **P1.4** | `dev-util/ostree` `2025.7-r4` → `2026.8` soak, `felicia` host upgrade & upstream PRs (`#3737`, `#3738`, `#3739`) | **P1** | **In Progress (Soaking)** |
| **P1.5** | `matrixos/nether` minimal glibc container base & self-hosted Docker / Stage 0 Debian Trixie replacement | **P1** | **Planned** |
| **P2.2** | Static-delta-only R2 experiment (optional) | P2 | **Open** |
| **P2.3** | Signed UKIs (`ukify`) + native `libostree` `composefs` + `fs-verity` | P2 | **Open** |
| **P2.4** | Audit 32-bit (`abi_x86_32`) & GPU stack placement in `00-bedrock` (Steam 64-bit / Flatpak) | P2 | **Open** |

---

## Active & Open Workstreams

### P1.4 — `dev-util/ostree` Upgrade (`2025.7-r4` → `2026.8`) & Upstream PRs

- **Current state**:
  - `ostree-2026.8.ebuild` (from `lxnay/ostree` `matrixos-2026.8` branch) is committed & pushed in `~/repos/matrixos-overlay` (`3672fc1`) and passed a full nightly daily build (`build-20270101-230303.log`, all 5 VM smoke tests green).
  - Upstream PRs on `ostreedev/ostree` are `OPEN`: `#3737` (README matrixOS entry), `#3738` (serialize concurrent summary/config/GPG updates), `#3739` (shared repo lock during static-delta generation).
- **Remaining tasks**:
  - [ ] Run live `vector upgrade` verification from a `2025.7-r4` image commit to `2026.8` on **both** `grub` and `systemd-boot` (VFAT `/boot`) images, including rollback via `ostree admin switch` / boot menu.
  - [ ] Upgrade `felicia` build server host to `dev-util/ostree-2026.8` after weekly soak.
  - [ ] Track upstream PRs `#3737`, `#3738`, `#3739` and drop carried locking patches once merged.
- **Why `2026.8` matters**:
  - Static-delta security & perf: 100 MiB LZMA decoder cap (`GHSA-7cgc-gp99-6jmm`), superblock/bspatch/detached-metadata hardening (`#3679`, `#3695`, `#3647`, `#3648`, `#3655`, `#3700`, `#3662`), zero-copy bspatch (`#3554`, `#3669`, `#3683`), scratch-delta preference (`#3724`).
  - Client boot & `sysroot`: BLS newline/collection/extension fixes (`#3687`, `#3688`, `#3570`, `#3719`, `#3702`), quoted `kargs` fix (`#3583`), `boot_fd` finalization & mount ordering (`#3690`, `#3654`, `#3571`, `#3716`, `#3722`).
  - Repo / `composefs` readiness: `tmp/staging-XXXXXX` race fix (`#3725`), `min-free-space` reflink accounting (`#3614`, `#3615`), `prepare-root` `composefs` prep (`#3608`, `#3673`, `#3660`, `#3665`, `#3677`).
- **Overlay patch accounting (`7 → 3` upstream/Gentoo patches + PR `#3359` & locking patches in fork)**:
  - Dropped upstreamed: `0001` (`#3569`), `0008` (`#3572`), musl `stdint.h` (`#3710`), and old `0005` fallback (subsumed by rebased PR `#3359`).
  - Kept: Gentoo build hygiene patches (`dont-force-clang-introspection`, `Werror`) + rebased `systemd-boot` PR `#3359` + our 4 locking commits.
- **Behavioral changes to watch**: `min-free-space` default `min(3%, 1GB)` (`#3640`), `ostree prune` keeps recent unreferenced commits (`#3658`), `boot_fd` finalization (`#3690`), PR `#3359` `exchange_loader_dirs()` on VFAT `/boot`.
- **Rollback**: Restore `ostree-2025.7-r4.ebuild` / mask `>=dev-util/ostree-2026.8`, rebuild `00-bedrock` + dependent seeds, and re-release.

---

### P1.5 — `matrixos/nether`: Self-Hosted Minimal Container Base & Debian Trixie Replacement

- **Goal**: Replace `debian:trixie-slim` in `dev/docker/Dockerfile` and `dev/appimage/Dockerfile` (`stage0-rootfs`) with self-hosted Gentoo-built minimal matrixOS images published to **GHCR** (`ghcr.io/lxnay/matrixos-nether:{latest,devel}` and `ghcr.io/lxnay/matrixos-builder:{latest,devel}`), reusing the existing **Seeder → Releaser → Imager** pipeline (no bespoke side-pipeline).
- **Why not trim `00-bedrock`** (empirically measured from `ostree/repo` on 2027-01-02):
  - `matrixos/amd64/dev/bedrock` is **4,659 MiB** uncompressed (~62× `debian:trixie-slim` ~75 MiB): 32/64-bit LLVM + Mesa + ICU + Samba (`~1.12 GiB` from `abi_x86_32` + `VIDEO_CARDS`), `linux-firmware` (`849 MiB`), GCC/binutils/Python/Perl (`~560 MiB`), QEMU (`358 MiB`), all glibc locales (`345 MiB`), Docker/containerd (`275 MiB`), full hardware kernel modules (`238 MiB`), GRUB/Plymouth/PipeWire (`~180 MiB`). `00-bedrock` is intentionally a real-hardware bootable base; `nether` should be built cleanly from minimal runtime packages instead.
- **Pipeline design (Seeder → Releaser → Imager)**:
  1. **Seeder**: Uses `00-bedrock` as the host build chroot to run `ROOT=/target emerge` with a minimal glibc `make.conf` (`-march=x86-64-v2`, no `abi_x86_32`, no `VIDEO_CARDS`/LLVM/firmware/GCC/Portage/Python/Perl inside target, `C.UTF-8` only, `INSTALL_MASK` stripping docs/man/info/headers/static libs), producing two clean layers:
     - **`nether`** (~40–60 MiB uncompressed / ~15–25 MiB compressed, on par with `debian:trixie-slim`): `glibc`, `busybox`/`coreutils`, `bash`, `ca-certificates`, `openssl`, `curl`, `zstd`, `tar`, `shadow`.
     - **`nether-builder`** (on top of `nether`): `app-admin/vector`, our patched `dev-util/ostree-2026.8`, `go`, `btrfs-progs`, `cryptsetup`, `dosfstools`, `e2fsprogs`, `parted`, `gptfdisk`, `squashfs-tools`, `flatpak`, `qemu-system-x86_64`, `mutt`/`msmtp`, `systemd` tools.
  2. **Releaser**: Commits `nether` (and `nether-builder`) as standard OSTree refs (`matrixos/amd64/dev/nether`, etc.).
  3. **Imager + publishing hook**: Builds canonical image(s) and, via an opt-in imager/CDN hook (**default-off in `conf/matrixos.conf`** so out-of-the-box builds from `matrixos-private-example`'s `make.sh` work without GHCR credentials; enabled on `felicia` via gitignored `conf/matrixos.conf.d/*.conf` for both daily and official runs), packs OCI artifacts and pushes `:latest` (weekly) / `:devel` (daily) to **`ghcr.io/lxnay/...`** using a GitHub `write:packages` PAT stored in `private/ghcr/ghcr.env` (see `matrixos-private-example`).
  4. **Docker & AppImage Stage 0 migration**:
     - `dev/docker/compose.yml` consumes `ghcr.io/lxnay/matrixos-builder:latest` directly (eliminating duplicated `apt` installs and aligning host/Docker/Stage 0 on the exact same patched `ostree-2026.8` + `vector`).
     - `dev/appimage/Dockerfile` switches `stage0-rootfs` to `FROM ghcr.io/lxnay/matrixos-builder:latest` + a tiny virtio-only `matrixos-nether-kernel` (~15–20 MiB vs Debian's ~110 MiB generic `linux-image-amd64`), cutting AppImage size from ~327 MiB toward ~180–220 MiB.
- **Explicit boundaries & future options**:
  - **Keep `gui-builder` on Debian for now** (stable older glibc ABI floor so `matrixos-builder-gui` runs on Ubuntu 24.04 / Debian 12–13 hosts); revisit moving `gui-builder` to `nether` (with an older pinned glibc) once the rest is settled.
  - **Stick to `glibc` (no `musl` / Alpine `apk`)**: Avoids `systemd`/OSTree/Flatpak/QEMU musl breakage and avoids maintaining a parallel `.apk` build ecosystem. If `nether` later needs tiny binary package installs, adopt Gentoo's pure-C **`qmerge`** (`app-portage/portage-utils`, ~500 KB, zero Python) directly against our existing `.gpkg.tar` binpkgs on R2.
- **Checklist**:
  - [ ] Add `nether` + `nether-builder` seeder/release definitions (`-march=x86-64-v2`, `ROOT=` install).
  - [ ] Add OCI tarball export + GHCR push hook reading `private/ghcr/ghcr.env`.
  - [ ] Add virtio-only `matrixos-nether-kernel` config/ebuild for Stage 0.
  - [ ] Switch `dev/docker/` and `dev/appimage/Dockerfile` (`stage0-rootfs`) to `ghcr.io/lxnay/matrixos-builder`.

---

### P2.2 — Static-Delta-Only R2 Experiment (Optional)

- [ ] After P0.1–P0.3 soak on `felicia`, benchmark omitting loose `*.filez` from R2 (retaining `deltas/`, `refs/`, `config`, `*.commit`, `*.commitmeta`, `summary{,.sig}`) if R2 storage costs warrant it.

---

### P2.3 — Signed UKIs (`ukify`) + Native `libostree` `composefs` + `fs-verity` (Optional)

- [ ] Bundle `erofs`/`overlay` in initramfs, enable `composefs` in `dev-util/ostree`, sign UKIs with SecureBoot `db` key, and update `vector jailbreak` (`cloneToSysroot`) to materialize via `ostree checkout` instead of `cpio`.

---

### P2.4 — Audit 32-bit (`abi_x86_32`) & GPU Stack Placement in `00-bedrock` (Optional)

- **Context**: Valve's Linux Steam client moved to 64-bit and modern Proton uses WoW64 for 32-bit Windows games, **but** Valve still marks 64-bit-only hosts unsupported for native 32-bit Linux games and 32-bit host GL/Vulkan driver paths (unless Steam runs via Flatpak, which ships its own 32-bit Freedesktop GL runtime).
- [ ] Evaluate moving `abi_x86_32` and desktop `VIDEO_CARDS`/`VIDEO_USE` out of `00-bedrock` into desktop seeders (saving ~1.1 GiB of 32/64-bit LLVM + Mesa + ICU in `00-bedrock` and `10-server`), or dropping `abi_x86_32` globally if desktop flavors switch to Steam Flatpak.

---

## Completed Milestones (Archive)

### P0 — Reliability, R2 Push Speed & Static Deltas
- [x] **P0.1 + P0.2** (`2e2ea81`, `c5229f9`, `18e334f`, `df696d8`): Fixed regular-branch parent lineage (`ParentRev` chains to own previous commit instead of `-full`), switched static deltas to chunked 64 MB files (`--if-not-exists`, skip `--empty` on first-ever commits, unlock repo before delta generation, suppress rollsum stderr noise), enabled `Releaser.GenerateStaticDeltas=true` and verified in nightly builds.
  - *Rollback reference*: disable deltas only via `git revert c5229f9`; full revert via `git revert 18e334f c5229f9 2e2ea81`.
- [x] **P0.3** (`3e36314..b4da62c` + `felicia.polsa.me` `a312fdd`): Incremental `-cnewer` + `--no-traverse` R2 push with `.last-r2-push` stamp and automatic 30-day full GC sync (`.last-r2-full-sync`).
- [x] **P0.4** (`7f0ea9b`, `56da689`): Synced `22-kde` Plasma flavor, AppImage features, and OSTree docs across `README.md`, `build/README.md`, `AGENTS.md`, and `docs/designs/rootless-build.md`.

### P1.1–P1.3 & P2.1 — Customization & Multi-Variant Overlays
- [x] **P1.1** (`53a9520`): Generalized `preppers_lib.find_latest_parent_chroot_dir` & `clone_from_parent` for fast derived seeds (`30-<custom>`).
- [x] **P1.2** (`90d581c`, `15192f8`): Declarative Imager custom profiles (`--custom-dir` / `Imager.CustomDir`: `profile.conf`, `usr/`/`opt/` `systemd-sysext`, read-write `etc/` merge, offline/firstboot Flatpaks) surviving `vector upgrade` and branch switches.
- [x] **P1.3** (`543d65f`): Added `docs/custom-images.md` and aligned `.agents/skills/matrixos-custom-flavor/SKILL.md`.
- [x] **P2.1** (`26fb9c1`, `0535d63`, `ad02bab`): Multi-variant Releaser overlays (`release/variants/<name>/`: `1 seed -> N OSTree branches`, `--only-variants`/`--skip-variants`, `docs/release-variants.md`).

### AppImage Builder GUI Backlog (`#1`–`#15`)
- [x] **`#1`** `Images only` remote OSTree pull & ref filtering (`2cad13c`)
- [x] **`#2`** OSTree mirror/delta & read-only `ostree refs` inspect controls (`f513b0d`, `c505383`)
- [x] **`#3`** Graceful Stage 0 `Stop` preserving `--resume` seeders (`9b2b906`, `bee118f`)
- [x] **`#4`** Interactive serial console stdin in `Boot & Test` (`c505383`)
- [x] **`#5`** Session persistence & lossless INI round-trip (`4172750`)
- [x] **`#6`** Custom profile skeleton & external editor (`xdg-open`) (`f513b0d`, `c505383`)
- [x] **`#8`** Live build progress & stage indicator (`c505383`)
- [x] **`#9`** Console log search (`Ctrl+F`) & error jump across all 4 consoles (`c505383`)
- [x] **`#11`** Resource & disk pre-flight guardrails (`2ed2e5a`, `c505383`)
- [x] **`#12`** Multi-image SHA-256 & GPG verification UX (`2ed2e5a`, `c505383`)
- [x] **`#13`** Key generation launcher & public-only SecureBoot MOK/KEK cert export (`f513b0d`, `c505383`, `f41760d`)
- [x] **`#14`** Post-build desktop notifications (`c505383`)
- [x] **`#15`** Sanitized Share Config INI export (`a8c3c7e`, `a5e0b4c`)
- [x] **GUI `vector flash`** install/dual-boot launcher & dry-run preview (`f513b0d`, `c505383`)
- [x] ~~**`#7`** Headless/GUI parity for Boot & Flash~~ & ~~**`#10`** Variant management in GUI~~ *(dropped 2027-01-01)*

### Skills, Build Server & Core Polish
- [x] **Cloudflare R2 one-shot setup & skills suite** (`381acb4`, `5e20b6f`, `3aad3ca`): `dev/setup-r2.sh`, 5 new agent skills, static skill lint (`dev/skills_test.bats`), `AGENTS.md` Rule 9.
- [x] **Standalone microVM Agent Skill Judge Harness** (`5603d8e`): Self-contained, forkable `dev/skill-eval/` (`go 1.27.0` stdlib, tracked-only `git archive` isolation, loopback allowlist proxy, unprivileged `evaluser`, isolated host judge; run on-demand only to conserve LLM tokens).
- [x] **Build-server ops & cleanup** (`1bd0e66`, `a91bec2`, `b88b483`, `5c388e6`, `3e1ac5a`, `0fd356e`, `665390d`): PEP 552 `.pyc` normalization, `vector build all --force`, `SEEDER_DATE_CADENCE=subdaily` + cadence-aware prioritization, structured build & timing email summaries, canonical `filesystems.TryAcquireFileLock` (`LOCK_UN` before `Close()`), and Releaser `/matrixos/.git` + non-man doc/dev metadata stripping.
