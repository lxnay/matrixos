<div align="center">

<img src="./dev/appimage/gui/frontend/dist/logo.svg" width="96" alt="matrixOS logo" />

# matrixOS

**Gentoo performance &amp; customizability. OSTree atomic upgrades. Ready for gaming, coding, and building your own OS.**

*`emerge once, deploy everywhere`*

<p>
  <a href="https://images.matrixos.org"><strong>Download Pre-Built Images</strong></a>
  &nbsp;·&nbsp;
  <a href="https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage"><strong>Download matrixOS Builder (AppImage)</strong></a>
  &nbsp;·&nbsp;
  <a href="#installation"><strong>Installation</strong></a>
  &nbsp;·&nbsp;
  <a href="#build-your-own-matrixos"><strong>Build Your Own</strong></a>
</p>

</div>

> [!IMPORTANT]
> **CPU requirement**: matrixOS targets **`x86-64-v3`** CPUs (AVX2 + FMA — Intel Haswell 2013+ or AMD Ryzen 1000+ series). Older CPUs will fail to boot. See [System Requirements](#system-requirements) for details.

<table align="center">
  <tr>
    <td align="center">
      <a href="./screenshots/1.png">
        <img src="./screenshots/1.png" width="320" alt="GNOME Desktop with Steam and GNOME Software" />
      </a>
      <br />
      <sub>GNOME Desktop with Steam &amp; GNOME Software</sub>
    </td>
    <td align="center">
      <a href="./screenshots/2.png">
        <img src="./screenshots/2.png" width="320" alt="System and Flatpak integration" />
      </a>
      <br />
      <sub>System/OS &amp; Flatpak integration</sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <a href="./screenshots/3.png">
        <img src="./screenshots/3.png" width="320" alt="OSTree integration in terminal" />
      </a>
      <br />
      <sub>OSTree atomic upgrades &amp; rollbacks</sub>
    </td>
    <td align="center">
      <a href="./screenshots/4.png">
        <img src="./screenshots/4.png" width="320" alt="Coding and AI workflows" />
      </a>
      <br />
      <sub>Coding &amp; AI workflows</sub>
    </td>
  </tr>
  <tr>
    <td align="center" colspan="2">
      <a href="./screenshots/5.png">
        <img src="./screenshots/5.png" width="320" alt="Additional desktop view" />
      </a>
    </td>
  </tr>
</table>

## Table of Contents

- [What is matrixOS?](#what-is-matrixos)
- [Key Features](#key-features)
- [Available Desktops](#available-desktops)
- [System Requirements](#system-requirements)
- [Download Pre-Built Images](#download-pre-built-images)
- [Installation](#installation)
- [System Management](#system-management)
- [Build Your Own matrixOS](#build-your-own-matrixos)
  - [1. matrixOS Builder — Desktop GUI AppImage (Recommended for Newcomers)](#1-matrixos-builder--desktop-gui-appimage-recommended-for-newcomers)
  - [2. Docker (`dev/docker/`, Debian Trixie Slim) — Best for Servers & CI](#2-docker-devdocker-debian-trixie-slim--best-for-servers--ci)
  - [3. Native Host Builds (Rootless or Root)](#3-native-host-builds-rootless-or-root)
  - [Customizing Your Distro & Pro Reference](#customizing-your-distro--pro-reference)
- [Known Issues](#known-issues)
- [Roadmap](#roadmap)
- [Contributing](#contributing)
- [License](#license)

## What is matrixOS?

**matrixOS** is a Gentoo-based Linux distribution engineered for people who want the **speed and precision of Gentoo** without spending weekends babysitting package rebuilds — and the **bulletproof reliability of OSTree** so an update can never leave your system half-broken.

Your base system is read-only and updated atomically: upgrades apply completely or not at all, and if anything ever feels wrong, you reboot straight back into the previous working deployment in seconds. Better yet, you are never locked out — flip into a mutable environment temporarily when tinkering, or jailbreak all the way to classic Gentoo whenever you want total control.

Whether you just want to **flash an image and game**, **switch between GNOME and COSMIC with one command**, or **spin up your own customized Linux distribution with a point-and-click desktop builder**, matrixOS puts the entire stack in your hands.

> [!NOTE]
> **Disclaimer**: matrixOS is a hobby project created for homelab setups. It is **not** intended for mission-critical production environments. Everything in this repository is provided "AS IS" and comes with **NO WARRANTY**.

### Disambiguation

- [The OG matrixOS](https://matrixos.ca): A Debian-based distribution shipping with Trinity Desktop.
- [MatrixOS](https://github.com/203-Systems/MatrixOS): An Operating System for Software Defined Controllers.

*We need more entropy in this world!*

## Key Features

- **Unbreakable Atomic Upgrades & Instant Rollbacks** — OSTree keeps the OS read-only and applies updates all-or-nothing (`sudo vector upgrade`). Pin known-good deployments or boot straight back into the previous entry (`ostree:1`).
- **Gaming Ready Out of the Box** — Ships with the Steam loader, Lutris, and the latest Mesa and NVIDIA drivers running on `x86-64-v3` binaries.
- **Modern Filesystem & Hardware Controls** — `btrfs` on `/` with `zstd` compression and first-boot auto-resize, `vfat` on `/boot` (`systemd-boot` default), `ntfsplus` driver, plus `coolercontrold` and `liquidctl`.
- **Every App Ecosystem Included** — Flatpak, Snap, AppImage, and Docker ready immediately (run `systemctl enable --now docker` to start Docker).
- **Security Built In** — UEFI SecureBoot support (direct BIOS `db` certificate or Microsoft-signed Shim MOK) and optional LUKS2 root encryption.
- **Full Gentoo Escape Hatch** — Go temporarily mutable with `sudo vector readwrite` on a `*-full` branch to experiment with `emerge`, or permanently convert to classic mutable Gentoo with `sudo vector jailbreak`.

## Available Desktops

Pick your desktop without reinstalling. Each desktop ships as its own OSTree branch:

| Desktop | Branch | Notes |
| --- | --- | --- |
| **GNOME** | `matrixos/amd64/dev/gnome` | Default and most tested. |
| **COSMIC** | `matrixos/amd64/dev/cosmic` | [System76 COSMIC](https://system76.com/cosmic) desktop. |

Switch between desktops anytime with `sudo vector branch switch <ref>` and reboot (list refs with `sudo vector branch remote`).

## System Requirements

| Use Case | CPU | Memory | Storage | Firmware / Notes |
| --- | --- | --- | --- | --- |
| **Running & Installing matrixOS** | `x86-64-v3` (AVX, AVX2, BMI1/2, FMA) | Standard desktop RAM | **32 GB minimum** (64 GB recommended on USB/SSD/NVMe) | UEFI firmware |
| **Building Your Own matrixOS** | `x86-64-v3` by default (customizable via `COMMON_FLAGS` / `-march=` in `build/seeders/*/portage/make.conf` to best fit your hardware) | **32 GB+ recommended** | **~70 GB+ free** (sparse 300 GiB default disk in Builder) | `/dev/kvm` strongly recommended; reflink FS (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`) required for Docker/native builds (*not* required for the AppImage GUI Builder) |

> **Tip**: In **matrixOS Builder**, **Stage 0** VM sliders default to half of available RAM and host CPUs (clamped to **2–256 GiB / 1–128 vCPUs**; falls back to total RAM, or **8 GiB / 4 vCPUs** if unreadable). **Boot & Test** uses the same formula capped at **8 GiB / 8 vCPUs** (**4 GiB / 4 vCPUs** if unreadable).

## Download Pre-Built Images

Images are published in **`raw`** (`.img.xz`, for USB/drive flashing). You can also convert any raw image to **`.img.qcow2`** on demand inside **matrixOS Builder** (**Boot & Test → Convert to QCOW2**), or enable `CreateQcow2=true` in `conf/matrixos.conf` when building.

- **Trusted Image Mirror**: **[images.matrixos.org (Cloudflare)](https://images.matrixos.org)**

> [!TIP]
> Want to try a downloaded image **without touching your drives** — or flash it safely to USB without risking your OS disk? Open it in **[matrixOS Builder](#1-matrixos-builder--desktop-gui-appimage-recommended-for-newcomers)** using the **Boot & Test** (RAM-snapshot UEFI QEMU) and **Flash USB** tabs.

### Public Keys

Verify downloaded images and OSTree commits against these keys:

- **GPG (OSTree, Images)**: `DC474F4CBD1D3260D9CC6D9275DD33E282BE47CE`
- **SecureBoot Fingerprint**: `sha256 Fingerprint=38:02:D7:FC:A7:6F:08:04:9C:7F:D5:D7:AF:9A:24:6C:9B:C2:28:F3:45:99:7B:DF:79:EE:F3:35:0A:81:87:1B`

## Installation

### Option 1: Flash a USB or Target Drive

**Easiest (GUI)**: Use the **Flash USB** tab in [matrixOS Builder](#1-matrixos-builder--desktop-gui-appimage-recommended-for-newcomers). It strictly filters to removable USB whole disks (blocking OS drives), unmounts mounted drive/partitions automatically, and streams `.img`, `.img.xz`, `.img.gz`, or `.img.bz2` decompression safely.

**CLI**: Download the `.img.xz` image and its `.sha256` checksum, verify, decompress, and write with `dd`:

```shell
sha256sum -c matrixos_amd64_dev_gnome-DATE.img.xz.sha256
xz -d matrixos_amd64_dev_gnome-DATE.img.xz
sudo dd if=matrixos_amd64_dev_gnome-DATE.img of=/dev/sdX bs=4M status=progress conv=fsync
```

### Option 2: Install to Another Drive from Live matrixOS

Once booted into matrixOS (for example, from a USB stick), use the built-in installer to partition, format, and copy the running system to a target drive:

> [!WARNING]
> This will permanently wipe the target drive!

```shell
sudo vector flash
```

If you are partitioning manually, **strict adherence** to the following GPT layout is required:

1. **ESP Partition**: Type `ef00` | GUID: `C12A7328-F81F-11D2-BA4B-00A0C93EC93B`
2. **`/boot` Partition**: Type `ea00` | GUID: `BC13C2FF-59E6-4262-A352-B275FD6F7172`
3. **`/` Partition**: Type `8304` | GUID: `4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709`

### First-Boot Setup & Default Credentials

Default image credentials:

- **`root`**: password `matrix`
- **`matrix`** (UID=1000): password `matrix`
- **LUKS passphrase** (if encrypted): `MatrixOS2026Enc`

> [!WARNING]
> **Change these credentials immediately.** The defaults above are publicly documented and must not be left in place. Log in as `root` after first boot and run `vector setupOS` to set new passwords and a LUKS passphrase before connecting to any network.

Log in as `root` (from a VT or desktop terminal — `vector setupOS` requires `USER=root` because `usermod` moves the default user's home directory) and launch the first-boot wizard:

```shell
vector setupOS
```

The wizard will:

- Set the LUKS encryption password (if you used encryption).
- Optionally rename the default `matrix` user.
- Set the user and `root` passwords.
- Configure localization (locale, timezone, hostname, and keyboard mapping) and update AccountsService.
- Detect Windows installations (when using GRUB) and register the matrixOS UEFI boot entry.

To enable Docker:

```shell
systemctl enable --now docker
```

### UEFI SecureBoot

matrixOS supports SecureBoot in two ways:

1. **UEFI BIOS Enrollment**: Enroll `matrixos-secureboot-cert.pem` directly into your UEFI BIOS as an **Authorized Signature (`db`)** so firmware trusts the matrixOS bootloader and kernel directly.
2. **Shim MOK Enrollment**: Enroll `matrixos-secureboot-mok.der` as a **Machine Owner Key (MOK)** via the Shim MOK Manager at first boot. `shim` itself is signed by Microsoft (2011 and 2023), allowing it to boot on most hardware and validate subsequent stages with your MOK.

## System Management

matrixOS uses OSTree for atomic updates. Most commands require `sudo` (except `vector setupOS`, which must be run logged in as `root`).

### `vector` User Command Reference

| Command | Description |
| --- | --- |
| `vector upgrade` | Pull and deploy the latest OS update. |
| `vector flash` | Install matrixOS to a block device. |
| `vector setupOS` | First-boot wizard (LUKS, user/root passwords, localization, boot entry; run logged in as `root`). |
| `vector readwrite` | Temporarily unlock the OS (transient until reboot; use `--permanent` for hotfix mode until next upgrade). |
| `vector jailbreak` | Permanently convert to a standard mutable Gentoo system. |
| `vector branch show` | Show the currently booted deployment. |
| `vector branch deployment` | Show all local deployments. |
| `vector branch pin <idx>` | Pin a deployment to preserve it. |
| `vector branch unpin <idx>` | Unpin a previously pinned deployment. |
| `vector branch remote` | List remote branches available. |
| `vector branch local` | List local branches. |
| `vector branch switch <ref>` | Switch to a different OS branch. |
| `vector kargs add <karg>...` | Add kernel arguments to all boot entries. |
| `vector kargs rm <karg>...` | Remove kernel arguments from all boot entries. |
| `vector cfg get <key>...` | Print config values as `key=value` lines (script-friendly). |

### Upgrades

```shell
sudo vector upgrade
```

Useful flags: `--pretend` (preview without applying), `-y` (skip prompts), `--update-bootloader` (update bootloader binaries), `--force` (upgrade even if up to date).

### Rollbacks

If an update ever misbehaves, simply select the previous boot entry (`ostree:1`). Manage deployments anytime:

```shell
sudo vector branch show         # Show the currently booted deployment.
sudo vector branch deployment   # Show all local deployments.
sudo vector branch pin 1        # Pin deployment 1.
sudo vector branch unpin 1      # Unpin deployment 1.
```

### Branch Switching

```shell
sudo vector branch remote       # List remote branches available.
sudo vector branch local        # List local branches.
sudo vector branch switch matrixos/amd64/dev/cosmic   # Switch to a new branch.
reboot
```

### Mutability & Jailbreaking

- **Temporary Mutability**: `sudo vector readwrite` unlocks the OS transiently until reboot; pass `--permanent` to enable hotfix mode until the next upgrade. Switch to a `*-full` OSTree branch before running `emerge`.
- **Permanent Jailbreak**: Want a classic, fully mutable Gentoo install to modify system files, compile custom kernels, or manage everything with Portage?
  - **Warning:** This is a **one-way process**. Once you jailbreak, you cannot return to automatic OSTree updates and you maintain the system yourself.
  - List available branches: `sudo vector branch remote`
  - Switch to the `-full` branch and reboot: `sudo vector branch switch <branch>-full && reboot`
  - Run the jailbreak: `sudo vector jailbreak`

## Build Your Own matrixOS

Want to roll your own spin, strip packages, bake in your own configs, or run private signed builds? Pick the workflow that fits you best:

| Method | Best For | Host Setup Required | Key Highlights |
| --- | --- | --- | --- |
| **[matrixOS Builder (AppImage)](#1-matrixos-builder--desktop-gui-appimage-recommended-for-newcomers)** | **Newcomers & desktop users** | **None for building** (zero `sudo`, no `/etc/subuid`, no Docker) | Full desktop GUI + `--headless` CLI, isolated Stage 0 MicroVM, built-in **Boot & Test** and **Flash USB** |
| **[Docker (`dev/docker/`)](#2-docker-devdocker-debian-trixie-slim--best-for-servers--ci)** | **Servers, homelabs & CI** | Docker + reflink FS | Hardened rootless Debian Trixie slim container, zero effective/permitted/inheritable caps for `builder` (`CapBnd` locked to `SETUID`/`SETGID`), default-deny seccomp allowlist |
| **[Native Host (`dev/build.sh`)](#3-native-host-builds-rootless-or-root)** | **Distro & seeder developers** | One-time `sudo ./dev/install.sh` + reflink FS | Fastest local edit-build-test loop, direct `vector dev enter` & `vector dev vm -interactive` debugging |

---

### 1. matrixOS Builder — Desktop GUI AppImage (Recommended for Newcomers)

**No `sudo` for builds. No `/etc/subuid`. No `dockerd`. No AppArmor or cgroup tweaks.** Just download one self-contained AppImage, launch it, and build, boot-test, inspect, and flash your own matrixOS from a clean desktop app — or drive the exact same binary with `--headless` in a terminal or CI. *(Flashing may prompt via Polkit/`pkexec` for device access or unmounting, and booting raw physical drives requires read permission on the device node.)*

<table align="center">
  <tr>
    <td align="center">
      <a href="./dev/appimage/screenshots/build-dark.png">
        <img src="./dev/appimage/screenshots/build-dark.png" width="380" alt="matrixOS Builder Build tab (dark mode)" />
      </a>
      <br />
      <sub><strong>Build</strong> — Pipeline controls, live console, RAM/vCPU sliders &amp; Chroot Shell</sub>
    </td>
    <td align="center">
      <a href="./dev/appimage/screenshots/boot-test.png">
        <img src="./dev/appimage/screenshots/boot-test.png" width="380" alt="matrixOS Builder Boot & Test tab" />
      </a>
      <br />
      <sub><strong>Boot &amp; Test</strong> — One-click UEFI QEMU in RAM-snapshot mode</sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <a href="./dev/appimage/screenshots/flash-usb.png">
        <img src="./dev/appimage/screenshots/flash-usb.png" width="380" alt="matrixOS Builder Flash USB tab" />
      </a>
      <br />
      <sub><strong>Flash USB</strong> — Removable-only safety filter &amp; streaming decompression</sub>
    </td>
    <td align="center">
      <a href="./dev/appimage/screenshots/cleanup.png">
        <img src="./dev/appimage/screenshots/cleanup.png" width="380" alt="matrixOS Builder Cleanup tab" />
      </a>
      <br />
      <sub><strong>Cleanup</strong> — Storage overview &amp; selective per-item workspace pruning</sub>
    </td>
  </tr>
</table>

#### Why Start with matrixOS Builder?

- **Isolated Build Environment** — Seed chroots, release staging, and OSTree commits live inside a bundled **Stage 0 Debian Trixie MicroVM** (QEMU/KVM) with a persistent sparse btrfs `workspace.img` (300 GiB virtual default; only uses disk blocks you actually write). Exported images, logs, `boot-cache`, and (inside a `.matrixos` checkout) shared Portage caches remain on the host (host `binpkgs` requires `Private Keys Dir`).
- **Point-and-Click Pipeline Control** — Pick stages and flavors, validate compatible bootloader / boot-FS pairs, configure LUKS2 root encryption and OSTree GPG signing (auto-enabled when `Private Keys Dir` is set — auto-detected from a non-empty local `private/` — for custom signing keys; Stage 0 otherwise generates throwaway example keys if enabled manually), and load/save reusable `.conf` INI profiles.
- **Smart Live Resource Controls** — Graphical RAM and vCPU sliders for both **Stage 0** and **Boot & Test** VMs (range max defaulting to host hardware bounds, expandable via number input up to 256 GiB / 128 vCPUs with free-RAM warnings and safe dynamic defaults), live-refreshing free host RAM and `workspace.img` free-space indicators, and one-click **Grow Disk** / **Resize FS** when idle (runs an online btrfs resize inside Stage 0).
- **Built-In Boot & Test + QCOW2 Converter** — Launch generated `.qcow2`, `.img`, `.img.xz`, `.img.gz`, or `.img.bz2` images (with cached sparse decompression) or non-OS USB/EFI drives using bundled OVMF UEFI firmware, or convert raw/compressed images into `.img.qcow2` (with `.sha256` checksum) using bundled `qemu-img`. Defaults to **Graphical Window** and non-destructive **RAM snapshot** mode so your original image hash is never modified.
- **Safe USB Flashing** — The **Flash USB** tab shows only removable non-OS USB whole disks, unmounts mounted drive/partitions (`udisksctl` with `umount`/`pkexec umount` fallback), opens the target exclusively (direct `O_EXCL` or Polkit-authorized `UDisks2` D-Bus `OpenDevice`, with `pkexec dd` fallback when `UDisks2` is unavailable), and streams decompression unprivileged.
- **Interactive Shells & Selective Cleanup** — Jump straight into any workspace chroot (**Open Chroot**) or a **Stage 0 Shell** (even live-attached during a running build), and selectively prune `chroots`, `releases`, `ostree`, `images`, `logs`, `host-images`, `host-logs`, and `boot-cache` with `fstrim` — plus optional host Portage cache cleanup (`host-binpkgs`, `host-distfiles`, `host-downloads`, preserved unless selected).
- **Automatic Dark & Light Mode** — Follows your desktop `prefers-color-scheme`.

#### Download & Run

Requires GTK 3 and WebKitGTK 4.1 (`libwebkit2gtk-4.1-0`) for the GUI (or pass `--headless` with no display required). `/dev/kvm` read/write access is strongly recommended (falls back to slow TCG emulation if unavailable).

```shell
curl -fLO https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage
curl -fLO https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256
sha256sum -c matrixOS-Builder-x86_64.AppImage.sha256
chmod +x matrixOS-Builder-x86_64.AppImage
./matrixOS-Builder-x86_64.AppImage
```

#### Build the AppImage Locally

```shell
./dev/appimage/build.sh
./out/appimage/matrixOS-Builder-x86_64.AppImage
```

Learn more in [dev/appimage/README.md](dev/appimage/README.md) (headless CLI flags, cache sharing, and chroot attach) and [docs/designs/appimage-builder.md](docs/designs/appimage-builder.md) (architecture & security design).

---

### 2. Docker (`dev/docker/`, Debian Trixie Slim) — Best for Servers & CI

For build servers, homelabs, fresh machines, or CI pipelines, use the portable, non-privileged **Debian Trixie slim** container under [dev/docker/](dev/docker/README.md). It mounts the repository directly at `/matrixos` (reading `conf/matrixos.conf` and `conf/matrixos.conf.d/*.conf`), runs with `cgroup: private`, drops `builder` to zero effective/permitted/inheritable capabilities (`CapBnd` locked to `SETUID`/`SETGID`, after dropping startup-only caps) under a default-deny seccomp allowlist, and passes `/dev/kvm` through for VM smoke tests:

```shell
./dev/docker/build.sh
```

See [dev/docker/README.md](dev/docker/README.md) for stage-by-stage examples (`seeds`, `releases`, `image`) and rebuilding the container, and [docs/designs/rootless-build.md](docs/designs/rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker) for security boundary and nested-virtualization tradeoffs.

---

### 3. Native Host Builds (Rootless or Root)

Run builds directly on a Linux host for the fastest local iteration, `vector dev enter`, and graphical `vector dev vm -interactive` debugging. For rootless native builds, run the idempotent one-time setup script as root:

```shell
sudo ./dev/install.sh
```

Verify prerequisites anytime as a regular user with `./dev/install.sh --check` or `./vector/vector dev check`. `dev/install.sh` requires a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`) and checks CPU virtualization / `/dev/kvm` access (warning with nested-virtualization hints for AMD Ryzen / Intel hosts when unavailable).

- **Rootless seeding**: `./dev/build.sh seeds` (or `./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose`)
- **Rootless releases**: `./dev/build.sh releases` (or `./dev/build.sh releases --only-seeders=00-bedrock,10-server --verbose`)
- **Single rootless release**: `./dev/build.sh release --ref <branch> --chroot-dir <src> --image-dir <dst>`
- **Rootless images**: `./dev/build.sh images --local-ostree`
- **Single rootless image**: `./dev/build.sh image --ref <branch> --local-ostree`
- **Full rootless pipeline**: `./dev/build.sh` (or `./dev/build.sh all`)
- **Resume**: `./dev/build.sh --resume` (or `./dev/build.sh seeds --resume`)
- **Force specific steps**: `--force-release`, `--force-images`, `--only-images`
- **Legacy root mode**: Running `sudo ./dev/build.sh ...` remains supported on the same unified code path (`dev/build.sh` skips `dev/install.sh --check` when `id -u` is `0`).

See [build/README.md](build/README.md) and [docs/designs/rootless-build.md](docs/designs/rootless-build.md) for architecture details.

---

### Customizing Your Distro & Pro Reference

The build pipeline flows through three stages: **Seeder → Releaser → Imager** (`build/` → `release/` → `image/`).

#### Customization Directories

- **`build/seeders/`**: Build layers (`00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`), each defining packages and settings for that layer.
- **`release/`**: Release configuration.
  - **`hooks/`**: Scripts running at different release stages.
  - **`services/`**: Systemd services to enable, disable, or mask.
  - *Pattern*: `hooks/` and `services/` follow `OSNAME/ARCH/SEEDER_NAME.{sh,conf}` without the numeric prefix (e.g., `matrixos/amd64/gnome.sh`, `matrixos/amd64/cosmic.conf`).
- **`image/`**: Image creation configuration.
  - **`hooks/`**: Scripts for partition setup, bootloader install, etc.

#### Configuration Rules

Base configuration lives in `conf/matrixos.conf`; client-side tooling (such as `vector upgrade`) overlays `conf/client.conf`.

- **Project Info**: OS name, architecture, git repositories.
- **Paths**: Directories for logs, downloads, and output artifacts.
- **Keys**: Paths to GPG and SecureBoot keys.
- **Component Settings**: Specific configs for Seeder, Releaser, and Imager.

> [!IMPORTANT]
> If you fork this repository to customize builds, update `GitRepo` in `conf/matrixos.conf` to point to your fork.

#### Build Resource Management (`[Seeder]`)

The Seeder supports parallel builds with fine-grained resource control under `[Seeder]` in `conf/matrixos.conf`:

| Setting | Shipped Default | Description |
| --- | --- | --- |
| `Parallelism` | `2` | Number of seed builds to run concurrently. |
| `MaxMemoryGiB` | `0` (all) | Maximum total memory (GiB) across all workers. Each worker gets `MaxMemoryGiB / Parallelism`. |
| `MaxCores` | `0` (all) | Maximum CPU cores across all workers. Each worker gets `MaxCores / Parallelism`. |
| `CoresMultiplier` | `1.5` | CPU cores oversubscription multiplier (shipped in `conf/matrixos.conf`; unset code fallback is `1.0`). Values > 1.0 allow overlapping cpuset ranges, useful when build load is asymmetric or when using cgroups with soft CPU limits. |

Resource limits are enforced via cgroups v2 when `Parallelism` > 1, `MaxMemoryGiB` > 0, or `MaxCores` > 0 (using a direct delegated parent cgroup or systemd user scope when running rootless, with soft env-var fallback if unavailable).

#### `vector` Build & Dev Command Reference

| Command | Description |
| --- | --- |
| `vector build all` | Run the full pipeline (`seeds` → `releases` → `images` → `janitor` → optional CDN push). |
| `vector build seeds` | Run the seeding stage. |
| `vector build release` | Run a single release. |
| `vector build releases` | Run all releases. |
| `vector build image` | Build a single image. |
| `vector build images` | Build all images. |
| `vector dev enter <name>` | Enter a build chroot. |
| `vector dev janitor` | Clean up build artifacts. |
| `vector dev check` | Verify host has required tools/data. |
| `vector dev vm` | Test a generated image with QEMU (`--snapshot` prefers a RAM `tmpfs` overlay to preserve the image hash; enabled automatically by `smoke.sh`; auto-unlocks LUKS in non-interactive mode when `Imager.Encryption=true` or `-luks_key` is set). |
| `vector cfg get <key>...` | Print config values as `key=value` lines (script-friendly). |

Run `vector <command> --help` for the full flag list on any command.

## Known Issues

### GNOME fractional scaling

If GNOME only offers 100% or 200% scaling, enable fractional scaling:

```shell
gsettings set org.gnome.mutter experimental-features "['scale-monitor-framebuffer']"
```

### NVIDIA drivers and `nouveau` conflict

If `nouveau` loads despite NVIDIA drivers being present:

```shell
sudo vector kargs add modprobe.blacklist=nouveau
sudo vector kargs add rd.driver.blacklist=nouveau
```

## Roadmap

The current focus is on **User Friendliness (Milestone 3)** and **New Technologies (Milestone 4)**.

### Milestone 4 (Future)

- [x] Rewrite core tooling in Go (`vector`) — completed (user-facing and build/dev commands migrated).
- [x] Implement proper CI/CD pipelines and testing.
- [ ] Migrate to `bootc` or wrapper on top of `ostree` + UKI support, moving away from direct `ostree` usage.

## Contributing

Contributions are welcome! See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines.

- **Code**: Helping with the migration to `bootc` or improving CLI/GUI tooling.
- **Resources**: Mirrors for images/OSTree repo and compute power for builds.
- **Donations**: Please donate to [Gentoo Linux](https://gentoo.org/donate).

## License

First-party code is released under the **BSD 2-Clause "Simplified" License**. See [LICENSE](LICENSE) for the full text. Third-party applications retain their respective licenses.
