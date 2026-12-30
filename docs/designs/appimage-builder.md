# AppImage Builder Design (Wails + Stage 0 MicroVM)

Status: Implemented & Verified
Date: 2026-12-26
Related: [rootless-build.md](rootless-build.md)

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
- Running the Stage 0 MicroVM inside `dev/docker/` — see [rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker](rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker) for the nested-virtualization and security tradeoffs.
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
Host AppImage (Wails v2 GUI + embedded ANSI terminal + host QEMU)
  │
  ▼  Stage 0: Ephemeral Debian Trixie MicroVM (KVM / TCG fallback)
  │           • /dev/vdb (ro): bundled rootfs.squashfs + tmpfs overlayfs
  │           • /dev/vda (rw): sparse btrfs workspace.img (persistent cache)
  │           • 9p hostcfg  (ro): run.env + 99-appimage.conf
  │           • 9p hostout  (rw): exported artifacts & check logs
  │           • 9p hostrepo (ro, optional): user's local matrixos git repo
  │           • 9p hostpriv (ro, optional): user's local private/ signing keys
  │           • 9p hostdistfiles/hostdownloads (rw): shared host seeder caches
  │           • 9p hostbinpkgs (rw, only when PrivateKeysDir is set)
  │           • PID 1: stage0-init.sh (cgroup v2, networking, exit sentinel)
  │
  ▼  Stage 1: ./dev/build.sh inside Stage 0 (no dockerd)
  │           • Full cgroup v2 subtree delegation via /sys/fs/cgroup/init.scope
  │           • Full 65,536 UID/GID range & native btrfs reflinks on /workspace
  │
  ▼  Stage 2: Standard vector unshare/chroot pipeline
              • Seeders → Releaser → Imager (optional nested KVM smoke tests)
              • Exports .img*, .qcow2, .sha256, .asc, .packages.txt to hostout
