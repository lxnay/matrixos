# Rootless Imager Design

Status: Implemented & Verified (Phase 3; unified single-path in Phase 4)  
Date: 2026-12-23  
Related: [rootless-seeding.md](rootless-seeding.md), [rootless-releases.md](rootless-releases.md)

## Goal

Enable `vector build image` and `vector build images` (in `ModeCreateImageFile`,
the default disk-image build path) to run completely without host root
privileges — eliminating `losetup`, `mount(2)`, `partprobe`, `udevadm`, and
`dm-crypt` — while preserving:

- Multi-UID/GID ownership, `setuid`/`setgid`/sticky bits, hardlinks, and
  20-byte v2 `security.capability` xattrs inside the btrfs root filesystem.
- Identical GPT layout, partition type GUIDs, auto-grow bit (bit 59), UUIDs,
  labels, and kernel cmdline arguments as the privileged path.
- Both `systemd-boot` and `grub` bootloaders (with SecureBoot signed binaries
  and shim).
- Both `vfat` and `btrfs` boot partitions.
- Optional LUKS2 root encryption via rootless `cryptsetup reencrypt --encrypt`.
- Real QEMU/KVM smoke testing (`vector dev vm`), QCOW2 conversion, compression,
  SHA256 checksums, and GPG signing.

## Unified Userspace Pipeline (`ModeCreateImageFile`)

When building disk images (`.img` files), `ImageCommand.Run()` and
`ImagesCommand.Run()` re-exec into the A1 multi-UID user namespace via the
shared `ensureInUserNS` helper from Phase 2 (`unshare --user --map-auto
--map-root-user --setgroups=allow -- <os.Executable()> <os.Args[1:]...>`).

Because the userspace path requires no loop devices or kernel mounts, it runs
identically whether invoked as an unprivileged user or as `root` (keeping a
single image-file code path).

### 1. Partition Table & Pre-Generated UUIDs

1. `CreateImage` allocates the sparse `.img` file.
2. `partitionImageFile` generates RFC 4122 UUIDv4s (`efiPartUUID`,
   `bootPartUUID`, `rootPartUUID`, `rootFsUUID`, optional `luksUUID`) and
   FAT32 volume IDs (`efiVolID`/`efiFsUUID`, `bootVolID`/`bootFsUUID`).
3. `sgdisk` partitions `imagePath` directly with explicit `-u` PARTUUIDs,
   partition type GUIDs, and `-A 3:set:59` (auto-grow) — zero `losetup` or
   `partprobe`.
4. `sfdisk -J <imagePath>` returns exact sector size and partition byte
   offsets/sizes, validated for positivity and non-overlapping ascending order.

### 2. Plain-Directory Staging Inside Userns

`stageRoot` (`out/mounts/rootfs-*`), `stageRoot/efi`, and `stageRoot/boot` are
plain directories inside the A1 user namespace:

- `ostree.Deploy(stageRoot, bootArgs)` deploys bare-mode OSTree directly into
  `stageRoot`, preserving `4755 0:0`, `2755 0:42`, hardlinks, and v2
  `security.capability` xattrs.
- `SetupBootloaderConfig`, `SetupPasswords`, `InstallBootloader`,
  `SetupVmtestConfig`, `InstallSecurebootCerts`, `InstallMemtest`,
  `SetupHooks`, `ExtractPackageList`, `ExtractReleaseVersion`, and
  `ostree.PostCopy` operate directly on `stageRoot`, `stageRoot/boot`, and
  `stageRoot/efi`.
- `PrepareBootloaderConfig`, `GenerateKernelBootArgs`, and `GrubBootloader.BootArgs`
  read the pre-generated UUIDs/PARTUUIDs from `imageLayout` instead of querying
  `/dev/disk/by-*`.

### 3. Pure-Go Bootloader File Installation

Both `bootctl install` and `grub-install` refuse to operate on non-FAT plain
directories. Each bootloader installs its EFI and support files directly in Go
(single unified implementation for both `ModeCreateImageFile` and
`ModeFlashToDevice`):

- **systemd-boot** (single unified implementation for both image-file and
  `ModeFlashToDevice`): creates `EFI/systemd`, `<RelativeEfiBootPath>`,
  `EFI/Linux`, `loader/entries`, and `<boot>/EFI/Linux`; copies
  `systemd-bootx64.efi.signed` (fallback `systemd-bootx64.efi`) to both
  `EFI/systemd/systemd-bootx64.efi` and `BOOTX64.EFI`; copies IA32 binaries if
  present; generates a 32-byte `crypto/rand` `loader/random-seed` (`0600`).
- **GRUB** (single unified implementation for both image-file and
  `ModeFlashToDevice`): copies `grub-x86_64.efi.signed` (fallback
  `grub-x86_64.efi`) to `GRUBX64.EFI`, copies `<rootfs>/usr/share/shim`
  (providing `BOOTX64.EFI`, `mmx64.efi`, `fbx64.efi`), and copies `unicode.pf2`
  and `x86_64-efi` modules when present.

