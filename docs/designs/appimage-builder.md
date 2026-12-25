# AppImage Builder Design (Wails + Stage 0 MicroVM)

Status: Implemented & Verified
Date: 2026-12-25
Related: [rootless-seeding.md](rootless-seeding.md), [rootless-releases.md](rootless-releases.md), [rootless-imager.md](rootless-imager.md)

## Goal

Package the matrixOS build pipeline as a single portable desktop AppImage with a
GUI (config load/save, flavor & build parameter selection, embedded ANSI
terminal, and completion summary) that requires:

- **Zero host modifications**: no `/etc/subuid`/`/etc/subgid` edits, no
  `dockerd`, no `sudo`, no AppArmor userns profile, and no systemd cgroup
  delegation on the host.
- **Zero impact on existing workflows**: `sudo ./dev/build.sh`, native rootless
  `./dev/build.sh`, and `./dev/docker/build.sh` remain completely unchanged.
- **Portable UI architecture**: Wails v2 (Go + native OS webview) so the same
  Go config/runner code and HTML/CSS/JS frontend carry straight over to future
  Windows (WebView2 + WHPX/WSL2) and macOS (WKWebView + HVF) builds.

### Non-Goals

- Replacing `dev/docker/build.sh` for headless CI/build servers.
- Bundling `dockerd` or rootless Podman inside the AppImage.
- Modifying the root `go.mod` or `vector/` packages to add GUI dependencies.

## Why a Stage 0 MicroVM (Not a Nested Container)

1. **Kernel multi-UID limit**: Gentoo stage3 extraction and Portage require a
   65,536 UID/GID range (`0..65535`). Pure unprivileged Linux namespaces cannot
   map more than one UID without host `/etc/subuid` + setuid `newuidmap`, and
   Ubuntu 24.04+ blocks unprivileged userns from unsigned binaries via AppArmor.
2. **Filesystem & ownership isolation**: Users may run the AppImage from `ext4`
   (or NTFS on Windows). A local sparse btrfs disk inside Stage 0 provides
   native reflinks for chroots, binpkgs, and image packing without touching the
   host filesystem or leaving subuid-owned files on the host.
3. **Cross-platform future**: Windows and macOS require a Linux VM regardless;
   booting a tiny headless Linux MicroVM directly unifies all three platforms.

## Three-Stage Execution Architecture

```text
Host AppImage (Wails v2 GUI + embedded ANSI terminal + bundled QEMU)
  │
  ▼  Stage 0: Ephemeral Debian Trixie MicroVM (KVM / TCG fallback)
  │           • /dev/vdb (ro): bundled rootfs.squashfs + tmpfs overlayfs
  │           • /dev/vda (rw): sparse btrfs workspace.img (persistent cache)
  │           • 9p hostcfg  (ro): run.env + 99-appimage.conf
  │           • 9p hostout  (rw): exported artifacts & check logs
  │           • 9p hostrepo (ro, optional): user's local matrixos git repo
  │           • 9p hostpriv (ro, optional): user's local private/ signing keys
  │           • PID 1: stage0-init.sh (cgroup v2, networking, exit sentinel)
  │
  ▼  Stage 1: ./dev/build.sh inside Stage 0 (no dockerd)
  │           • Full cgroup v2 subtree delegation via /sys/fs/cgroup/init.scope
  │           • Full 65,536 UID/GID range & native btrfs reflinks on /workspace
  │
  ▼  Stage 2: Standard vector unshare/chroot pipeline
              • Seeders → Releaser → Imager (optional nested KVM smoke tests)
              • Exports .img.xz, .qcow2, .sha256, .asc, .packages.txt to hostout
```

## Storage & 9p Sharing Layout

