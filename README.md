<div align="center">

<img src="./dev/appimage/gui/frontend/dist/logo.svg" width="96" alt="matrixOS logo" />

# matrixOS

**Gentoo performance &amp; customizability. OSTree atomic upgrades. Ready for gaming, coding, and building your own OS.**

Spin up your own custom, upgrade-safe Linux OS in minutes — by hand or with your favorite AI coding agent (**Claude Code**, **Codex**, **Antigravity**) using <a href="docs/custom-images.md">declarative image profiles</a> and built-in agent skills.

*`one prompt to deploy your OS everywhere`*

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
> **CPU requirement**: matrixOS targets **`x86-64-v3`** CPUs (AVX2 + FMA — Intel Haswell 2013+ or AMD Ryzen 1000+ series). Older CPUs will fail to boot.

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
  - [1. matrixOS Builder (AppImage)](#1-matrixos-builder-appimage)
  - [2. Docker (`dev/docker/`)](#2-docker-devdocker)
  - [3. Native Host Builds](#3-native-host-builds)
  - [Customizing Your Distro](#customizing-your-distro)
  - [Built-in Agent Skills](#built-in-agent-skills)
- [Known Issues](#known-issues)
- [Contributing](#contributing)
- [License](#license)

## What is matrixOS?

**matrixOS** is a Gentoo-based Linux distribution with OSTree atomic upgrades. You get `x86-64-v3` Gentoo binaries without maintaining builds locally, a read-only base OS that rolls back cleanly if an update breaks, and a full escape hatch back to classic mutable Gentoo whenever you want it.

> [!NOTE]
> **Disclaimer**: matrixOS is a hobby project for homelab setups — not intended for mission-critical production environments. Provided "AS IS" with **NO WARRANTY**.

### Disambiguation

- [The OG matrixOS](https://matrixos.ca) — Debian-based distribution with Trinity Desktop.
- [MatrixOS](https://github.com/203-Systems/MatrixOS) — Operating System for Software Defined Controllers.

*We need more entropy in this world!*

## Key Features

- **Atomic upgrades & rollbacks** — Read-only OSTree base OS updated all-or-nothing with `sudo vector upgrade`.
- **Gaming ready** — Steam, Lutris, Mesa, and NVIDIA drivers built for `x86-64-v3`.
- **Modern defaults** — `btrfs` on `/` with auto-resize and `systemd-boot` on UEFI.
- **Apps your way** — Flatpak, Snap, AppImage, and Docker ready out of the box.
- **Security built in** — UEFI SecureBoot (BIOS `db` or Shim MOK) and optional LUKS2 root encryption.
- **Gentoo escape hatch** — Go temporarily mutable with `sudo vector readwrite`, or convert permanently with `sudo vector jailbreak`.

## Available Desktops

Switch desktops anytime without reinstalling — each ships as its own OSTree branch:

| Desktop | Branch | Notes |
| --- | --- | --- |
| **GNOME** | `matrixos/amd64/dev/gnome` | Default and most tested. |
| **COSMIC** | `matrixos/amd64/dev/cosmic` | [System76 COSMIC](https://system76.com/cosmic) desktop. |
| **KDE Plasma** | `matrixos/amd64/dev/kde` | KDE Plasma desktop. |

## System Requirements

| Use Case | CPU | Memory | Storage | Notes |
| --- | --- | --- | --- | --- |
| **Running & Installing** | `x86-64-v3` (AVX2, FMA) | Standard desktop RAM | **32 GB min** (64 GB recommended) | UEFI firmware |
| **Building** | `x86-64-v3` default (configurable) | **32 GB+ recommended** | **~70 GB+ free** | `/dev/kvm` strongly recommended; reflink FS needed for Docker/native builds (*not* for the AppImage) |

## Download Pre-Built Images

Images ship as raw **`.img.zst`** files (legacy `.img.xz` is also supported). You can convert any image to `.img.qcow2` inside **matrixOS Builder**, or enable `CreateQcow2=true` in `conf/matrixos.conf` when building.

- **Mirror**: **[images.matrixos.org](https://images.matrixos.org)**

### Public Keys

- **GPG (OSTree & images)**: `DC474F4CBD1D3260D9CC6D9275DD33E282BE47CE`
- **SecureBoot Fingerprint**: `sha256 Fingerprint=38:02:D7:FC:A7:6F:08:04:9C:7F:D5:D7:AF:9A:24:6C:9B:C2:28:F3:45:99:7B:DF:79:EE:F3:35:0A:81:87:1B`

## Installation

### Option 1: Flash a USB Drive

**GUI (easiest)**: Open the image in the **Flash USB** tab of [matrixOS Builder](#1-matrixos-builder-appimage).

**CLI**:

```shell
sha256sum -c matrixos_amd64_dev_gnome-DATE.img.zst.sha256
zstd -d matrixos_amd64_dev_gnome-DATE.img.zst
sudo dd if=matrixos_amd64_dev_gnome-DATE.img of=/dev/sdX bs=4M status=progress conv=fsync
```

### Option 2: Install from Live matrixOS

> [!WARNING]
> This wipes the target drive!

```shell
sudo vector flash
```

If partitioning manually, use this exact GPT layout:

1. **ESP**: Type `ef00` | GUID `C12A7328-F81F-11D2-BA4B-00A0C93EC93B`
2. **`/boot`**: Type `ea00` | GUID `BC13C2FF-59E6-4262-A352-B275FD6F7172`
3. **`/`**: Type `8304` | GUID `4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709`

### First-Boot Setup & Default Credentials

- **`root`**: `matrix`
- **`matrix`** (UID 1000): `matrix`
- **LUKS** (if encrypted): `MatrixOS2026Enc`

> [!WARNING]
> Change these immediately before connecting to any network.

Log in directly as `root` (not via `sudo`) and run the first-boot wizard:

```shell
vector setupOS
```

To enable Docker:

```shell
systemctl enable --now docker
```

### UEFI SecureBoot

- **BIOS enrollment**: Add `matrixos-secureboot-cert.pem` as an Authorized Signature (`db`).
- **Shim MOK**: Enroll `matrixos-secureboot-mok.der` via the Shim MOK Manager on first boot.

## System Management

Most `vector` commands need `sudo` (run `vector setupOS` logged in directly as `root`). Run `vector <command> --help` for full flags.

### Upgrades & Rollbacks

```shell
sudo vector upgrade             # Pull and deploy the latest OS update
sudo vector branch show         # Show booted deployment
sudo vector branch deployment   # List local deployments
sudo vector branch pin 1        # Pin deployment 1
sudo vector branch unpin 1      # Unpin deployment 1
```

If an update misbehaves, select the previous boot entry (`ostree:1`).

### Switching Desktops

```shell
sudo vector branch remote
sudo vector branch switch matrixos/amd64/dev/cosmic
reboot
```

### Kernel Arguments & Config

```shell
sudo vector kargs add <karg>...
sudo vector kargs rm <karg>...
vector cfg get <key>...
```

### Mutability & Jailbreaking

- **Temporary**: `sudo vector readwrite` unlocks the OS until reboot (add `--permanent` to keep it until the next upgrade). Switch to a `*-full` branch before running `emerge`.
- **Permanent (one-way)**: Switch to a `*-full` branch, reboot, and run `sudo vector jailbreak` to convert to classic mutable Gentoo without OSTree updates.

## Build Your Own matrixOS

Pick the workflow that fits you:

| Method | Best For | Host Setup |
| --- | --- | --- |
| **[matrixOS Builder (AppImage)](#1-matrixos-builder-appimage)** | Newcomers & desktop users | None for builds (no `sudo`, `/etc/subuid`, or Docker) |
| **[Docker (`dev/docker/`)](#2-docker-devdocker)** | Servers, homelabs & CI | Docker + reflink FS |
| **[Native Host (`dev/build.sh`)](#3-native-host-builds)** | Distro developers | One-time `sudo ./dev/install.sh` + reflink FS |

---

### 1. matrixOS Builder (AppImage)

No `sudo` for builds, no Docker, no host prep. One self-contained AppImage to build, test, and flash matrixOS — or run headless with `--headless`.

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

- **Minimal host setup** — Builds run in a Stage 0 microVM using your system QEMU/KVM (preflight tells you the exact install command if missing).
- **Point-and-click pipeline** — Pick stages, flavors, bootloader, LUKS2, GPG signing, VM limits, custom compile flags (`CFLAGS`/`CXXFLAGS`/`CPU_FLAGS_X86`), per-seed extra packages, and `--force-seeds`.
- **Boot & Test** — Launch images in UEFI QEMU (with GPU/network/audio/9p/TPM hardware options) or convert raw images to `.img.qcow2`.
- **Safe USB flashing** — Removable USB drives only, automatic unmount, streaming decompression.
- **Shells & cleanup** — Open a chroot or Stage 0 shell anytime, grow disk, and prune workspace caches.

#### Download

- **[matrixOS-Builder-x86_64.AppImage](https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage)** ([SHA256](https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256))

Mark it executable (`chmod +x`) and run it. For building from source, headless CLI usage, and architecture details, see [dev/appimage/README.md](dev/appimage/README.md) and [docs/designs/appimage-builder.md](docs/designs/appimage-builder.md).

---

### 2. Docker (`dev/docker/`)

Hardened rootless Debian Trixie container for build servers, homelabs, and CI:

```shell
./dev/docker/build.sh
```

See [dev/docker/README.md](dev/docker/README.md) for per-stage commands and security details, and [docs/designs/rootless-build.md](docs/designs/rootless-build.md#architectural-tradeoffs-native-in-docker-vs-stage-0-vm-in-docker) for nested-virtualization tradeoffs.

---

### 3. Native Host Builds

Fastest option for local distro development on a reflink-capable Linux host (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`).

One-time rootless host setup:

```shell
sudo ./dev/install.sh
```

Run the full rootless pipeline (or prepend `sudo` for legacy root mode):

```shell
./dev/build.sh
```

See [build/README.md](build/README.md) and [docs/designs/rootless-build.md](docs/designs/rootless-build.md) for individual stages (`seeds`, `releases`, `images`), `--resume`, and architecture details.

---

### Customizing Your Distro

- **Fast, no-seeding image customization (`--custom-dir`)** — Drop `profile.conf` (hostname, `kargs`), `usr/`/`opt/` (`systemd-sysext`), `etc/` (OSTree 3-way merge), and `flatpaks.txt` (bundled offline or first-boot) into a folder and build from any prebuilt OSTree branch. Everything survives `vector upgrade` and `vector branch`. See [docs/custom-images.md](docs/custom-images.md).
- **Full OS / flavor builds** — The pipeline flows through three stages: **Seeder → Releaser → Imager**.
  - **`build/seeders/`** — Build layers (`00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`, `22-kde`) and Portage configs.
  - **`release/`** — Release `hooks/`, systemd `services/` (`OSNAME/ARCH/SEEDER_NAME.{sh,conf}`), and optional multi-variant overlays under `release/variants/` (1 seed → N OSTree branches; see [docs/release-variants.md](docs/release-variants.md)).
  - **`image/`** — Image creation `hooks/` and bootloader configs.
  - **`conf/matrixos.conf`** — Base build config, paths, keys, `[Seeder]` resource limits, custom compile-flag overrides, `[Seeder.ExtraPackages]`, and `Imager.CustomDir`.

> [!IMPORTANT]
> If you fork this repository to customize builds, update `GitRepo` in `conf/matrixos.conf` to point to your fork.

Run `vector build --help` or `vector dev --help` for CLI options (`seeds`, `releases`, `images`, `enter`, `janitor`, `check`, `vm`).

### Built-in Agent Skills

matrixOS ships 10 built-in agent skills under `.agents/skills/` ready for **Claude Code**, **Codex**, and **Antigravity**:

| Skill | What it automates |
| --- | --- |
| [`matrixos-custom-flavor`](.agents/skills/matrixos-custom-flavor/SKILL.md) | Custom images (`--custom-dir`), release variants, derived seeds, and new flavors |
| [`matrixos-seeding`](.agents/skills/matrixos-seeding/SKILL.md) | Rootless Gentoo stage3 seeding, inspection, resuming, and cleanup |
| [`matrixos-docker-build`](.agents/skills/matrixos-docker-build/SKILL.md) | Hardened rootless Docker / Compose build pipeline (`dev/docker/`) |
| [`matrixos-appimage-builder`](.agents/skills/matrixos-appimage-builder/SKILL.md) | Running, automating (`--headless`/`--attach`), building, and testing the AppImage |
| [`matrixos-appimage-screenshots`](.agents/skills/matrixos-appimage-screenshots/SKILL.md) | Recapturing and visually verifying AppImage GUI screenshots |
| [`matrixos-cloudflare-r2`](.agents/skills/matrixos-cloudflare-r2/SKILL.md) | One-shot Cloudflare R2 CDN bucket, scoped S3 key, `rclone`, and mirror setup |
| [`matrixos-keys-and-fork`](.agents/skills/matrixos-keys-and-fork/SKILL.md) | Fork config, `private/` GPG & SecureBoot keys, and key isolation |
| [`matrixos-image-vm-flash`](.agents/skills/matrixos-image-vm-flash/SKILL.md) | Building images, QEMU/OVMF VM tests, `vector flash`, and `setupOS` |
| [`matrixos-system-admin`](.agents/skills/matrixos-system-admin/SKILL.md) | Atomic upgrades, rollbacks, branches, `kargs`, `systemd-sysext`, `readwrite`, and `jailbreak` |
| [`matrixos-build-server`](.agents/skills/matrixos-build-server/SKILL.md) | Unattended `vector build all`, janitor retention, static deltas, and Docker mail |

## Known Issues

### NVIDIA drivers and `nouveau` conflict

If `nouveau` loads despite NVIDIA drivers being present:

```shell
sudo vector kargs add modprobe.blacklist=nouveau
sudo vector kargs add rd.driver.blacklist=nouveau
```

## Contributing

Contributions are welcome! See [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines.

- **Code**: Improving OSTree release/imager tooling, custom flavors, or CLI/GUI workflows.
- **Resources**: Mirrors for images/OSTree repo and compute power for builds.
- **Donations**: Please donate to [Gentoo Linux](https://gentoo.org/donate).

## License

First-party code is released under the **BSD 2-Clause "Simplified" License**. See [LICENSE](LICENSE) for the full text. Third-party applications retain their respective licenses.
