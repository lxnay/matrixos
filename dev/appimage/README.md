# matrixOS Builder AppImage (`dev/appimage/`)

Self-contained desktop AppImage packaging the matrixOS build pipeline inside a
portable **Wails v2 GUI** + **Stage 0 Debian Trixie MicroVM** (QEMU/KVM).

See [docs/designs/appimage-builder.md](../../docs/designs/appimage-builder.md)
for architecture and security design details.

## Download (Pre-Built AppImage)

- **AppImage**: https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage
- **SHA-256**: https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256

```bash
curl -fLO https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage
curl -fLO https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256
sha256sum -c matrixOS-Builder-x86_64.AppImage.sha256
chmod +x matrixOS-Builder-x86_64.AppImage
./matrixOS-Builder-x86_64.AppImage
```

## Features

- **Build**: runs the full matrixOS pipeline inside an isolated Stage 0 Debian
  Trixie MicroVM with persistent btrfs cache, **Images only** remote OSTree
  pull and flavor/variant ref filtering (`--only-releases`,
  `--include-full-branches`), **graceful Stop / Force Stop** preserving
  `Resume seeders`, **session persistence & lossless INI round-trip** (`0600`,
  stripping `EncryptionKey`), **Share Config** (copies a sanitized INI profile
  redacting `EncryptionKey`, URL credentials, and host-specific paths),
  graphical Stage 0 RAM & vCPU sliders (defaulting
  to **1/2 of currently available host RAM** and **1/2 of host CPUs**,
  saved/loaded in `[AppImage]` of your `.ini` profile), automatic **Variants**
  detection/selection (hidden when none exist; supports including or excluding
  variants alongside base flavors, or variant-only `releases`), collapsible
  **Personal Image Tweaks** (`--custom-dir` profile folder with live validation
  summary, **Create Skeleton**, **Open Folder**, **Edit `profile.conf`**,
  **Edit `flatpaks.txt`** via `xdg-open`, plus inline hostname, extra kernel
  args, Flatpak mode, and Flatpak app IDs), **Repository & Keys** actions
  (**Generate Keys…**, public-only **Export MOK/KEK Certs…**, and collapsed
  **OSTree Mirror & Deltas** for `Ostree.RemoteUrl`,
  `Releaser.GenerateStaticDeltas`, and read-only local ref inspection),
  non-blocking low-disk-space pre-flight warnings, compact live build stage
  progress bar (`Seeds → Releases → Images`), shared **Find** / **Err** log
  search (`Ctrl+F`) across all consoles, unfocused desktop notifications
  (`notify-send`), one-click **Open Output Folder** buttons, and an actionable
  completion summary (**Open Output Folder**, **Open Log**, **Copy Output
  Path**, plus **Boot** / **Flash** quick-jump actions on finished artifacts).
- **Chroot & Stage 0 Shell**: Build-tab chroot selector (built
  `Workspace Chroots`, plus `Flavors (live build)` while a build is active),
  `Refresh` (runs the Stage 0 `list-chroots` action), **Open Chroot**
  (launches `./vector/vector dev enter` in your host terminal), and **Stage 0
  Shell** (opens a login bash shell inside the Stage 0 VM for manual
  operations). Both use sanitized `$TERM` defaulting to `xterm-256color`,
  `COLORTERM=truecolor`, raw TTY, and job control — booting Stage 0
  interactively when idle or live-attaching over a `virtconsole` UNIX socket
  inside a `0700` runtime directory (`--skiplock` for chroots) during a build.
  (Type `exit` to detach from a live attached session so the console listener
  returns to idle.)
- **Boot & Test**: non-destructively boots generated `.qcow2`, `.img`,
  `.img.zst`, `.img.zstd`, `.img.xz`, `.img.gz`, or `.img.bz2` images (caching unpacked sparse images
  under `<CacheDir>/boot-cache/` so unchanged compressed images skip
  re-decompression, using host `zstd` for `.img.zst`/`.img.zstd`) or non-OS USB/EFI physical drives using bundled OVMF UEFI
  firmware and RAM-backed QEMU `-snapshot` (`graphical` by default, plus
  `gtk`, `sdl`, `spice`, `serial`, and `vnc`, GPU/network/audio/9p/USB-tablet/TPM
  options, optional SSH port forwarding, graphical RAM & vCPU
  sliders defaulting to `min(available/2, 8)` GiB and `min(CPUs/2, 8)` saved as
  `BootMemoryGiB`/`BootCPUs` under `[AppImage]`, preserving the original
  image/drive SHA-256 hash; optional persistent writes toggle for
  `.qcow2`/`.img`, plus interactive serial console input bar with **Send** and
  **Ctrl-C** when `Display Mode = serial`). Also includes **Convert to QCOW2** (host `qemu-img`,
  optional compression, `.sha256` sidecar, overwrite prompt; also available via
  `--headless --action=convert-qcow2 --image=<path> [--compress=true|false]
  [--overwrite]`).