| Guest Mount | Backing | Mode | Purpose |
| --- | --- | --- | --- |
| `/` | `/dev/vdb` (`rootfs.squashfs`) + `tmpfs` overlay | ro lower / rw tmpfs | Ephemeral Debian Trixie build tools |
| `/workspace` | `/dev/vda` (`workspace.img`, sparse btrfs) | rw | Persistent git clone, chroots, binpkgs, distfiles, OSTree repo, temp images |
| `/mnt/host-cfg` | 9p tag `hostcfg` | ro | Per-run `run.env` and `99-appimage.conf` drop-in |
| `/mnt/host-out` | 9p tag `hostout` | rw | Exported final images, checksums, signatures, and check markers |
| `/mnt/host-repo` | 9p tag `hostrepo` (optional) | ro | Local matrixOS git repository (cloned/fetched into `/workspace/matrixos`) |
| `/mnt/host-priv` | 9p tag `hostpriv` (optional) | ro | Local `private/` signing keys (bind-mounted ro at `/workspace/matrixos/private`) |

All 9p shares use `security_model=none` so files created in `hostout` are
owned directly by the host user running the AppImage.

## Initramfs & PID 1 Lifecycle (`dev/appimage/stage0/`)

1. `mkinitramfs.sh` builds a minimal zstd-compressed cpio initramfs containing
   `busybox-static` and kernel modules resolved dynamically via
   `modprobe --show-depends` (`virtio_pci`, `virtio_blk`, `virtio_net`, `9p`,
   `9pnet`, `9pnet_virtio`, `squashfs`, `overlay`, `btrfs`).
2. `initramfs-init.sh` mounts `/proc`, `/sys`, `/dev`, loads the modules, waits
   for `/dev/vdb`, mounts `rootfs.squashfs` under an `overlayfs` backed by
   `tmpfs`, and runs `exec switch_root /mnt/root /usr/local/sbin/stage0-init.sh`.
3. `stage0-init.sh` runs as PID 1:
   - Installs an `EXIT` trap that prints `__MATRIXOS_STAGE0_EXIT=<code>__`,
     syncs, unmounts `/workspace` and `/mnt/host-out`, and powers off cleanly
     (`poweroff -f` with sysrq `o` fallback) so PID 1 never triggers a kernel
     panic.
   - Moves itself into `/sys/fs/cgroup/init.scope/cgroup.procs` before enabling
     `+cpu +cpuset +memory +pids` on `/sys/fs/cgroup/cgroup.subtree_control`.
   - Configures QEMU user-mode networking (`10.0.2.15/24`, gw `10.0.2.2`, DNS
     `10.0.2.3`).
   - Parses `/mnt/host-cfg/run.env` with a strict allowlisted `KEY=VALUE`
     parser (no `source` or `eval`).
   - Formats `/dev/vda` as btrfs on first boot, syncs `/workspace/matrixos`,
     installs `99-appimage.conf`, optionally bind-mounts `/mnt/host-priv`
     read-only, runs the requested action (`check`, `clean-chroots`, or
     `build`), and copies image artifacts to `/mnt/host-out/`.

## Wails GUI & Config Contract (`dev/appimage/gui/`)

- **Standalone Go module**: `dev/appimage/gui/go.mod` pins `go 1.27.0` and
  depends on `github.com/wailsapp/wails/v2` (built with
  `-tags "desktop,production,webkit2_41"`), referencing the repo's
  `matrixos/vector/lib/config` via `replace matrixos => ../../..` so root
  `go.mod` stays completely untouched.
