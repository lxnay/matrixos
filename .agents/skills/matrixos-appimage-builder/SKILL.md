---
name: matrixos-appimage-builder
description: >-
  Run, automate (headless CLI), inspect, build, and test the matrixOS Builder
  AppImage (Wails v2 GUI + Stage 0 Debian Trixie MicroVM). Use when users want
  to run rootless builds without Docker/host prep, use --headless or --attach,
  debug workspace.img caches, or build/verify the AppImage itself.
---

# matrixOS Builder AppImage

The AppImage packages the entire matrixOS build pipeline inside a portable **Stage 0 Debian Trixie MicroVM** using host QEMU/KVM — no `sudo`, `/etc/subuid`, Docker, or reflink host FS required.

## 1. Run GUI or Headless CLI

Launch GUI:
```bash
./matrixOS-Builder-x86_64.AppImage
```

Headless actions (`--action=check|build|clean|clean-chroots|list-chroots|grow-workspace|convert-qcow2|enter|shell`):
```bash
# Check environment and inspect workspace
./matrixOS-Builder-x86_64.AppImage --headless --action=check

# Build from saved INI profile
./matrixOS-Builder-x86_64.AppImage --headless --action=build \
  --config my-profile.conf \
  --out ./out/images \
  --cache ./out/appimage/cache \
  [--local-repo /path/to/matrixos] \
  [--private-keys /path/to/private] \
  [--custom-dir /path/to/profile] \
  [--mem 16 --cpus 8 --disk-gib 300] \
  [--disk-cache=writeback|unsafe] \
  [--seeder-fs-sync] \
  [--no-kvm]

# Selective cleanup
./matrixOS-Builder-x86_64.AppImage --headless --action=clean \
  --clean-targets=chroots,logs \
  [--clean-chroots=bedrock-20261221] \
  [--clean-images=matrixos_amd64_dev_gnome.img.zst]

# Grow sparse workspace.img and expand btrfs online
./matrixOS-Builder-x86_64.AppImage --headless --action=grow-workspace --disk-gib 400

# Convert compressed/raw image to QCOW2 on host
./matrixOS-Builder-x86_64.AppImage --headless --action=convert-qcow2 \
  --image ./out/images/matrixos_amd64_dev_gnome.img.zst \
  [--compress=true] [--overwrite]
```

Interactive shells:
```bash
# When idle: boot Stage 0 into a chroot or bash shell
./matrixOS-Builder-x86_64.AppImage --headless --action=enter --chroot=20-gnome
./matrixOS-Builder-x86_64.AppImage --headless --action=shell

# While a build is running: live-attach over virtconsole socket
./matrixOS-Builder-x86_64.AppImage --attach --cache ./out/appimage/cache --chroot=20-gnome
./matrixOS-Builder-x86_64.AppImage --attach --cache ./out/appimage/cache --stage0
```

## 2. Key Architecture & Gotchas

- **Workspace lives inside `workspace.img`** (sparse btrfs, default `300 GiB`, grow-only). Host `./vector/vector dev enter` **cannot see** Stage 0 chroots — use `--action=enter` or `--attach` (or the GUI **Chroot Shell** / **Stage 0 Shell** buttons).
- **Cache sharing vs signing isolation**: `distfiles` and `downloads` are shared via 9p when present; `binpkgs` is shared only when `private-keys` is set so unsigned builds stay isolated inside `workspace.img`.
- **Graceful stop**: First **Stop** during a build requests a clean Stage 0 shutdown (`SIGTERM` → `syncfs()` → clear `seeder.nosync_dirty_*` → unmount `/workspace`). Click **Force Stop** to terminate QEMU immediately.
- **GUI extras**: Includes **Share Config** (sanitized config copy redacting `EncryptionKey`, URL credentials, and host paths), **Verify** (`.sha256` + detached GPG via temp homedir), collapsible **Install to Disk / Dual-Boot (`vector flash`)** (dry-run preview + host terminal), **Create Skeleton** / `xdg-open` custom-profile buttons, **Generate Keys…** / public-only **Export MOK/KEK Certs…**, collapsed **OSTree Mirror & Deltas** (`Ostree.RemoteUrl`, `GenerateStaticDeltas`, local `ostree refs`), serial console input bar, live build stage bar, `Ctrl+F` log search, disk pre-flight warnings, and unfocused `notify-send` alerts.

## 3. Build, Test & Release the AppImage

```bash
# Build out/appimage/matrixOS-Builder-x86_64.AppImage
./dev/appimage/build.sh

# Verify Go checks, bundle layout, Xvfb UI tests, and live Stage 0 check
go -C dev/appimage/gui vet -tags "desktop,production,webkit2_41" ./...
go -C dev/appimage/gui test -race ./...
./dev/appimage/test.sh --verify-appimage
./dev/appimage/test.sh --ui
./dev/appimage/test.sh --live
```

Releases are published by pushing an `appimage-<version>` git tag. Whenever `dev/appimage/gui/frontend/dist/` changes, recapture screenshots with `./dev/appimage/screenshots.sh` (see `matrixos-appimage-screenshots`).