- **Flash USB**: filters strictly to removable USB whole disks (excluding OS
  mounts via `/proc/self/mountinfo` and holder/protected disks), unmounts
  partitions via `udisksctl` (falling back to `umount` / `pkexec umount`), opens
  the block device directly with `O_EXCL` or via `UDisks2` D-Bus `OpenDevice`
  (falling back to `pkexec dd` when `UDisks2` is unavailable), and streams
  `.img`, `.img.zst`, `.img.zstd`, `.img.xz`, `.img.gz`, or `.img.bz2` decompression unprivileged.
  Includes a **Verify** button (`.sha256` sidecar + optional detached `.asc`/`.sig`
  checked against repo `pubkeys/` in an isolated temporary GPG homedir) and a
  collapsible **Install to Disk / Dual-Boot (`vector flash`)** launcher with
  **Dry Run Preview** and host-terminal launch.
- **Cleanup**: selective cleanup tab for Stage 0 workspace targets (`chroots`
  with per-chroot checkboxes from `chroots.json` / `Refresh`, `releases`,
  `ostree`, `images` with per-file checkboxes from `stage0-images.json` /
  `Refresh`, and `logs`, with `fstrim` to reclaim sparse blocks)
  and host targets (`host-images`, `host-logs`, `boot-cache`, plus optional
  host Portage caches `host-binpkgs`, `host-distfiles`, `host-downloads` —
  preserved unless explicitly selected), plus **Wipe Workspace Disk**.
  Unrelated files in Output Dir are always preserved.
- **System Theme**: automatically adapts between dark and light mode via the
  XDG Desktop Portal (`color-scheme`), `GTK_THEME`, `gsettings`, and
  `prefers-color-scheme`.

## Screenshots

Recapture with `./dev/appimage/screenshots.sh` (or `--only=build-dark,build-light,...` for selected tabs).

### Build (Dark Mode)

![Build tab (dark mode)](screenshots/build-dark.png)

### Build (Light Mode)

![Build tab (light mode)](screenshots/build-light.png)

### Boot & Test

![Boot & Test tab](screenshots/boot-test.png)

### Flash USB

![Flash USB tab](screenshots/flash-usb.png)

### Cleanup

![Cleanup tab](screenshots/cleanup.png)

## Default Paths

When launched inside (or stored under) a matrixOS repository containing a
`.matrixos` marker file, the GUI reuses `vector/lib/config` to load
`conf/matrixos.conf` defaults automatically:

- **Cache Dir**: `<ArtifactsRoot>/appimage/cache` (default `out/appimage/cache`)
- **Output Dir**: `Imager.ImagesDir` (default `out/images`)
- **Private Keys Dir**: auto-detected when a non-empty local `private/` repo
  exists inside the checkout (inheriting `Ostree.Gpg` and mounted read-only
  into Stage 0).
- **Local Repo Path**: *not* auto-populated — set **Local Repo Path** (or pass
  `--local-repo=<path>`) to build from your local checkout. Even when left
  empty, running with **Cache Dir** (after symlink resolution) inside a
  user-owned `.matrixos` checkout's `ArtifactsRoot` (default `out/`)
  automatically shares that checkout's `out/seeder/{binpkgs,distfiles,downloads}`
  caches with Stage 0 (`binpkgs` still requires **Private Keys Dir**).

When launched standalone outside any repository, defaults fall back to
`~/matrixos/out/appimage/cache` and `~/matrixos/out/images`.

## How AppImage Builds Differ from Native / Docker Builds (Caches & Reuse)

### 1. Across AppImage (Stage 0) re-runs
- Finished seed chroots, release staging, OSTree repo/commits, and Go build
  caches persist inside `<CacheDir>/workspace.img`
  (`out/appimage/cache/workspace.img`), a **sparse** btrfs raw disk image
  defaulting to **300 GiB** virtual size (allocating only the host blocks
  actually used).
- Increasing **Disk (GiB)** / `--disk-gib` automatically extends the sparse
  file and runs `btrfs filesystem resize max` online inside Stage 0 on the next
  boot (existing disks are never shrunk). In the GUI, click **Grow Disk** /
  **Grow to N GiB** (or **Resize FS** if the file is already larger than the
  filesystem) beside the `workspace.img` free-space readout to grow both the
  sparse image and the contained btrfs filesystem immediately without starting
  a build.
- After each non-interactive Stage 0 run, exact btrfs total/free bytes are
  cached in `<CacheDir>/workspace-space.json` (`0600`) and displayed in both
  the **Stage 0 VM & Storage** sidebar and **Cleanup → Storage Overview**
  (falling back to an estimated `virtual - allocated` figure before the first
  run).