- **Zero-npm embedded frontend**: `frontend/dist/{index.html,style.css,app.js}`
  is embedded via `//go:embed all:frontend/dist` with no Node.js or bundler
  dependency. It provides:
  - Load/Save INI config (compatible with `conf/matrixos.conf` plus an
    `[AppImage]` section for VM/storage options). Default paths reuse
    `vector/lib/config` (`FindMarkerDir` + `NewIniConfigFromDir` checking CWD,
    `dirname($APPIMAGE)`, and `dirname(os.Executable())`) so `CacheDir` defaults
    to `<ArtifactsRoot>/appimage/cache` (`out/appimage/cache`) and `OutputDir`
    defaults to `Imager.ImagesDir` (`out/images`), falling back to
    `<HOME>/matrixos/out/...` when launched outside any `.matrixos` repo.
  - System-aware Light & Dark theme via `color-scheme: light dark` and
    `@media (prefers-color-scheme: light)` so GTK/WebKit dark and light desktop
    settings render natively.
  - Three-tab workflow in the main panel: **Build**, **Boot & Test**, and
    **Flash USB**.
  - Flavor checkboxes (`00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`),
    pipeline stage, resume/force flags, repo/key pickers, bootloader/encryption
    options, and Stage 0 VM RAM/CPU/disk controls.
  - Preflight status badges (KVM, QEMU, Stage 0 assets, host RAM/CPUs).
  - Embedded ANSI terminal (SGR colors, `\r` line overwrite, auto-scroll,
    copy/clear) and completion summary listing exported artifacts and sizes.
- **Headless CLI mode**: `--headless --action=check|build|clean-chroots ...`
  runs the exact same `Stage0Runner` without requiring X11/Wayland, enabling
  automated CI and live smoke testing.

## USB Image Flasher (`dev/appimage/gui/flash.go`)

Flashes generated `.img`, `.img.xz`, `.img.gz`, or `.img.bz2` images straight
to removable USB sticks without leaving the AppImage:

- **Strict removable-USB filtering**: enumerates `/sys/block` and `/proc/mounts`
  in pure Go, keeping only whole disks where `size > 0`, `removable == 1`, the
  resolved sysfs path contains `/usb`, and no partition on that disk backs `/`,
  `/boot`, `/home`, or `/efi`. Rejects `.qcow2`, partitions, and non-USB disks.
- **Safe unmount & write**: requires explicit confirmation in the UI, attempts
  `udisksctl unmount -b <part>` for any mounted partitions on the selected USB
  disk, re-checks `/proc/mounts` (aborting if still mounted), and streams the
  unprivileged `.img`, `xz -T0 -dc -- <imgPath>`, stdlib `compress/gzip`, or
  stdlib `compress/bzip2` reader into either a direct block-device open (when
  writable) or `pkexec <dd> of=<dev> bs=4M conv=fsync status=progress` (never
  running decompression as root, never using `sh -c`).

## Non-Destructive Image Test-Boot (`dev/appimage/gui/testvm.go`)

Boots generated or downloaded `.qcow2`, `.img`, `.img.xz`, `.img.gz`, or
`.img.bz2` images directly on the host with QEMU and UEFI firmware so users can
verify images immediately without manually decompressing them:

- **Transparent compressed-image sparse unpacking**: streams `.img.xz`
  (`xz -T0 -dc -- <imgPath>`), `.img.gz` (stdlib `compress/gzip`), or
  `.img.bz2` (stdlib `compress/bzip2`) into a temporary sparse raw file under
  `<cacheDir>/testvm-tmp/` (skipping all-zero 64 KiB blocks and preserving
  trailing zeros via `Truncate` for backup GPT headers), reports progress in the
  embedded console, supports cancellation, and deletes the temp directory
  automatically when the VM exits.

- **Bundled UEFI firmware**: `vector/tests/data/OVMF_CODE.fd` and
  `OVMF_VARS.fd` are packaged under `usr/share/matrixos-builder/ovmf/`. Each
  boot copies `OVMF_VARS.fd` to a temp file cleaned up on exit.
- **Non-destructive RAM `-snapshot` overlay**: defaults to QEMU `-snapshot`
  backed by `filesystems.RamTmpDir(1 << 30)` (checking `/dev/shm` first and
  falling back to a `/tmp/<subdir>` so upstream QEMU never rewrites literal
  `TMPDIR=/tmp` to disk-backed `/var/tmp`). Guest writes are discarded on
  shutdown and the original image's SHA-256 hash stays identical. Uncompressed
  `.qcow2`/`.img` images may opt into persistent writes (`PersistWrites`);
  compressed images lock snapshot mode on.