```

## Storage & 9p Sharing Layout

| Guest Mount | Backing | Mode | Purpose |
| --- | --- | --- | --- |
| `/` | `/dev/vdb` (`rootfs.squashfs`) + `tmpfs` overlay | ro lower / rw tmpfs | Ephemeral Debian Trixie build tools |
| `/workspace` | `/dev/vda` (`workspace.img`, sparse btrfs) | rw | Persistent git clone, chroots, OSTree repo, Go caches, temp images, and isolated unsigned binpkgs |
| `/mnt/host-cfg` | 9p tag `hostcfg` | ro | Per-run `run.env` and `99-appimage.conf` drop-in |
| `/mnt/host-out` | 9p tag `hostout` | rw | Exported final images, checksums, signatures, and check markers |
| `/mnt/host-repo` | 9p tag `hostrepo` (optional) | ro | Local matrixOS git repository (cloned/fetched into `/workspace/matrixos`) |
| `/mnt/host-priv` | 9p tag `hostpriv` (optional) | ro | Local `private/` signing keys (bind-mounted ro at `/workspace/matrixos/private`) |
| `/workspace/matrixos/out/seeder/binpkgs` | 9p tag `hostbinpkgs` (optional, only when `PrivateKeysDir` is set) | rw | `<repo>/out/seeder/binpkgs` (or `Seeder.BinpkgsDir`) from `LocalRepoPath` or the `.matrixos` checkout containing `CacheDir`, else `<CacheDir>/seeder/binpkgs`; omitted on unsigned/throwaway-key runs |
| `/workspace/matrixos/out/seeder/distfiles` | 9p tag `hostdistfiles` (optional) | rw | `<repo>/out/seeder/distfiles` (or `Seeder.DistfilesDir`) from `LocalRepoPath` or the `.matrixos` checkout containing `CacheDir`, else `<CacheDir>/seeder/distfiles` |
| `/workspace/matrixos/out/seeder/downloads` | 9p tag `hostdownloads` (optional) | rw | `<repo>/out/seeder/downloads` (or `Seeder.DownloadsDir`) from `LocalRepoPath` or the `.matrixos` checkout containing `CacheDir`, else `<CacheDir>/seeder/downloads` |

Read-only shares (`hostcfg`, `hostrepo`, `hostpriv`) and `hostout` use
`security_model=none` so files created in `hostout` are owned directly by the
host user running the AppImage. Writable seeder cache shares (`hostbinpkgs`,
`hostdistfiles`, `hostdownloads`) use
`security_model=mapped-xattr,fmode=0644,dmode=0755` when the host directory
supports `user.*` xattrs, falling back to `security_model=none` otherwise (e.g.
on `tmpfs`).

## Reuse & Isolation Subtleties: AppImage vs Native / Docker Builds

1. **Across AppImage (Stage 0) re-runs**:
   - `<CacheDir>/workspace.img` (`out/appimage/cache/workspace.img`) is a sparse
     btrfs raw disk image defaulting to **300 GiB** virtual size (allocating
     only used host blocks). Increasing `DiskSizeGiB` / `--disk-gib` extends
     the sparse image (never shrinking) and runs `btrfs filesystem resize max`
     online in `_mount_workspace`.
   - Exact btrfs total/free bytes are emitted via
     `__MATRIXOS_WORKSPACE_SPACE=<total>:<avail>` before Stage 0 exit, cached
     atomically (`0600`) in `<CacheDir>/workspace-space.json`, and shown in
     both the sidebar (`#workspace-space-hint`) and **Cleanup → Storage
     Overview** (with a `virtual - allocated` estimate before the first run).
   - Finished seed chroots, release staging, the OSTree repo, and Go build
     caches stay inside it until explicitly removed via the **Cleanup** tab,
     `--action=clean`, `--action=clean-chroots`, or **Wipe Workspace Disk**.
   - Re-running Stage 0 automatically finds and reuses matching completed
     chroots already inside `workspace.img`.
   - QEMU attaches `workspace.img` with `cache=writeback` by default; users may
     opt into `cache=unsafe` via the sidebar checkbox, `DiskCacheMode=unsafe`
     under `[AppImage]`, or `--disk-cache=unsafe` to skip host `fsync` at the
     cost of crash safety for the disposable workspace.
2. **Across host (`dev/build.sh` / `dev/docker/build.sh`) vs AppImage (Stage 0)**:
   - **Shared caches (automatic inside a checkout, or via `LocalRepoPath`)**:
     `DefaultConfig()` does *not* auto-populate `LocalRepoPath`. When
     `LocalRepoPath` (or `--local-repo`) is set — or when `CacheDir` (after
     symlink resolution) resides inside a user-owned `.matrixos` checkout's
     `ArtifactsRoot` (default `out/`) — Stage 0 mounts that checkout's
     `out/seeder/{distfiles,downloads}` (or `Seeder.*Dir` from its
     `conf/matrixos.conf`, confined to the checkout) directly via 9p, and
     mounts its `out/seeder/binpkgs` whenever `PrivateKeysDir` is set (local
     `private/` is auto-detected and mounted read-only by default). Only when
     `CacheDir` is outside any checkout's `ArtifactsRoot` with no
     `LocalRepoPath` does Stage 0 fall back to
     `<CacheDir>/seeder/{distfiles,downloads}` (and
     `<CacheDir>/seeder/binpkgs` when `PrivateKeysDir` is set). For
     `--action=check`, only already-existing cache directories are attached.
     The host log prints `[host] Host seeder caches: ...` at startup for
     `build` and `check`. Stage 0 invokes `./dev/build.sh` (without a
     positional `all`) for `Subcommand=all` and `./vector/vector build
     <subcmd>` directly for `seeds`, `releases`, and `images`.
   - **Throwaway-key `binpkgs` isolation**: when `PrivateKeysDir` is empty (or
     whitespace-only, e.g. `--private-keys=""`), `hostbinpkgs` is not attached
     to QEMU at all, so throwaway-signed packages stay inside `workspace.img`
     and can never mix into a real-key host `out/seeder/binpkgs` cache.
   - **Host `out/seeder/chroots/` cannot be shared over 9p**: rootless
     host/Docker chroots contain subuid-owned (`100000..165535`) directories
     with restrictive modes (e.g. `0700` `polkit-1`, `nullmailer`, `dhcp`) that
     an unprivileged host QEMU process cannot read or `chown` over 9p. Stage 0
     therefore maintains its own multi-UID btrfs chroots and OSTree repo inside
     `workspace.img`. Only the first build into an empty `workspace.img` unpacks
     from shared host `binpkgs`; subsequent Stage 0 re-runs reuse those
     finished chroots.
   - **`vector dev enter` scope**: running `vector dev enter` directly on the
     host targets host/Docker chroots (`out/seeder/chroots/`), not chroots
     inside `workspace.img`. Use the GUI **Chroot Shell** bar (**Open Chroot**
     and **Stage 0 Shell**), `--headless --action=enter --chroot=<target>` /
     `--headless --action=shell` (idle), or `--attach --chroot=<target>` /
     `--attach --stage0` (active build) for Stage 0 chroots and manual Stage 0
     operations.

