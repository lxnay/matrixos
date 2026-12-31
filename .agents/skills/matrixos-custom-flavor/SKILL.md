---
name: matrixos-custom-flavor
description: >-
  End-to-end guide for customizing matrixOS images and flavors: fast
  no-seeding Imager custom profiles (`--custom-dir`), derived seeds built on
  top of existing flavors (00-bedrock, 10-server, 20-gnome, 22-kde), and full
  new OSTree flavors. Covers decision guide, gotchas, file checklist, and
  end-to-end verification.
---

# matrixOS Custom Flavor & Derived Seed Guide

matrixOS stays on **OSTree** (`archive` mode) for atomic upgrades and builds flavors through **Seeder -> Releaser -> Imager**. Use this guide when adding a new desktop/server flavor (like `22-kde`) or layering custom packages onto an existing seed.

Related skills: [matrixos-seeding](../matrixos-seeding/SKILL.md) and [matrixos-docker-build](../matrixos-docker-build/SKILL.md).

> **Note:** Do **not** modify `private/` or run target chroot binaries from host-side code. Always inspect and copy conventions from `build/seeders/22-kde/` and `build/seeders/20-gnome/` before authoring files.

## 1. Decision Guide

| Need | Recommended Approach |
| --- | --- |
| Static/self-contained binaries, scripts, AppImages, themes, fonts, `.desktop` files, systemd units, `/etc` configs, Flatpaks, custom `kargs`, and `hostname` (no Gentoo seeding!) | **Imager Custom Profile (`--custom-dir` / `Imager.CustomDir`)** — see Section 1b and [docs/custom-images.md](../../../docs/custom-images.md). Survives `vector upgrade` and `vector branch`. |
| Multiple first-party boot-level OSTree branches sharing 1 seed (additive `rootfs/`, `services.conf`, `hook.sh`, `Hostname`; no extra seeding!) | **Releaser Multi-Variant Overlay (`release/variants/<name>/`)** — see [docs/release-variants.md](../../../docs/release-variants.md). Supports `unmask`, `--only-variants`/`--skip-variants`, `--variant`, and automatic `image/` base-flavor fallbacks. |
| Quick ad-hoc extra packages on an existing flavor (no new branch) | Set `[Seeder.ExtraPackages]` in `conf/matrixos.conf.d/*.conf` (e.g., `22-kde=app-editors/neovim sys-process/fastfetch`) — injected as `SEEDER_EXTRA_PACKAGES` by `chroots_lib.default_build_everything`. |
| Custom variant layering dynamically linked Gentoo packages tracking rolling `glibc`/soname ABIs on an existing desktop/server (new OSTree branch) | Create a **derived seed** with `SEEDER_DEPENDS="20-gnome"` / `"22-kde"` / `"10-server"` and a higher numeric prefix (e.g., `30-myflavor`), using `preppers_lib.find_latest_parent_chroot_dir`, `preppers_lib.sanity_check_latest_parent`, and `preppers_lib.clone_from_parent`. |
| Full new desktop environment or base flavor (new OSTree branch) | Create a **`00-bedrock`-based flavor** with `SEEDER_DEPENDS="00-bedrock"` (e.g., `22-kde`), its own Portage `make.profile` / `make.conf`, release hook/services, and image configs. |

### 1b. Fast Path: Imager Custom Profile (`--custom-dir`)

When the user does **not** need custom-compiled Gentoo packages, author a declarative directory instead of a new seeder (see [docs/custom-images.md](../../../docs/custom-images.md)):

```text
<profile-dir>/
├── profile.conf    # [Profile]: Hostname, Kargs, FlatpakMode (bundle|firstboot), FlatpakRemoteName, FlatpakRemoteURL
├── usr/            # packed rootlessly via mksquashfs -> <sysroot>/ostree/deploy/<os>/var/lib/extensions/matrixos-custom.raw
├── opt/            # packed in the same matrixos-custom.raw sysext
├── etc/            # merged into deployed <rootfs>/etc (OSTree 3-way merge; writable!)
└── flatpaks.txt    # one app/ref ID per line (# comments allowed)
```