The legacy `bootctl`/`grub-install` chroot branches, `imager/rootfs.go`,
`IMAGER_{EFI,BOOT}_{MOUNT,ROOT}`, and `filesystems/loop.go` have been removed.

### 4. Userspace Partition Packing & Sparse Splicing

`packImagePartitions()` moves `stageRoot/efi` and `stageRoot/boot` into a
tracked sibling temp dir (`packDir/{efi,boot}`) and recreates empty
`stageRoot/{efi,boot}` mountpoint directories (`0755`):

- **EFI (p1, FAT32)**:
  - `mergeCaseInsensitiveDir` merges case-colliding directories (e.g.,
    `efi/BOOT` + `EFI/systemd` -> `EFI/{BOOT,systemd}`) and fails loudly if
    two regular files collide case-insensitively.
  - `mkfs.vfat -F 32 -n ME<date> -i <efiVolID>` formats `part1.img`.
  - `mcopy -i part1.img -s -p -Q <entries...> ::/` (with `MTOOLS_SKIP_CHECK=1`)
    populates all files including dotfiles.
  - `writeSparsePartition` copies only `SEEK_DATA` extents into `imagePath` at
    `p1.offsetBytes` (falling back to full copy if `SEEK_DATA` is unsupported),
    then removes `part1.img`.
- **BOOT (p2, `vfat` or `btrfs`)**:
  - `vfat`: `normalizeOstreeBootForVfat` promotes `loader -> loader.1` to a real
    `loader` directory (rejecting path traversal), removes `boot -> .`, verifies
    zero symlinks remain, merges case-colliding directories, formats with
    `mkfs.vfat`, populates with `mcopy`, splices sparsely, removes `part2.img`.
  - `btrfs`: `mkfs.btrfs -q -f -L MB<date> -U <bootFsUUID> --rootdir packDir/boot part2.img`,
    splices sparsely, removes `part2.img`.
- **ROOT (p3, `btrfs`, optional rootless LUKS2)**:
  - Unencrypted: `mkfs.btrfs -q -f -L MR<date> -U <rootFsUUID> --compress zstd:6 --rootdir stageRoot part3.img`.
  - Encrypted (`Imager.Encryption=true`): shrinks `part3_plain.img` via
    `mkfs.btrfs --rootdir ... --shrink`, computes the compact 4 KiB-aligned
    container size plus 32 MiB (`compactLuksContainerSize`, capped by
    `alignedLuksContainerSize(p3.sizeBytes)`), copies sparsely into
    `part3.img`, and runs:
    `cryptsetup reencrypt --encrypt --type luks2 --cipher aes-xts-plain64 --key-size 512 --uuid <luksUUID> --reduce-device-size 32M --disable-locks --batch-mode --key-file=<file|-> part3.img`
    (zero dm-crypt device mapping required). Because LUKS2 segment 0 uses
    `length: (whole device)`, the remaining tail of partition 3 stays as sparse
    zeros on disk (~5.5 GiB vs ~31 GiB for `server`), and
    `systemd-growfs-root.service` expands btrfs to fill the full partition on
    first boot.
  - Splices `part3.img` sparsely into `imagePath` at `p3.offsetBytes`, removes
    `part3.img`.
  - Automated non-interactive VM smoke tests (`vector dev vm`) unlock encrypted
    images via systemd credentials (`io.systemd.credential.binary:cryptsetup.passphrase`)
    passed through QEMU SMBIOS type 11 (`0600` temp file; never logged or put
    in argv).

### 5. `ModeFlashToDevice` Scope

Direct block-device flashing (`--install-device`, `--{efi,boot,root}-device-path`,
and `vector flash`) still requires host root privileges to write/mount physical
block devices and remains on the existing block-device path.

## Host Prerequisites

- **Checked/configured by `dev/install.sh`:**
  - `unshare`, `newuidmap`, `newgidmap` with setuid or per-binary
    `cap_setuid`/`cap_setgid` capabilities, `/etc/subuid` & `/etc/subgid`
    ranges (>= 65536, first matching entry), userns sysctls, systemd cgroup v2
    delegation, reflink support (`cp --reflink=always` probe; hard requirement
    for **btrfs**, **XFS** `reflink=1`, or **bcachefs**), and CPU
    virtualization (`vmx`/`svm`) + `/dev/kvm` access checks.
  - For portable builds without installing host packages, use [dev/docker/](../../dev/docker/README.md).
  - Workspace dirs: `locks/imager`, `out/images` (recursive, no symlinks), and
    `out/mounts` (top-level only — never `chown -R` `out/mounts` as it may
    transiently hold subuid staging trees).
- **Checked by `vector dev check` (`VerifyImageFileEnvironmentSetup`):**
  - `mcopy` (`mtools`), `sfdisk` (`util-linux`), `mkfs.btrfs` (with `--rootdir`),
    `mkfs.vfat`, `mkfs.ext4`, `sgdisk`, `cryptsetup`, `qemu-system-x86_64`,
    `qemu-img`, `ostree`, `gpg`, `openssl`, `xz`.
  - `/dev/kvm` access (user in `kvm` group) for QEMU VM smoke tests inside userns.