## Initramfs & PID 1 Lifecycle (`dev/appimage/stage0/`)

1. `mkinitramfs.sh` builds a minimal zstd-compressed cpio initramfs containing
   `busybox-static` and kernel modules resolved dynamically via
   `modprobe --show-depends` (`virtio_pci`, `virtio_blk`, `virtio_net`, `9p`,
   `9pnet`, `9pnet_virtio`, `squashfs`, `overlay`, `btrfs`).
2. `initramfs-init.sh` mounts `/proc`, `/sys`, `/dev`, loads the modules, waits
   for `/dev/vdb`, mounts `rootfs.squashfs` under an `overlayfs` backed by
   `tmpfs`, and runs `exec switch_root /mnt/root /usr/local/sbin/stage0-init.sh`.
3. `stage0-init.sh` runs as PID 1:
   - Installs an `EXIT` trap that prints `__MATRIXOS_STAGE0_EXIT=<code>__`
     (suppressed during interactive `enter` and `shell`), removes
     `conf/matrixos.conf.d/99-appimage.conf`, syncs, unmounts `private`
     and `out/seeder/{binpkgs,distfiles,downloads}` before `/workspace` and
     `/mnt/host-out`, and powers off cleanly (`poweroff -f` with sysrq `o`
     fallback) so PID 1 never triggers a kernel panic.
   - Moves itself into `/sys/fs/cgroup/init.scope/cgroup.procs` before enabling
     `+cpu +cpuset +memory +pids` on `/sys/fs/cgroup/cgroup.subtree_control`.
   - Configures QEMU user-mode networking (`10.0.2.15/24`, gw `10.0.2.2`, DNS
     `10.0.2.3`).
   - Parses `/mnt/host-cfg/run.env` with a strict allowlisted `KEY=VALUE`
     parser (no `source` or `eval`).
   - Formats `/dev/vda` as btrfs on first boot, syncs `/workspace/matrixos`,
     installs `99-appimage.conf`, mounts any attached host seeder cache 9p
     shares, optionally bind-mounts `/mnt/host-priv` read-only, runs the
     requested action (`check`, `clean`, `clean-chroots`, `list-chroots`,
     `grow-workspace`, `enter`, `shell`, or `build`), and copies image
     artifacts from
     `Imager.ImagesDir` (queried via `./vector/vector cfg get Imager.ImagesDir`,
     falling back to `/workspace/matrixos/out/images`) to `/mnt/host-out/`.
     Chroot discovery delegates to `./vector/vector dev enter --list` (never
     direct directory globbing); Stage 0 emits `__MATRIXOS_CHROOTS`,
     `__MATRIXOS_STAGE0_IMAGES`, and `__MATRIXOS_WORKSPACE_SPACE`, and supports
     selective `CLEAN_CHROOTS` / `CLEAN_IMAGES` allowlists. During `build`, it
     also runs `_live_shell_loop` on `/dev/hvc0` (killing any active shell
     child group on shutdown); during interactive `enter` and `shell`, it
     suppresses the `__MATRIXOS_STAGE0_EXIT=<code>__` sentinel so terminal
     output stays clean.