Key gotchas to enforce and communicate to the user:
- **Never include `usr/lib/os-release`** inside `usr/` (breaks `systemd-sysext` matching; rejected fail-fast by `LoadCustomProfile`).
- **Never ship dynamically linked Gentoo libs** inside `usr/`/`opt/` (they go stale when rolling `glibc`/soname ABIs update — steer those to `[Seeder.ExtraPackages]`, a derived seeder, Flatpak, or Distrobox).
- **Do not use `systemd-confext` for `/etc`**: upstream mounts `/etc` read-only by default and breaks `vector` / OSTree 3-way `/etc` merge. `etc/` is merged directly into deployed `/etc`.
- **Flatpak mode**: default `FlatpakMode=bundle` pre-installs into persistent `/var/lib/flatpak` during image build (airgapped/offline ready, needs host `flatpak`); `FlatpakMode=firstboot` writes `/var/lib/matrixos/custom/flatpaks.txt` + `matrixos-custom-flatpaks.service` (smaller image, requires network on first boot). URLs ending in `.flatpakrepo` auto-pass `--from`.
- **Host tools**: `usr/`/`opt/` need `mksquashfs` (`squashfs-tools`) and `systemctl`; `bundle` Flatpaks need `flatpak`.
- **Build & verify**:
  ```bash
  ./vector/vector build image --ref matrixos/amd64/dev/gnome --custom-dir <profile-dir>
  ./vector/vector dev vm -image out/images/matrixos_amd64_dev_gnome-<version>.img -memory 4G -snapshot
  ```
  `vector/tests/vm-suite/main.sh` (`test.custom_profile`) automatically checks `systemd-sysext.service`, `matrixos-custom`, and writable `/etc` when `/var/lib/extensions/matrixos-custom.raw` is present.

## 2. Complete File Checklist (`<NN-name>`, e.g., `22-kde`)

Use `<name>` without the numeric prefix (`kde`) for release, image, and OSTree branch names.

### Seeder (`build/seeders/<NN-name>/`)
- [ ] `params.sh` — sources `build/seeders/common/params_lib.sh`, sets `SEEDER_DEPENDS`, `SEEDER_CHROOT_NAME="<name>-$(params_lib.get_chroot_date)"`, `SEEDER_CHROOTS_DIR`, `PREFERRED_SEEDER_CHROOT_DIR`, and `<name>_params.{find_latest_chroot_dir,find_all_chroot_dirs,find_partial_chroot_dirs}`.
- [ ] `prepper.sh` — sources `build/seeders/lib/preppers_lib.sh`, clones parent chroot via `preppers_lib.find_latest_parent_chroot_dir <parent-seeder>` + `preppers_lib.sanity_check_latest_parent` + `preppers_lib.clone_from_parent` (bedrock-based flavors may also use the `*_bedrock` wrappers), tracks phase completion with `preppers_lib.is_prep_phase_done` / `preppers_lib.touch_done_prep_phase`.
- [ ] `chroot.sh` — sources `build/seeders/lib/chroots_lib.sh`, sets `BUILD_KERNEL_PACKAGES` (`sys-kernel/matrixos-initramfs::matrixos`) and `UPSTREAM_PORTAGE_REPOS` (`steam-overlay`, `guru`, etc.), calls `chroots_lib.setup`, and runs `<name>.*` phase wrappers delegating to `chroots_lib.default_buildenv_bootstrap`, `chroots_lib.default_portage_bootstrap`, `chroots_lib.default_build_everything`, `<name>.tweak_nsswitch`, `<name>.tweak_resolved`, and `chroots_lib.default_clean_temporary_artifacts`. Add `chroots_lib.update_dconf` **only** if the flavor ships `/etc/dconf/db`.
- [ ] `poster.sh` — runs `chroots_lib.default_clean_temporary_artifacts`, `chroots_lib.clean_old_distfiles`, and `chroots_lib.clean_old_binpkgs`.
- [ ] `packages.conf` — flavor package list (one atom per line).
- [ ] `portage/` — **reuse shared config via relative symlinks** into `common/portage/` instead of duplicating files:
  - Top-level (`portage/`): `env -> ../../common/portage/env` and `package.env -> ../../common/portage/package.env` (2 levels up).
  - Subdirectories (`portage/package.*/*`, 3 levels up via `../../../common/portage/`): `package.mask/{gentoo,gentoo-kernel,python}`, `package.accept_keywords/{kernel,linux-firmware,mesa,nvidia,ostree,rocm}`, and shared `package.use/00-{cron,crypto,distrobox,filesystems,fonts,glibc,kernel,llvm,nzxt,pinentry,rust,samba,seeders,zfs}`.
  - Flavor-specific files:
    - `.gitignore` (keep in sync with `dev/appimage/Dockerfile.dockerignore`, e.g., `build/seeders/*/portage/savedconfig/`, enforced by `dev/appimage/build_test.bats`).
    - `make.profile` (symlink to `../../../../../../var/db/repos/gentoo/profiles/default/linux/amd64/23.0/desktop/<de>/systemd`).
    - `make.conf` (`COMMON_FLAGS`, `USE`, `ACCEPT_LICENSE`, `FEATURES="parallel-install"`, `VIDEO_CARDS`, etc. — keep `merge-sync` enabled here for deployed/jailbroken systems; `chroots_lib._seeder_features` handles ephemeral seeder trims).
    - `package.use/00-<name>` (flavor USE flags, display manager, desktop integrations).
    - Desktop overrides in `package.use/` — **do not** symlink `00-nvidia`, `00-pipewire`, or `00-virt` from `common/` on desktop flavors (`20-gnome`, `21-cosmic`, `22-kde`): copy/customize regular files instead (e.g., `22-kde` keeps `00-nvidia` without `-X -tools -wayland`, `00-pipewire` with `flatpak`/`gstreamer`, and `00-virt` with `sys-libs/snapd-glib qt6` and `qemu` GUI/audio flags). Likewise, omit `common/`'s `00-plymouth` in favor of a flavor-local `20-plymouth` (`sys-boot/plymouth -gtk pango`), and maintain `00-steam` as a desktop-only regular file (not in `common/`).
    - `package.accept_keywords/*`, `package.license/*`, `repos.conf/eselect-repo.conf`, `sets/*` as needed.
