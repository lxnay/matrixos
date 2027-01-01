# `dev-util/ostree` Upgrade Plan: `2025.7-r4` → `2026.8`

## Status

Planned (`P1.4` in [ostree-evolution-plan.md](ostree-evolution-plan.md), added 2027-01-01).

## Why Upgrade Now

1. **Static-delta hardening & performance** (directly relevant with `Releaser.GenerateStaticDeltas=true`):
   - Security: 100 MiB LZMA decoder memory cap (`GHSA-7cgc-gp99-6jmm`, without the reverted 512 MiB cap from `2026.3`), untrusted superblock parsing (`#3679`), superblock commit match verification (`#3695`), bspatch offset/length and checksum/xattr/mode bounds checks (`#3647`, `#3648`, `#3655`), untrusted detached commit metadata parsing (`#3700`), `curl` header buffer bounds (`#3662`).
   - Performance: zero-copy bspatch output (`#3554`, `#3669`, FUSE fix `#3683`) and scratch-delta preference when cheaper than object pulls (`#3724`).
2. **Client boot & `sysroot` reliability**:
   - Reject newlines in BLS loader entries (`2026.7`, `#3687`), validate collection IDs (`#3688`), preserve extension BLS keys across staged deployments (`#3570`), preserve boot counters when cloning (`#3719`), quote GRUB2 titles (`#3702`).
   - Fix `kargs` crash on quoted `/proc/cmdline` values (`#3583`).
   - `systemd-gpt-auto-generator` & `soft-reboot`: finalize through `boot_fd` (`#3690`), skip `boot.mount` when `/etc/fstab` lists `/boot` (`#3654`), mount ordering for `/var`, `/sysroot`, `/boot` (`#3571`, `#3716`), and report why `ostree-finalize-staged.service` fails (`#3722`).
3. **`composefs` readiness (for `P2.3`)**:
   - Create `/run/systemd/volatile-root` in `prepare-root` (`#3608`), tolerate existing `/run/ostree` (`#3673`) and `/sysroot.tmp` (`#3660`), strict OpenSSL `EVP_DigestVerify` check (`#3665`, `#3677`).
4. **Repo / build-server fixes**:
   - Fix `tmp/staging-XXXXXX` creation race (`#3725`, `v2026.8`), `min-free-space` accounting for duplicate and reflinked objects (`#3614`, `#3615`), `checkout` GVariant leak (`#3595`), `prune` payload-link null termination (`#3713`).
5. **Smaller custom patch stack**: **7 patches → 3 patches**.

## Overlay Patch Accounting (`~/repos/matrixos-overlay/dev-util/ostree/`)

| Current patch (`ostree-2025.7-r4.ebuild`) | Status in `v2026.8` | Action |
| --- | --- | --- |
| `0001-status-Include-deployment-origin-refspec-as-refspec-.patch` | Merged in `v2026.1` (PR `#3569`) | **Drop** |
| `0008-boot-dracut-use-systemdsystemunitdir-instead-of-syst.patch` | Merged in `v2026.1` (PR `#3572`) | **Drop** |
| `ostree-2025.6-include-stdint-musl.patch` | Merged in `v2026.8` (PR `#3710`) | **Drop** |
| `ostree-2025.7-systemd-boot-support.patch` + `0005-swap_bootloader-add-a-fallback-to-regular-rename-whe.patch` | Upstream PR `#3359` still OPEN, rebased cleanly on `main` (2026-11-24, `MERGEABLE`) with `ENOENT` first-deploy fallback, VFAT `chown` fix, and `loader.old` recovery | **Collapse into 1 fresh export of PR `#3359`** |
| `ostree-2023.3-dont-force-clang-introspection.patch` | Gentoo build hygiene | **Keep** (rebase if needed) |
| `ostree-2024.8-Werror.patch` | Gentoo build hygiene | **Keep** (rebase if needed) |

*Optional follow-up*: carry the 4 concurrency fix patches from `lxnay/ostree` (`repo-locking-fixes`) until merged upstream (`static-delta` shared lock, `.summary.lock`, `.config.lock`, `.gpg-sign.lock`).

## Ebuild & Portage Checklist

1. Copy `ostree-2025.7-r4.ebuild` → `ostree-2026.8.ebuild` in `~/repos/matrixos-overlay/dev-util/ostree/`.
2. Refresh `files/` with the single exported PR `#3359` patchset; drop the 3 upstreamed patches and `0005-*`.
3. Update `PATCHES=(...)` in `ostree-2026.8.ebuild`; leave `composefs` disabled until `P2.3`.
4. Check `IUSE` / `econfargs` against `v2026.8` `configure.ac` and regenerate `Manifest`.
5. Confirm `KEYWORDS="amd64 ..."` in `ostree-2026.8.ebuild` (note: `build/seeders/common/portage/package.accept_keywords/ostree` currently only holds `sys-boot/grub*` entries, not `dev-util/ostree`).

## Behavioral Changes to Watch

- **`min-free-space` default**: changed to `min(3%, 1GB)` in `2026.5` (`#3640`).
- **`ostree prune` default**: keeps recent unreferenced commits (`#3658`) — expect slightly more retained unreferenced objects until expiry.
- **Boot finalization**: now operates via `boot_fd` (`#3690`) instead of `/boot` path.
- **PR `#3359` update**: introduces `exchange_loader_dirs()`, VFAT ownership skip, and `loader.old` recovery; confirm both first deploy and atomic swap on VFAT `/boot`.

## Verification & Rollback Plan

1. Build `00-bedrock` + one desktop seed (`20-gnome` or `22-kde`) with `dev-util/ostree-2026.8`.
2. Run `vector build releases` (with `Releaser.GenerateStaticDeltas=true`) and confirm delta generation + `summary` signing + `ostree admin status --json` (`refspec` field present).
3. Build and boot-test **both** a `systemd-boot` (VFAT `/boot`) image and a `grub` image via `vector build image` + `vector dev vm`, exercising:
   - First-ever deployment boot.
   - Live `vector upgrade` from a `2025.7-r4` image commit (and rollback via `ostree admin switch` / boot menu).
4. **Rollback**: restore `ostree-2025.7-r4.ebuild` / mask `>=dev-util/ostree-2026.8`, rebuild `00-bedrock` + dependent seeds, and re-release.