## Wails GUI & Config Contract (`dev/appimage/gui/`)

- **Standalone Go module**: `dev/appimage/gui/go.mod` pins `go 1.27.0` and
  depends on `github.com/wailsapp/wails/v2` (built with
  `-tags "desktop,production,webkit2_41"`), `github.com/godbus/dbus/v5`, and
  `golang.org/x/sys`, referencing
  `matrixos/vector/lib/{config,filesystems,imager,ostree,releaser,seeder}`
  via `replace matrixos => ../../..` so root `go.mod` stays completely
  untouched (`clean.go` reuses `ostree.GpgSignatureExt` and
  `releaser.OstreeRootfsSuffix`).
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
  - Four-tab workflow in the main panel: **Build**, **Boot & Test**,
    **Flash USB**, and **Cleanup**.
  - Stage 0 VM and **Boot & Test** VM RAM & vCPU graphical sliders paired with
    numeric inputs (Stage 0 defaults to `MemAvailable / 2` — falling back to
    `MemTotal / 2` — and `runtime.NumCPU() / 2`; **Boot & Test** caps those
    defaults at `8` GiB / `8` vCPUs, both warn if set above available host RAM
    or host CPUs, share `validateVMResources`, and persist as
    `VMMemoryGiB`/`VMCPUs` and `BootMemoryGiB`/`BootCPUs` under `[AppImage]` in
    Load/Save `.ini` profiles).
  - Flavor checkboxes discovered dynamically via `vector/lib/seeder` (falling
    back to the loaded config's flavor list when no repo is found), bootloader
    and boot filesystem choices loaded from `vector/lib/imager`
    (`SupportedBootloaders` / `SupportedBootFilesystems`), pipeline stage,
    resume/force flags, repo/key pickers (auto-detecting a non-empty local
    `private/` dir).
  - Preflight status badges (KVM, QEMU, Stage 0 assets, host RAM/CPUs).
  - Default window size `1480×1000`, `EnableDefaultContextMenu: true` (enabling
    native right-click copy/paste in terminal and log panes), and
    `releaseSIGUSR1ForWebKit()` (`dev/appimage/gui/main.go`) to prevent
    WebKitGTK JavaScriptCore signal-override warnings.
  - Build-tab **Chroot Shell** bar (`#chrootSelect` with `Workspace Chroots`,
    plus `Flavors (live build)` shown only while a build is active, `Refresh`,
    **Open Chroot**, and **Stage 0 Shell**) launching the host terminal
    directly into `vector dev enter` or a Stage 0 login bash shell.
  - Cleanup-tab selective checkboxes for Stage 0 `chroots` (from
    `chroots.json`) and `images` (from `stage0-images.json`), plus host
    `boot-cache` cleanup.
  - Embedded ANSI terminal (SGR colors, `\r` line overwrite, auto-scroll,
    copy/clear), always-available **Open Output Folder** actions (sidebar, Build
    tab, Boot & Test, and Flash USB with displayed folder path), and an
    actionable completion summary (**Open Output Folder**, **Open Log**,
    **Copy Output Path**, and per-artifact **Boot** / **Flash** quick actions).
- **Headless & attach CLI modes**:
  `--headless --action=check|build|clean|clean-chroots|list-chroots|grow-workspace|enter|shell ...`
  (with `--clean-targets=<csv>` including `boot-cache`,
  `--clean-chroots=<csv>`, and `--clean-images=<csv>` for `clean`,
  `--chroot=<target>` for `enter`, and `--private-keys=""` to opt out of
  auto-detected local `private/`) plus
  `--attach [--cache=<dir>] (--chroot=<target> | --stage0)` run the exact
  same `Stage0Runner` / live-socket backend without requiring X11/Wayland,
  enabling automated CI, interactive terminal access, and live smoke testing.

## Interactive Chroot & Stage 0 Shell (`dev/appimage/gui/shell.go`)

Provides direct interactive access to seeded chroots inside `workspace.img`
using `./vector/vector dev enter` (preserving its enter/exit scripts, mounts,
and environment), as well as a login bash shell in the Stage 0 VM itself, in
both idle and active-build states:

- **Idle interactive enter / shell (`--headless --action=enter --chroot=<target>`, `--headless --action=shell`)**:
  acquires an exclusive non-blocking `flock` on
  `<CacheDir>/run/workspace.lock`, boots QEMU with
  `-chardev stdio,id=char0,signal=off -serial chardev:char0`, switches the host
  TTY to raw mode with initial `TIOCGWINSZ` dimensions (`stty rows/cols`), and
  runs `setsid --wait --ctty` executing `./vector/vector dev enter <target>`
  (or a Stage 0 login bash shell) with `TERM` (default `xterm-256color`) and
  `COLORTERM=truecolor`.
- **Live attach during builds (`--attach [--cache=<dir>] --chroot=<target>`, `--attach [--cache=<dir>] --stage0`)**:
  `build` attaches `virtio-serial-pci` + `virtconsole` (`name=shell0`) backed by
  `<CacheDir>/run/stage0-shell.sock` inside a `0700` runtime directory. Each
  attach sends a validated `ENTER <target> <term> <rows> <cols> <nonce>` or
  `SHELL - <term> <rows> <cols> <nonce>` handshake with a random 16-byte hex
  nonce (32 hex chars). Inside Stage 0, `_live_shell_loop` runs
  `setsid --wait --ctty` with `./vector/vector dev enter --skiplock <target>`
  (or a login bash shell), emits `__MATRIXOS_SHELL_EOF_<nonce>__` when the
  session exits, and terminates any active shell process group on
  `SIGTERM`/`EXIT`. On the host, `streamAttachOutput` uses longest-prefix
  buffering for zero-latency output without leaking the session sentinel.
- **Chroot discovery, staged images & terminal launcher**: `list-chroots`,
  `check`, `clean`, and the end of `build` delegate chroot listing to
  `./vector/vector dev enter --list` (which selects directories from
  `params.PartialChrootDirs`/`params.CompleteChrootDirs` and skips symlinks
  and `.`/`..`/`/`, excluding `*.ostree_rootfs` via the `params.sh` regex) and
  emit `__MATRIXOS_CHROOTS=<name>:<status>,...` (validated in `stage0-init.sh`
  with `_validate_chroot_name`; `CLEAN_CHROOTS` uses `_validate_seed_chroot_name`
  which explicitly rejects `*.ostree_rootfs`), cached atomically (`0600`) in
  `<CacheDir>/chroots.json`. Stage 0 also scans staged image files to emit
  `__MATRIXOS_STAGE0_IMAGES=...`, cached atomically (`0600`) in
  `<CacheDir>/stage0-images.json`.
  **Open Chroot** and **Stage 0 Shell** launch the host terminal directly via
  argv (no shell interpolation), checking `$TERMINAL` first and then
  `xdg-terminal-exec`, `cosmic-term`, `kgx`, `gnome-terminal`, `konsole`,
  `alacritty`, `kitty`, `wezterm`, `foot`, `xfce4-terminal`, `mate-terminal`,
  `terminator`, and `xterm`.

## USB Image Flasher (`dev/appimage/gui/flash.go`)

Flashes generated `.img`, `.img.zst`, `.img.zstd`, `.img.xz`, `.img.gz`, or `.img.bz2` images straight
to removable USB sticks without leaving the AppImage:

- **Strict removable-USB filtering**: enumerates `/sys/block` and
  `/proc/self/mountinfo` (via `filesystems.ParseMountInfoFileStrict`), keeping
  only whole disks where `size > 0`, `removable == 1`, the resolved sysfs path
  contains `/usb`, no holder devices (LUKS/LVM/dm/RAID) exist, and neither the
  disk nor any partition backs a protected mount root (`/`, `/boot`, `/efi`,
  `/etc`, `/home`, `/nix`, `/opt`, `/ostree`, `/root`, `/srv`, `/sysroot`,
  `/usr`, `/var`). Rejects `.qcow2`, partitions, and non-USB disks.
- **Safe unmount & write**: requires explicit confirmation in the UI, attempts
  `udisksctl unmount -b <part>` for any mounted targets (retrying via
  `umount -c` / `pkexec umount -c` if `udisksctl` fails or is absent),
  re-checks `/proc/self/mountinfo` (aborting if still mounted), and streams the
  unprivileged `.img`, `zstd -dc -- <imgPath>` (host `zstd`), `xz -T0 -dc -- <imgPath>`, stdlib `compress/gzip`, or
  stdlib `compress/bzip2` reader into a block device FD opened with `O_EXCL`
  directly (or via `org.freedesktop.UDisks2.Block.OpenDevice` on
  `os.ErrPermission`, falling back to `pkexec <dd> of=<dev> bs=4M conv=fsync
  status=progress` only when `UDisks2` is unavailable; never running
  decompression as root, never using `sh -c`).

## Non-Destructive Image Test-Boot (`dev/appimage/gui/testvm.go`)

Boots generated or downloaded `.qcow2`, `.img`, `.img.zst`, `.img.zstd`, `.img.xz`, `.img.gz`, or
`.img.bz2` images directly on the host with QEMU and UEFI firmware so users can
verify images immediately without manually decompressing them:

- **Cached compressed-image sparse unpacking (`<CacheDir>/boot-cache/`)**:
  streams `.img.zst`/`.img.zstd` (`zstd -dc -- <imgPath>` via host
  `zstd`), `.img.xz` (`xz -T0 -dc -- <imgPath>`), `.img.gz` (stdlib
  `compress/gzip`), or `.img.bz2` (stdlib `compress/bzip2`) into a persistent
  sparse raw file keyed by canonical source path (`<16hex>.img` + `0600`
  `<16hex>.meta.json` recording source size and mtime), skipping all-zero
  64 KiB blocks and preserving trailing zeros via `Truncate` for backup GPT
  headers. Reports progress in the embedded console and supports cancellation;
  unchanged images skip re-decompression on subsequent boots, while any change
  to source mtime, size, or cached file size invalidates and re-unpacks
  atomically. Removable via the **Cleanup** tab's `boot-cache` target (mutually
  exclusive with active **Boot & Test** sessions).

