# matrixOS Builder AppImage (`dev/appimage/`)

Self-contained desktop AppImage packaging the matrixOS build pipeline inside a
portable **Wails v2 GUI** + **Stage 0 Debian Trixie MicroVM** (QEMU/KVM).

See [docs/designs/appimage-builder.md](../../docs/designs/appimage-builder.md)
for architecture and security design details.

## Features

- **Build**: runs the full matrixOS pipeline inside an isolated Stage 0 Debian
  Trixie MicroVM with persistent btrfs cache and live embedded console.
- **Boot & Test**: non-destructively boots generated `.qcow2`, `.img`,
  `.img.xz`, `.img.gz`, or `.img.bz2` images (transparently unpacking compressed
  images to a temporary sparse file cleaned up on exit) or non-OS USB/EFI
  physical drives using bundled OVMF UEFI firmware and RAM-backed QEMU
  `-snapshot` (`serial`, `graphical`, or `vnc`, optional SSH port forwarding,
  preserving the original image/drive SHA-256 hash; optional persistent writes
  toggle for `.qcow2`/`.img`).
- **Flash USB**: filters strictly to removable USB whole disks (excluding OS
  mounts), unmounts partitions via `udisksctl`, and streams `.img`, `.img.xz`,
  `.img.gz`, or `.img.bz2` via direct write or `pkexec dd` without running
  decompression as root.
- **System Theme**: automatically adapts between dark and light mode via
  `prefers-color-scheme`.

## Screenshots

### Build (Dark Mode)

![Build tab (dark mode)](screenshots/build-dark.png)

### Build (Light Mode)

![Build tab (light mode)](screenshots/build-light.png)

### Boot & Test

![Boot & Test tab](screenshots/boot-test.png)

### Flash USB

![Flash USB tab](screenshots/flash-usb.png)

## Default Paths

When launched inside (or stored under) a matrixOS repository containing a
`.matrixos` marker file, the GUI reuses `vector/lib/config` to load
`conf/matrixos.conf` defaults automatically:

- **Cache Dir**: `<ArtifactsRoot>/appimage/cache` (default `out/appimage/cache`)
- **Output Dir**: `Imager.ImagesDir` (default `out/images`)

When launched standalone outside any repository, defaults fall back to
`~/matrixos/out/appimage/cache` and `~/matrixos/out/images`.

## Requirements (Runtime)

- **Zero host edits**: no `/etc/subuid`/`/etc/subgid`, no `dockerd`, no `sudo`,
  no AppArmor profile, no cgroup delegation required on the host.
- **Recommended**: `/dev/kvm` read/write access (falls back to slow TCG
  emulation if unavailable).
- **GUI**: system WebKitGTK 4.1 (`libwebkit2gtk-4.1-0`) and GTK 3 (present on
  most Linux desktops). Use `--headless` for terminal/CI execution.

## Build the AppImage

```bash
./dev/appimage/build.sh
# Outputs:
#   out/appimage/matrixOS-Builder-x86_64.AppImage
#   out/appimage/matrixOS-Builder-x86_64.AppImage.sha256
```

Use `--output-dir <dir>` to write artifacts somewhere else.

## Test

```bash
# Unit tests (Go + BATS):
./dev/appimage/test.sh

# Include live headless Stage 0 KVM MicroVM check:
./dev/appimage/test.sh --live
```

## Run

```bash
# GUI mode:
./out/appimage/matrixOS-Builder-x86_64.AppImage

# Headless environment check (no display required):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=check

# Headless build with a saved INI config:
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless \
    --action=build \
    --config=/path/to/matrixos-builder.conf \
    --out=/path/to/images
```

Note: existing root (`sudo ./dev/build.sh`), native rootless (`./dev/build.sh`),
and Docker (`./dev/docker/build.sh`) workflows are completely unaffected.