- [ ] Register `<NN-name>` in BATS tests:
  - [build/seeders/chroot_test.bats](../../../build/seeders/chroot_test.bats)
  - [build/seeders/params_test.bats](../../../build/seeders/params_test.bats)
  - [build/seeders/prepper_test.bats](../../../build/seeders/prepper_test.bats)

### Releaser (`release/`)
- [ ] `release/hooks/matrixos/amd64/<name>.sh` — executable hook run before OSTree commit (sources `release/hooks/matrixos/amd64/common.sh`, configures display manager theme/session, calls `release_common.{check_nvidia_module,check_ryzen_smu_module,list_top_packages,check_leaking_buckets}`).
- [ ] `release/hooks/matrixos/amd64/dev/<name>.sh` → symlink `../<name>.sh`.
- [ ] `release/services/matrixos/amd64/<name>.conf` — systemd `enable`/`disable`/`mask`/`preset-enable` rules and `set-default graphical.target` (or `multi-user.target` for headless flavors).
- [ ] `release/services/matrixos/amd64/dev/<name>.conf` → symlink `../<name>.conf`.

### Imager (`image/`)
- [ ] `image/boot/matrixos/amd64/<name>/{cmdline.conf,grub.cfg,loader.conf}` → symlinks `../common/{cmdline.conf,grub.cfg,loader.conf}` (or custom overrides).
- [ ] `image/boot/matrixos/amd64/dev/<name>` → symlink `../<name>`.
- [ ] `image/hooks/matrixos/amd64/<name>.sh` → symlink `empty.sh` (or custom hook).
- [ ] `image/hooks/matrixos/amd64/dev/<name>.sh` → symlink `../<name>.sh`.
- [ ] `image/tests/matrixos/amd64/<name>/00-smoke.sh` → symlink `../common/00-smoke.sh`.
- [ ] `image/tests/matrixos/amd64/dev/<name>` → symlink `../<name>`.

### VM Smoke Suite (`vector/tests/vm-suite/`)
- [ ] Update [vector/tests/vm-suite/main.sh](../../../vector/tests/vm-suite/main.sh): add `_is_<name>()`, check `NetworkManager` / `graphical.target` / display manager (`gdm`, `sddm`, etc.) in `test.systemctl_status`, and include `_is_<name>` in `test.flatpak` for desktop flavors.
- [ ] Never place host-side `*_test.bats` files inside `vector/tests/vm-suite/` — that directory is packed wholesale into `TESTDATA`.

## 3. Real Gotchas Learned from `22-kde`