- **Bundled UEFI firmware**: `vector/tests/data/OVMF_CODE.fd` and
  `OVMF_VARS.fd` are packaged under `usr/share/matrixos-builder/ovmf/`. Each
  boot copies `OVMF_VARS.fd` into a per-run temp directory (under
  `<CacheDir>/testvm-tmp/` when `CacheDir` is set, else the system temp dir)
  that is deleted automatically when the VM exits.
- **Non-destructive RAM `-snapshot` overlay**: defaults to QEMU `-snapshot`
  backed by `filesystems.QemuSnapshotTmpDir(1<<30, "")` (checking `/dev/shm`
  first and falling back to a `/tmp/<subdir>` so upstream QEMU never rewrites
  literal `TMPDIR=/tmp` to disk-backed `/var/tmp`). Guest writes are discarded
  on shutdown and the original image's SHA-256 hash stays identical. Uncompressed
  `.qcow2`/`.img` images may opt into persistent writes (`PersistWrites`);
  compressed images lock snapshot mode on.
- **Responsive serial console**: `streamSerialOutput` drains merged
  stdout/stderr continuously, caps buffered partial lines at `64 KiB`, and
  flushes partial prompt lines (such as `matrixos login: `) after 200 ms of idle
  time so interactive prompts appear immediately.