- Re-running the AppImage automatically finds and reuses matching completed
  chroots inside `workspace.img`; they are not deleted unless you explicitly
  clean them via the **Cleanup** tab, `--action=clean`,
  `--action=clean-chroots`, or **Wipe Workspace Disk**.
- `workspace.img` defaults to safe QEMU `cache=writeback`. To trade crash
  safety of the disposable workspace for faster builds (skipping host `fsync`),
  enable **Unsafe workspace disk cache** in the sidebar, set
  `DiskCacheMode=unsafe` under `[AppImage]`, or pass `--disk-cache=unsafe`.
- Inside ephemeral seeder chroots, **Seeder fsync** defaults to disabled
  (`Seeder.FsSync=false`) for faster builds and lower SSD wear:
  `fsync`/`fdatasync`/`sync`/`syncfs`/`sync_file_range` become seccomp no-ops
  while seeding, a final `syncfs` barrier runs before marking a seed complete,
  and a write-ahead dirty marker refuses resuming or releasing any chroot left
  unclean by power loss or `SIGKILL`. Check **Seeder fsync** (or set
  `FsSync=true` under `[Seeder]`, or pass `--seeder-fs-sync=true`) to restore
  normal per-syscall fsync.

### 2. Across host (`dev/build.sh` / `dev/docker/build.sh`) vs AppImage (Stage 0)
- **Shared caches (automatic inside a checkout, or via `Local Repo Path`)**:
  when **Local Repo Path** (or `--local-repo`) is set — or when **Cache Dir**
  (after symlink resolution) resides inside a user-owned `.matrixos` checkout's
  `ArtifactsRoot` (default `out/`) — Stage 0 mounts that checkout's
  `out/seeder/{distfiles,downloads}` (or `Seeder.*Dir` from its
  `conf/matrixos.conf`, confined to the checkout) directly over 9p, and mounts
  its `out/seeder/binpkgs` whenever **Private Keys Dir** is set (local
  `private/` is auto-detected by default). There is no opt-out flag when
  **Cache Dir** is inside a checkout's `ArtifactsRoot` (set **Local Repo Path**
  to override it, or move **Cache Dir** outside `ArtifactsRoot`). Only when **Cache Dir** is outside
  any checkout's `ArtifactsRoot` with no **Local Repo Path** does Stage 0 fall
  back to `<CacheDir>/seeder/{distfiles,downloads}` (and
  `<CacheDir>/seeder/binpkgs` when **Private Keys Dir** is set). For
  `--action=check`, only already-existing cache directories are attached. The
  host log prints `[host] Host seeder caches: ...` at startup for `build` and
  `check`. Stage 0 invokes `./dev/build.sh` (without a positional `all`) for
  `Subcommand=all` and `./vector/vector build <subcmd>` directly for
  `seeds`, `releases`, and `images`.
- **Throwaway-key `binpkgs` isolation**: when running without
  **Private Keys Dir** (unsigned/throwaway keys, e.g. `--private-keys=""`),
  host `out/seeder/binpkgs` is *not* attached to QEMU so throwaway-signed
  packages stay isolated inside `workspace.img` and can never mix into a
  real-key host `binpkgs` cache (`distfiles` and `downloads` remain shared).
- **Why chroots & OSTree are NOT shared with the host**: rootless host/Docker
  chroots under `out/seeder/chroots/` contain subuid-owned (`100000..165535`)
  directories with restrictive modes (for example `0700` `polkit-1`,
  `nullmailer`, `dhcp`) that an unprivileged host QEMU process cannot read or
  `chown` over 9p. Stage 0 therefore keeps its own multi-UID btrfs chroots and
  OSTree repo inside `workspace.img`. You only pay the initial binary unpack
  from shared host `binpkgs` the first time `workspace.img` is empty (or after
  cleaning chroots); subsequent AppImage runs reuse the finished chroots inside
  `workspace.img`.
- **`vector dev enter` scope**: running `vector dev enter` directly on the host
  operates on host/Docker chroots under `out/seeder/chroots/`, not chroots
  stored inside `workspace.img`. To enter chroots or run manual commands inside
  `workspace.img`, use the GUI **Chroot Shell** bar (`Refresh`, **Open
  Chroot**, **Stage 0 Shell**), or run `--headless --action=enter --chroot=<target>` /
  `--headless --action=shell` (when idle) or `--attach --chroot=<target>` /
  `--attach --stage0` (during an active build). For selective CLI cleanup,
  pass `--headless --action=clean --clean-targets=chroots --clean-chroots=<csv>`
  and/or `--clean-targets=images --clean-images=<csv>`.

## Requirements (Runtime)