- **Responsive serial console**: `streamSerialOutput` drains stdout
  continuously, caps buffered partial lines at `64 KiB`, and flushes partial
  prompt lines (such as `matrixos login: `) after 200 ms of idle time so
  interactive prompts appear immediately.
- **USB & EFI physical drive booting**: enumerates non-OS whole disks that are
  USB-attached or contain an EFI System Partition (checked via udev
  `ID_PART_ENTRY_TYPE` GUID `c12a7328-f81f-11d2-ba4b-00a0c93ec93b` with
  `PARTNAME` fallback), excludes OS/protected/LUKS/LVM holder disks, and locks
  physical drives to read-only RAM `-snapshot` mode (showing an actionable
  `setfacl` hint if the user lacks read permission on `/dev/<disk>`).
- **Display modes & networking**: supports `serial` (embedded console),
  `graphical` (native window via host `qemu-system-x86_64` when available), and
  `vnc` (`127.0.0.1:5900` via bundled QEMU), plus optional localhost SSH port
  forwarding (`hostfwd=tcp:127.0.0.1:<port>-:22`).

## Security Model

- **No root daemon, no host privilege escalation**: runs purely as the invoking
  user.
- **Strict config/env serialization**: `RenderRunEnv` rejects newlines, NUL
  bytes, invalid actions/subcommands, and unsafe seeder names; `stage0-init.sh`
  parses `run.env` strictly as data without `source` or `eval`.
- **Sensitive config permissions**: `SaveConfig` writes `0600` whenever
  `Imager.EncryptionKey` is non-empty (`0644` otherwise).
- **Least-privilege host shares**: `hostcfg`, `hostrepo`, and `hostpriv` are
  mounted read-only in both QEMU and the guest; only `hostout` is writable.
- **Safe destructive cleanup**: `clean-chroots` validates the target path
  before deleting inside `/workspace/matrixos/out/seeder/chroots/`.

## Future Cross-Platform Reuse

| Platform | Webview (Wails v2) | Hypervisor | Shared Dir |
| --- | --- | --- | --- |
| Linux (implemented) | WebKitGTK 4.1 | QEMU + KVM (TCG fallback) | `virtio-9p-pci` |
| Windows (future) | WebView2 | QEMU + WHPX (or WSL2 backend) | `virtio-9p-pci` / `virtiofs` |
| macOS (future) | WKWebView | QEMU + HVF | `virtio-9p-pci` / `virtiofs` |

The entire Go backend (`config.go`, `runner.go`, `app.go`), Stage 0 MicroVM
image (`vmlinuz`, `initrd.img`, `rootfs.squashfs`), and HTML/CSS/JS frontend
remain unchanged across platforms; only hypervisor accelerator flags and QEMU
packaging differ.

## Build, Packaging & Testing (`dev/appimage/`)

- `dev/appimage/Dockerfile`: multi-stage Debian Trixie slim build exporting
  `matrixOS-Builder-x86_64.AppImage` and `.sha256` via a `FROM scratch` stage.
  `stage0-rootfs` installs the same build packages as `dev/docker/Dockerfile`
  plus `linux-image-amd64`, `busybox-static`, and `iproute2`.
- `dev/appimage/packaging/bundle-qemu.sh`: bundles headless
  `qemu-system-x86_64`, firmware files, and non-glibc shared libraries with a
  `matrixos-qemu` wrapper (with graceful fallback to host QEMU if needed).
- `dev/appimage/build.sh`: thin wrapper invoking `docker build --output`.
- `dev/appimage/test.sh`: runs `dev/appimage/gui` unit tests (`go vet`,
  `go test -race`), BATS tests, and with `--live` runs an end-to-end headless
  AppImage + Stage 0 KVM MicroVM check verifying `stage0-check-ok.txt`.