- **USB & EFI physical drive booting**: enumerates non-OS whole disks that are
  USB-attached or contain an EFI System Partition (checked via udev
  `ID_PART_ENTRY_TYPE` GUID `c12a7328-f81f-11d2-ba4b-00a0c93ec93b` with
  `PARTNAME` fallback), excludes OS/protected/LUKS/LVM holder disks, and locks
  physical drives to read-only RAM `-snapshot` mode (showing an actionable
  `setfacl` hint if the user lacks read permission on `/dev/<disk>`).
- **Display modes & networking**: uses host `qemu-system-x86_64` (so GTK, SDL,
  SPICE, VirGL 3D, audio, and bridge plugins always match host Mesa/PipeWire
  libraries, while internal Stage 0 VM smoke tests keep using Stage 0's Debian
  QEMU). Supports `graphical`, `gtk`, `sdl`, `spice`, `vnc`, and `serial`, plus
  GPU (`virtio-vga`, `virtio-vga-gl`, `std`, `qxl`), networking (`user`, `none`,
  `bridge`), audio, `virtio-9p` shared folder, USB tablet, optional `swtpm`
  TPM 2.0, and localhost SSH forwarding.
- **On-demand QCOW2 conversion (`dev/appimage/gui/convert.go`)**: uses host
  `qemu-img` and `zstd` (with distro-aware install hints via `hosttools.go` for
  Linux and future Windows builds) so `Imager.CreateQcow2` can
  default to `false` in `conf/matrixos.conf`. Converts `.img`, `.img.zst`, `.img.zstd`, `.img.xz`,
  `.img.gz`, or `.img.bz2` (reusing `boot-cache` for compressed inputs) via
  canonical `imager.Qcow2ConvertArgs` / `imager.Qcow2OutputName` into a temp
  file, atomically renames to `<name>.img.qcow2`, and writes `<name>.img.qcow2.sha256`.
  Available in the **Boot & Test** tab and via `--headless --action=convert-qcow2`.