- **Host QEMU & `zstd`**: launching the Stage 0 MicroVM, **Boot & Test**, and
  **Convert to QCOW2** use your system `qemu-system-x86_64` and `qemu-img`
  (and `zstd` for `.img.zst`/`.img.zstd`). Preflight prints a distro-specific
  install command if missing:
  - Debian/Ubuntu: `sudo apt install qemu-system-x86 qemu-utils zstd`
  - Fedora/RHEL: `sudo dnf install qemu-kvm qemu-img zstd`
  - Arch: `sudo pacman -S qemu-desktop zstd`
  - openSUSE: `sudo zypper install qemu-x86 qemu-tools zstd`
  - Gentoo/matrixOS: `sudo emerge --ask app-emulation/qemu app-arch/zstd`
  - Windows (future): `winget install SoftwareFreedomConservancy.QEMU` / `winget install Facebook.Zstandard`
  - Stage 0's internal VM smoke tests still use Debian QEMU bundled inside
    `rootfs.squashfs`; OVMF UEFI firmware remains bundled in the AppImage.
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

# Include SHA-256 + embedded-repo leak check on the built AppImage (no KVM needed):
./dev/appimage/test.sh --verify-appimage

# Run GUI loading integration test under Xvfb (native or cached Docker helper):
./dev/appimage/test.sh --ui

# Include live headless Stage 0 KVM MicroVM + UI loading checks (implies --verify-appimage):
./dev/appimage/test.sh --live
```

## Run

```bash
# GUI mode:
./out/appimage/matrixOS-Builder-x86_64.AppImage

# Headless environment check (no display required):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=check

# Headless build with a saved INI config (and optional --custom-dir profile):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless \
    --action=build \
    --config=/path/to/matrixos-builder.conf \
    --custom-dir=/path/to/my-profile \
    --out=/path/to/images

# Selective cleanup (add host-binpkgs,host-distfiles,host-downloads to clear Portage caches):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless \
    --action=clean \
    --clean-targets=chroots,releases,ostree,images,logs,host-images,host-logs,boot-cache

# CLI alias for cleaning only Stage 0 seed chroots:
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=clean-chroots

# List chroots inside workspace.img (updates <CacheDir>/chroots.json):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=list-chroots

# Grow sparse workspace.img and strictly expand its btrfs filesystem online (grow-only; requires --disk-gib or --config):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=grow-workspace --disk-gib=400

# Enter a chroot inside workspace.img interactively (when Stage 0 is idle):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=enter --chroot=00-bedrock

# Open a login bash shell in Stage 0 for manual operations (when idle):
./out/appimage/matrixOS-Builder-x86_64.AppImage --headless --action=shell

# Live-attach to a chroot (uses --skiplock) or Stage 0 shell during an active build:
./out/appimage/matrixOS-Builder-x86_64.AppImage --attach [--cache=<dir>] --chroot=00-bedrock
./out/appimage/matrixOS-Builder-x86_64.AppImage --attach [--cache=<dir>] --stage0
```

## Releasing a New AppImage

Releases are automated by
[`.github/workflows/release-appimage.yml`](../../.github/workflows/release-appimage.yml).

1. **Tag and push a versioned `appimage-*` tag** (do **not** manually push
   `appimage-latest` — the workflow excludes it as a trigger and updates it
   automatically):

   ```bash
   git tag appimage-0.1.0 && git push origin appimage-0.1.0
   ```

2. **What CI does on `appimage-*` tag push**:
   - Builds the AppImage with `./dev/appimage/build.sh`.
   - Runs unit tests, SHA-256 verification, and the embedded-repo leak check
     via `./dev/appimage/test.sh --verify-appimage`.
   - Publishes an immutable `appimage-<version>` GitHub Release with generated
     notes and `make_latest: 'false'` (so GitHub's repo-level "Latest" release
     stays pointed at `vector`/OS releases).
   - Force-updates the rolling `appimage-latest` tag (`git tag -f` /
     `git push -f`) and updates the `appimage-latest` release mirror with the
     new `.AppImage` and `.sha256` files, keeping the permanent download URLs
     above current.
   - [`.github/workflows/release-vendor.yml`](../../.github/workflows/release-vendor.yml)
     ignores `appimage-*` tags (`!startsWith(github.event.release.tag_name, 'appimage-')`).

3. **Manual dry-run (`workflow_dispatch`)**: builds, runs
   `./dev/appimage/test.sh --verify-appimage`, and uploads the AppImage +
   `.sha256` as a 7-day workflow artifact without publishing or modifying any
   GitHub Release or tag.

4. **GitHub repository settings**: ensure Actions allows the workflow job's
   `contents: write` permission (not blocked by repo/org policy), and ensure
   any tag protection rulesets do not block `GITHUB_TOKEN` from force-updating
   `appimage-latest`.

Note: existing root (`sudo ./dev/build.sh`), native rootless (`./dev/build.sh`),
and Docker (`./dev/docker/build.sh`) workflows are completely unaffected.