1. **Portage USE/slot/profile conflicts:**
   - Profiles differ on defaults — `desktop/plasma/systemd` did not set `qt6` for `media-libs/libmediaart` or `server` for `net-misc/freerdp` (needed by `kde-plasma/krdp` / `plasma-meta[rdp]`). Explicitly pin flavor requirements in `portage/package.use/00-<name>` (e.g., `media-libs/libmediaart -gtk qt6`, `net-misc/freerdp server`).
   - When swapping apps (e.g., Firefox → `www-client/google-chrome`), prune stale app-only USE flags (e.g., `media-libs/libvpx postproc`) and update both `ACCEPT_LICENSE` in `make.conf` and `package.license/`.
2. **Missing `image/boot/` and `image/hooks/` symlinks:**
   - Missing `image/boot/matrixos/amd64/{<name>/,dev/<name>}` or `image/hooks/matrixos/amd64/{<name>.sh,dev/<name>.sh}` only surfaces late in the imaging stage — verify all six symlinks before running a full build.
3. **`dconf update` on non-GNOME DEs:**
   - `chroots_lib.update_dconf` fails on desktop environments with no `/etc/dconf/db` (like `22-kde`). Only add it when `/etc/dconf/db` actually exists.
4. **Display manager theming & systemd units:**
   - Configure DM defaults inside `release/hooks/matrixos/amd64/<name>.sh` by writing files directly (e.g., `/etc/sddm.conf.d/10-wayland.conf` with `[Theme] Current=breeze` and `CursorTheme=breeze_cursors`) — never execute chroot binaries from host-side code.
   - Do **not** `enable` `static` D-Bus/udev-activated units (like `bolt.service`) in `release/services/*.conf`.
   - Any service ordered `After=power-profiles-daemon.service` under `multi-user.target.wants` must also set `After=multi-user.target` to avoid a systemd ordering cycle.
5. **Chroot `/matrixos` dev dir refresh & committed changes:**
   - `Seeder.SetupChrootDirs` removes and re-clones `<chroot>/matrixos` on every seeder run (preventing stale scripts / `ENOENT` on newly added flavors in reused bedrock snapshots).
   - Both `UseLocalGitRepoInsideChroot=true` and AppImage Stage 0's `git fetch` only pick up **committed** changes — commit locally before testing.
6. **Nested-VM smoke test timeouts & hidden logs:**
   - Inside nested VMs (like AppImage Stage 0), [vector/tests/smoke.sh](../../../vector/tests/smoke.sh) automatically detects the hypervisor and applies `-wait_boot=300s -wait_tests=300s -max_run_time=660s` (plus `-memory=2G` when `MemTotal < 16 GiB` and `-cpus=1`/`2` when `nproc <= 6`).
   - `vector/commands/vm.go` uses a `30s` login step timeout (`vmLoginStepTimeout`) for `Password:` and `#` because PAM/`pam_systemd` takes >5s under nested KVM.
   - [image/tests/matrixos/amd64/common/00-smoke.sh](../../../image/tests/matrixos/amd64/common/00-smoke.sh) dumps the last 60 CR-stripped lines of `${LOG_FILE}` to stderr on failure.
7. **`.gitignore` ↔ `Dockerfile.dockerignore` sync:**
   - Whenever adding or modifying any `.gitignore` (such as `build/seeders/<NN-name>/portage/.gitignore`), keep `dev/appimage/Dockerfile.dockerignore` in sync (`dev/appimage/build_test.bats` enforces this).

## 4. End-to-End Verification Loop

1. **Fast host checks:**
   ```bash
   ./dev/test.sh --no-live
   ```
2. **Commit locally** so `UseLocalGitRepoInsideChroot=true` / Stage 0 sees all new files and symlinks.
3. **Seed only the new flavor (plus base if needed):**
   ```bash
   ./vector/vector build seeds --only-seeders=00-bedrock,<NN-name> --verbose
   # Use --force to wipe and rebuild an existing chroot while keeping warm binpkgs
   ./vector/vector build seeds --only-seeders=<NN-name> --force --verbose
   ```
4. **Release:**
   ```bash
   ./vector/vector build releases --only-seeders=<NN-name>
   ```
5. **Build image & run automated smoke test:**
   ```bash
   ./vector/vector build images --local-ostree --only-releases=matrixos/amd64/dev/<name>
   ```
6. **Manual interactive VM boot check (non-destructive snapshot):**
   ```bash
   ./vector/vector dev vm -image out/images/matrixos_amd64_dev_<name>-<version>.img -memory 4G -interactive -snapshot
   ```
   Verify graphical login manager theme/cursor, session startup, audio, networking, Discover/Flatpak, and newly added apps.