## Security Model

- **No root daemon, no host privilege escalation**: runs purely as the invoking
  user.
- **Strict config/env serialization**: `RenderRunEnv` rejects newlines, NUL
  bytes, invalid actions/subcommands, and unsafe seeder names; `stage0-init.sh`
  parses `run.env` strictly as data without `source` or `eval`.
- **Sensitive config permissions**: `SaveConfig` writes `0600` whenever
  `Imager.EncryptionKey` is non-empty (`0644` otherwise).
- **Least-privilege host shares**: `hostcfg`, `hostrepo`, and `hostpriv` are
  mounted read-only in both QEMU and the guest. Host cache paths are confined
  strictly inside the resolved repo (`LocalRepoPath` or the user-owned
  `.matrixos` checkout whose `ArtifactsRoot` contains `CacheDir`, blocking `.git`, `private`, symlink escapes,
  and dangling symlinks), and `hostbinpkgs` is omitted whenever
  `PrivateKeysDir` is empty. `clean` and `clean-chroots` mount no host repo,
  keys, or seeder caches.
- **Safe destructive cleanup**: `clean` / `clean-chroots` validate targets
  against strict allowlists, refuse symlinks/mountpoints/non-canonical paths
  inside `/workspace`, protect `workspace.img` (via `os.SameFile`) and unrelated
  files on the host, and synchronize `host-images` cleanup against active
  **Boot & Test** and **Flash USB** sessions.
