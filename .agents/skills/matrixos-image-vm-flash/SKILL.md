---
name: matrixos-image-vm-flash
description: >-
  Build bootable matrixOS images, test them in QEMU/OVMF VMs, flash them to
  USB/internal disks (including dual-boot ESP preservation), and run first-boot
  setupOS using vector build image|images, vector dev vm, vector flash, and
  vector setupOS. Use when creating, booting, testing, or installing images.
---

# matrixOS Images, VM Testing & Flashing

## 1. Build Images (`vector build image` / `images`)

Single branch (or custom profile):
```bash
./vector/vector build image \
  --ref matrixos/amd64/dev/gnome \
  [--local-ostree] \
  [--custom-dir /path/to/profile]
```

Multiple branches (default skips `*-full` branches):
```bash
./vector/vector build images \
  [--local-ostree] \
  [--include-full-branches] \
  [--only-releases gnome,cosmic] \
  [--skip-releases bedrock] \
  [--custom-dir /path/to/profile]
```

Key `[Imager]` settings in `conf/matrixos.conf` (or `conf/matrixos.conf.d/*.conf`):
- `Bootloader`: `systemd-boot` (default) or `grub`.
- `BootFilesystemType`: `vfat` (default, works with both) or `btrfs` (**GRUB only** — rejected with `systemd-boot`).
- `ImageSize`: e.g. `32G` (sparse; auto-grows on first boot).
- `CreateQcow2`: `true`/`false` (default `false`; compress/convert later in AppImage or `qemu-img`).
- `ImageTests`: `true`/`false` (runs automated VM smoke tests when `Productionize=true`).
- `Encryption` / `EncryptionKey`: `true`/`false`; passphrase literal or path to a key file (preferred).

## 2. Test in QEMU/OVMF (`vector dev vm`)

```bash
./vector/vector dev vm \
  --image out/images/matrixos_amd64_dev_gnome-DATE.img \
  [--memory 4G] [--cpus 4] \
  [--graphical] [--display sdl|gtk] [--gpuaccel] [--venus] [--audio] \
  [--ssh_port 2222] [--extra_disk] [--luks_key <pass-or-file>] \
  [--snapshot] [--interactive] [--wait_boot 120s] [--wait_tests 120s]
```

Use `--snapshot` to discard disk writes in RAM and preserve the image checksum.

## 3. Install / Flash to Disk (`vector flash`)

> **WARNING:** Flashing wipes target partitions/disks. Always preview with `--dry-run` first.

Requires `root`. Supports whole-disk install or partition-level dual-boot:
```bash
# Preview whole-disk install
sudo vector flash --dry-run --install-device /dev/sdX

# Non-interactive whole-disk install with custom profile
sudo vector flash --batch --install-device /dev/sdX --custom-dir /path/to/profile

# Dual-boot (preserves existing ESP; wipes boot and root!)
sudo vector flash \
  --efi-device-path /dev/nvme0n1p1 \
  --boot-device-path /dev/nvme0n1p5 \
  --root-device-path /dev/nvme0n1p6
```

Direct partition/device imaging is also available on `vector build image` via `--install-device` and `--{efi,boot,root}-device-path` (requires `root`).

Standard GPT layout (for manual partitioning):
1. **ESP**: type `ef00`, GUID `C12A7328-F81F-11D2-BA4B-00A0C93EC93B`
2. **`/boot`**: type `ea00`, GUID `BC13C2FF-59E6-4262-A352-B275FD6F7172`
3. **`/`**: type `8304`, GUID `4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709`

## 4. First-Boot Setup (`vector setupOS`)

- Default credentials (change immediately before connecting to a network): `root:matrix`, `matrix:matrix`, LUKS (if encrypted): `MatrixOS2026Enc`.
- **Log in directly as `root`** (not via `sudo`) and run:
  ```bash
  vector setupOS
  ```
- Non-interactive flags: `--username`, `--locale`, `--keymap`, `--timezone`, `--hostname`, `--skip-encryption`, `--skip-passwords`.