- **Interactive shell isolation**: `<CacheDir>/run/` is enforced as a
  non-symlink `0700` directory holding `workspace.lock` and
  `stage0-shell.sock`. Go validates chroot targets (`isValidChrootTarget`),
  sanitizes `TERM` (`<= 64` chars, defaulting to `xterm-256color`), clamps
  terminal dimensions (`0–500` in `Validate("enter")`, clamping `<= 0` to
  `24×80`), and generates a 16-byte `crypto/rand` hex nonce (32 chars). Inside
  Stage 0, `stage0-init.sh` independently validates `target`, `TERM`
  (`<= 64`), dimensions (`1–500`, rejecting leading zeros), and the live-attach
  nonce (`^[a-f0-9]{16,64}$`). Host terminals are spawned directly via argv
  without shell interpolation.
- **Secret-leak prevention**: `dev/appimage/Dockerfile.dockerignore` is kept in
  sync with all tracked `.gitignore` files (enforced by
  `dev/appimage/build_test.bats`), `build.sh` validates `.dockerignore` before
  uploading the build context, and `Dockerfile` + `test.sh --verify-appimage`
  fail closed if forbidden paths appear in the embedded repo snapshot.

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

- `dev/appimage/Dockerfile`: multi-stage Debian Trixie slim build pinning
  `APPIMAGE_RUNTIME_VERSION=20251108` + SHA-256, embedding a clean repo
  snapshot, and exporting `matrixOS-Builder-x86_64.AppImage` and `.sha256` via
  a `FROM scratch` stage. `stage0-rootfs` installs the build packages plus
  `linux-image-amd64`, `busybox-static`, and `iproute2`.
- `dev/appimage/build.sh`: validates `Dockerfile.dockerignore` and invokes
  `docker build --output`.
  (Host QEMU/`zstd` are resolved at runtime with distro-aware install hints in
  `dev/appimage/gui/hosttools.go`; `stage0-rootfs` keeps Debian QEMU for
  internal VM smoke tests.)
- `dev/appimage/test.sh`: runs `dev/appimage/gui` unit tests (`go vet`,
  `go test -race`) and BATS tests. Flags:
  - `--verify-appimage`: adds strict SHA-256 and embedded-repo leak checks.
  - `--ui`: runs the GUI loading integration test under Xvfb (native or cached
    Docker helper), asserting zero GTK markup/critical and JSC signal-override
    warnings.
  - `--skip-unit`: skips Go and BATS unit tests (used by `./dev/test.sh`).
  - `--appimage=<path>`: overrides the AppImage path under test.
  - `--live`: implies `--verify-appimage` and runs headless Stage 0 KVM
    MicroVM checks (base runtime, unsigned local-repo `binpkgs` isolation,
    local-repo + dummy `private`, fake chroot build `99-stage0test`, populated
    `list-chroots`, `grow-workspace` (`20G -> 24G` + strict btrfs resize +
    shrink rejection), selective `--clean-chroots`,
    PTY interactive Stage 0 shell, selective `--clean-images`, `clean-chroots`
    alias, selective `clean`), plus the `--ui` loading check when Xvfb/xdotool/dbus-run-session
    or Docker is available (skipped gracefully under `--live` alone; required
    under `--ui`).
- `.github/workflows/release-appimage.yml`: triggers on `push` for `appimage-*`
  tags (excluding `appimage-latest`) and on `workflow_dispatch` (which builds,
  runs `--verify-appimage`, and uploads a 7-day workflow artifact without
  publishing a release or modifying tags). On tag push, it builds and verifies
  (`--verify-appimage`) the AppImage, publishes an immutable
  `appimage-<version>` release (`make_latest: 'false'`), and force-updates the
  rolling `appimage-latest` tag and release mirror backing the permanent
  download URLs:
  - `https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage`
  - `https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256`
  `.github/workflows/release-vendor.yml` skips `appimage-*` releases
  (`!startsWith(github.event.release.tag_name, 'appimage-')`).
