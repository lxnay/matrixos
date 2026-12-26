# 👋 Welcome to matrixOS

matrixOS is a Gentoo-based Linux distribution that blends the power and customizability of Gentoo with the reliability of OSTree atomic upgrades. It leverages OSTree to provide **Atomicity** and **Immutability** guarantees, ensuring that updates are applied entirely or not at all, and the base system remains read-only to prevent accidental damage.

It comes with Flatpak, Snap, and Docker ready to go out of the box.

Our two main goals are:

- **Reliability**: Providing a stable, immutable base system through OSTree, which allows for atomic upgrades and rollbacks.
- **Gaming-Friendly**: Shipping with the Steam loader, Lutris, and optimizations to get you gaming on both NVIDIA and AMD GPUs with minimal fuss.

...and our motto is: `emerge once, deploy everywhere`.

TL;DR: Download from: [Cloudflare](https://images.matrixos.org)

> **CPU requirement**: matrixOS requires an `x86-64-v3` CPU (AVX2 + FMA — Intel Haswell 2013+ or AMD Ryzen 1000+ series). Older hardware will fail to boot. See [Prerequisites](#-prerequisites) for details.

## Table of Contents

- [Disambiguation](#️-disambiguation)
- [Disclaimer](#️-disclaimer)
- [Features](#-features)
- [Prerequisites](#-prerequisites)
- [Available Desktops](#️-available-desktops)
- [Available Images & Keys](#-available-images--keys)
- [Installation](#-installation)
- [System Management](#️-system-management)
- [Build Your Own Distro](#️-build-your-own-distro)
- [Known Issues](#️-known-issues)
- [Roadmap Milestones](#-roadmap-milestones)
- [Contributing](#-contributing)
- [License](#-license)

<table align="center">
  <tr>
    <td align="center">
      <a href="./screenshots/1.png">
        <img src="./screenshots/1.png" width="250" alt="GNOME Desktop with Steam and GNOME Software" />
      </a>
      <br />
      <sub>GNOME Desktop w/Steam and GNOME Software</sub>
    </td>
    <td align="center">
      <a href="./screenshots/2.png">
        <img src="./screenshots/2.png" width="250" alt="System and Flatpak integration" />
      </a>
      <br />
      <sub>System/OS and Flatpak integration</sub>
    </td>
  </tr>
  <tr>
    <td align="center">
      <a href="./screenshots/3.png">
        <img src="./screenshots/3.png" width="250" alt="OSTree integration in terminal" />
      </a>
      <br />
      <sub>OSTree integration</sub>
    </td>
    <td align="center">
      <a href="./screenshots/4.png">
        <img src="./screenshots/4.png" width="250" alt="Coding and AI"/>
      </a>
      <br />
      <sub>Coding and AI</sub>
    </td>
  </tr>
  <tr>
    <td align="center" colspan="2">
      <a href="./screenshots/5.png">
        <img src="./screenshots/5.png" width="250" alt="Additional desktop view"/>
      </a>
    </td>
  </tr>
</table>

## 🛠️ Disambiguation

- [The OG matrixOS](https://matrixos.ca): A Debian-based distribution shipping with Trinity Desktop.
- [MatrixOS](https://github.com/203-Systems/MatrixOS): An Operating System for Software Defined Controllers.

We need more entropy in this world!

## ⚠️ Disclaimer

matrixOS is a hobby project created for homelab setups. It is **not** intended for mission-critical production environments. Everything in this repository is provided "AS IS" and comes with **NO WARRANTY**.

## ✨ Features

- **Graphics**: Latest Mesa and NVIDIA drivers out of the box.
- **Cooling**: Includes `coolercontrold` and `liquidctl`.
- **Filesystem**: `vfat` on `/boot` (default with `systemd-boot`) and `btrfs` on `/` with zstd compression, auto-resizing on first boot. Includes `ntfsplus` driver.
- **Security**: UEFI SecureBoot support with easy-to-install certificates.
- **Apps**: Steam, Flatpak, Snap, AppImage, and Docker available immediately.

## 💻 Prerequisites

**Hardware Requirements:**

- **Architecture**: x86_64/amd64 with `x86-64-v3` support (AVX, AVX2, BMI1/2, FMA, etc.).
- **Storage**: At least 32GB (64GB recommended) on USB/SSD/NVMe.

## 🖥️ Available Desktops

matrixOS ships the following desktop environments as separate OSTree branches:

| Desktop | Branch | Notes |
| --------- | --------------- | ------- |
| **GNOME** | `matrixos/amd64/dev/gnome` | Default and most tested. |
| **Cosmic** | `matrixos/amd64/dev/cosmic` | [System76 COSMIC](https://system76.com/cosmic) desktop. |

Switch between desktops with `sudo vector branch switch` and reboot.

## 📦 Available Images & Keys

Images are available in `raw` (for flashing) and `qcow2` (for VM) formats, compressed with `xz`.
**Trusted Source**: [Cloudflare](https://images.matrixos.org)

### Public Keys

Use these keys to verify the authenticity of images and commits:

- **GPG (OSTree, Images)**: `DC474F4CBD1D3260D9CC6D9275DD33E282BE47CE`
- **SecureBoot Fingerprint**: `sha256 Fingerprint=38:02:D7:FC:A7:6F:08:04:9C:7F:D5:D7:AF:9A:24:6C:9B:C2:28:F3:45:99:7B:DF:79:EE:F3:35:0A:81:87:1B`

## 🔧 Installation

### Option 1: Flash to Drive

Download the image (compressed with `xz`) and its `.sha256` file, then flash it to your target drive using `dd` or similar tools.

```shell
sha256sum -c matrixos_amd64_gnome-DATE.img.xz.sha256
xz -d matrixos_amd64_gnome-DATE.img.xz
dd if=matrixos_amd64_gnome-DATE.img of=/dev/sdX bs=4M status=progress conv=fsync
```

There are two default users:

- **root**: password `matrix`
- **matrix** (UID=1000): password `matrix`
- **LUKS password** (if encrypted): `MatrixOS2026Enc`

> **⚠️ Change these credentials immediately.** The defaults above are publicly documented and must not be left in place. Log in as `root` after first boot and run `vector setupOS` to set new passwords and a LUKS passphrase before connecting to any network.

### Option 2: Install from matrixOS

Once booted into matrixOS (e.g., from a USB stick), you can install it onto another drive using the built-in installer. It partitions your drive, formats it, and copies the running system to the new drive.

> **Warning:** This will wipe the target drive!

```shell
sudo vector flash
```

If you are partitioning manually, **strict adherence** to the following layout is required:

1. **ESP Partition**: Type `ef00` | GUID: `C12A7328-F81F-11D2-BA4B-00A0C93EC93B`
2. **/boot Partition**: Type `ea00` | GUID: `BC13C2FF-59E6-4262-A352-B275FD6F7172`
3. **/ Partition**: Type `8304` | GUID: `4F68BCE3-E8CD-4DB1-96E7-FBCAF984B709`

### Post-Installation Setup

After your first boot, log in as `root` (from a VT or Desktop terminal; `vector setupOS` requires `USER=root` because `usermod` moves the default user's home directory) and run the setup wizard:

```shell
vector setupOS
```

This will:

- Set the LUKS encryption password (if you used encryption).
- Optionally rename the default `matrix` user.
- Set the user and `root` passwords.
- Configure localization (locale, timezone, hostname, and keyboard mapping) and update AccountsService.
- Detect Windows installations and register the matrixOS UEFI boot entry.

To enable Docker: `systemctl enable --now docker`.

### 🔒 SecureBoot

matrixOS supports SecureBoot. You can set it up in two ways:

1. **UEFI BIOS Enrollment**: Enroll the `matrixos-secureboot-cert.pem` directly into your UEFI BIOS as an **Authorized Signature (db)**. This allows the firmware to trust the matrixOS bootloader and kernel directly.
2. **Shim MOK Enrollment**: Use the provided `matrixos-secureboot-mok.der` file to enroll a **Machine Owner Key (MOK)** via the Shim MOK Manager at first boot. The `shim` itself is signed by Microsoft (2011 and 2023), allowing it to run on most hardware, and it then validates subsequent stages using the MOK.

## ⚙️ System Management

matrixOS uses OSTree for atomic updates. Most system commands require `sudo` (except `vector setupOS`, which must be run logged in as `root`).

### Vector Command Reference

A quick reference of all user-facing `vector` commands:

| Command | Description |
| --------- | ------------- |
| `vector upgrade` | Pull and deploy the latest OS update. |
| `vector flash` | Install matrixOS to a block device. |
| `vector setupOS` | First-boot wizard (LUKS, user/root passwords, localization, boot entry; run logged in as `root`). |
| `vector readwrite` | Temporarily make the OS mutable (until next upgrade). |
| `vector jailbreak` | Permanently convert to a standard mutable Gentoo system. |
| `vector branch show` | Show the currently booted deployment. |
| `vector branch deployment` | Show all local deployments. |
| `vector branch pin <idx>` | Pin a deployment to preserve it. |
| `vector branch unpin <idx>` | Unpin a previously pinned deployment. |
| `vector branch remote` | List remote branches available. |
| `vector branch local` | List local branches. |
| `vector branch switch [ref]` | Switch to a different OS branch. |
| `vector kargs add <karg>...` | Add kernel arguments to all boot entries. |
| `vector kargs rm <karg>...` | Remove kernel arguments from all boot entries. |
| `vector cfg get <key>...` | Print config values as `key=value` lines (script-friendly). |

### Upgrades

Update to the latest image:

```shell
sudo vector upgrade
```

Useful flags: `--pretend` (preview without applying), `-y` (skip prompts), `--update-bootloader` (update bootloader binaries), `--force` (upgrade even if up to date).

### Rollbacks

If an update fails, simply boot into the previous entry (`ostree:1`). To manage deployments:

```shell
sudo vector branch show         # show the currently booted deployment.
sudo vector branch deployment    # show all local deployments.
sudo vector branch pin 1         # pin deployment 1.
sudo vector branch unpin 1       # unpin deployment 1.
```

### Branch Switching

List available branches and switch between them (e.g., from `gnome` to `cosmic`):

```shell
sudo vector branch remote   # list remote branches available.
sudo vector branch local    # list local branches.
sudo vector branch switch   # interactively switch to a new branch.
reboot
```

### Mutability & Jailbreaking

- **Temporary Mutability**: `sudo vector readwrite` (resets on upgrade). So that you can run `emerge` as much as you like (important: switch to a `*-full` OSTree branch before doing this).
- **Permanent Jailbreak**: matrixOS is immutable by default. However, if you want full control to modify system files, compile custom kernels, or use Portage directly, you can "jailbreak" the system. This converts your immutable OSTree installation into a standard, mutable Gentoo Linux installation.
  - **Warning:** This is a **one-way process**. Once you jailbreak, you cannot go back to automatic OSTree updates. You are responsible for maintaining the system yourself.
  - List available branches: `sudo vector branch remote`
  - Switch to the `-full` branch: `sudo vector branch switch <branch>-full`
  - Run the jailbreak script: `sudo vector jailbreak`

## 🛠️ Build Your Own Distro

You can build custom versions of matrixOS using the provided `dev/build.sh` script. The build process is: **Seeder -> Releaser -> Imager**. Respectively, the directories are: `build` for Seeder, `release` for Releaser, and `image` for Imager.

### Customization Directories

- **`build/seeders/`**: Contains the build layers (`00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`). Each subdirectory has scripts/configs defining packages and settings for that layer.
- **`release/`**: Configuration for the release process.
  - **`hooks/`**: Scripts running at different release stages.
  - **`services/`**: Systemd services to enable/disable/mask.
  - *Note*: `hooks/` and `services/` follow the `OSNAME/ARCH/SEEDER_NAME.{sh,conf}` pattern (e.g., `matrixos/amd64/gnome.sh`) for branch-specific configs.
- **`image/`**: Configuration for the image creation process.
  - **`hooks/`**: Scripts for partition setup, bootloader install, etc.

### Configuration Rules

The base configuration is centralized in `conf/matrixos.conf`. Vector client-side tooling
also reads from `conf/client.conf` (e.g. the upgrade command).

- **Project Info**: OS name, architecture, git repositories.
- **Paths**: Directories for logs, downloads, and output artifacts.
- **Keys**: Paths to GPG and SecureBoot keys lead here.
- **Component Settings**: Specific configs for Seeder, Releaser, and Imager.

**Important**: If you fork this repository to customize builds, update `GitRepo` in `conf/matrixos.conf` to point to your fork.

### Build Resource Management

The Seeder supports parallel builds with fine-grained resource control via `conf/matrixos.conf`
under the `[Seeder]` section:

| Setting | Default | Description |
| ------- | ------- | ----------- |
| `Parallelism` | `2` | Number of seed builds to run concurrently. |
| `MaxMemoryGiB` | `0` (all) | Maximum total memory (GiB) across all workers. Each worker gets `MaxMemoryGiB / Parallelism`. |
| `MaxCores` | `0` (all) | Maximum CPU cores across all workers. Each worker gets `MaxCores / Parallelism`. |
| `CoresMultiplier` | `1.5` | CPU cores oversubscription multiplier. Values > 1.0 allow overlapping cpuset ranges, useful when build load is asymmetric or when using cgroups with soft CPU limits. |

Resource limits are enforced via cgroups v2 when `Parallelism` > 1 (using a delegated systemd user scope when running rootless, with soft env-var fallback if unavailable).

### Build Workflow

#### Recommended: Docker (`dev/docker/`, Debian Trixie slim)

The recommended way to build matrixOS (especially on build servers, fresh machines, or CI) is the portable, non-privileged **Debian Trixie slim** container under [dev/docker/](dev/docker/README.md). It mounts the repository directly at `/matrixos` (so all settings and paths come straight from `conf/matrixos.conf`), uses `cgroup: private` with zero capabilities for `builder`, and passes `/dev/kvm` through for VM smoke tests before invoking `./dev/build.sh`:

```shell
# Run the full pipeline or any stage directly via dev/docker/build.sh:
./dev/docker/build.sh
./dev/docker/build.sh seeds --only-seeders=00-bedrock,10-server --verbose
./dev/docker/build.sh releases --only-seeders=00-bedrock,10-server
./dev/docker/build.sh image --ref matrixos/amd64/dev/server --local-ostree

# Rebuild the container image after changing dev/docker/Dockerfile:
docker compose -f dev/docker/compose.yml build
```

#### Alternative: Desktop AppImage Builder (`dev/appimage/`)

For a portable click-to-run desktop experience with **zero host edits** (no `/etc/subuid`/`/etc/subgid`, no `dockerd`, no `sudo`, no AppArmor or cgroup changes), see [dev/appimage/README.md](dev/appimage/README.md) and [docs/designs/appimage-builder.md](docs/designs/appimage-builder.md). It bundles a Wails v2 GUI (dark/light theme, config load/save, embedded console, `workspace.img` free-space reporting, selective **Cleanup** across Stage 0 and host targets including per-item `chroots`/`images` pickers and `boot-cache`, and interactive **Chroot & Stage 0 Shell**), an ephemeral Stage 0 Debian Trixie MicroVM, non-destructive RAM-snapshot **Boot & Test** (Graphical Window default with cached sparse decompression for `.img.xz`, `.img.gz`, and `.img.bz2`), and removable-only **Flash USB**.

- **Pre-built AppImage**: https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage ([`.sha256`](https://github.com/lxnay/matrixos/releases/download/appimage-latest/matrixOS-Builder-x86_64.AppImage.sha256))
- **Or build locally**:

```shell
./dev/appimage/build.sh
./out/appimage/matrixOS-Builder-x86_64.AppImage
```

#### Alternative: Native Host Builds (Rootless or Root)

You can also run builds directly on a Linux host (useful for local development, `vector dev enter`, and graphical `vector dev vm -interactive` testing). For rootless native builds, run the idempotent one-time setup script as root:

```shell
sudo ./dev/install.sh
```

Verify prerequisites at any time as a regular user with `./dev/install.sh --check` or `./vector/vector dev check`. `dev/install.sh` requires a reflink-capable filesystem (`btrfs`, `XFS` with `reflink=1`, or `bcachefs`) and checks CPU virtualization / `/dev/kvm` access (warning with nested-virtualization hints for AMD Ryzen / Intel hosts when unavailable). See [docs/designs/rootless-build.md](docs/designs/rootless-build.md) for architecture details.

- **Rootless seeding**: `./dev/build.sh seeds` (or `./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose`)
- **Rootless releases**: `./dev/build.sh releases` (or `./dev/build.sh releases --only-seeders=00-bedrock,10-server --verbose`)
- **Single rootless release**: `./dev/build.sh release --ref <branch> --chroot-dir <src> --image-dir <dst>`
- **Rootless images**: `./dev/build.sh images --local-ostree`
- **Single rootless image**: `./dev/build.sh image --ref <branch> --local-ostree`
- **Full rootless pipeline**: `./dev/build.sh` (or `./dev/build.sh all`)
- **Resume**: `./dev/build.sh --resume` (or `./dev/build.sh seeds --resume`)
- **Force specific steps**: `--force-release`, `--force-images`, `--only-images`
- **Legacy root mode**: Running `sudo ./dev/build.sh ...` remains supported on the same unified code path (`dev/build.sh` skips `dev/install.sh --check` when `id -u` is `0`).

### Vector Build Commands

The `vector` CLI also provides direct access to individual build stages:

| Command | Description |
| --------- | ------------- |
| `vector build all` | Run the full pipeline (`seeds` → `releases` → `images` → `janitor`). |
| `vector build seeds` | Run the seeding stage. |
| `vector build release` | Run a single release. |
| `vector build releases` | Run all releases. |
| `vector build image` | Build a single image. |
| `vector build images` | Build all images. |
| `vector dev enter <name>` | Enter a build chroot. |
| `vector dev janitor` | Clean up build artifacts. |
| `vector dev check` | Verify host has required tools/data. |
| `vector dev vm` | Test a generated image with QEMU (`--snapshot` discards writes in a RAM `tmpfs` overlay to preserve the image hash; enabled automatically by `smoke.sh`; auto-unlocks LUKS in non-interactive mode when `Imager.Encryption=true` or `-luks_key` is set). |
| `vector cfg get <key>...` | Print config values as `key=value` lines (script-friendly). |

For a full list of flags on any command, run `vector <command> --help`.

**Resource Requirements**: x86-64-v3 CPU, 32GB+ RAM, ~70GB Disk.

## ⚠️ Known Issues

### GNOME fractional scaling

If GNOME only offers 100% or 200% scaling, enable fractional scaling:

```shell
gsettings set org.gnome.mutter experimental-features "['scale-monitor-framebuffer']"
```

### NVIDIA drivers and nouveau fight

If nouveau loads despite NVIDIA drivers being present:

```shell
sudo vector kargs add modprobe.blacklist=nouveau
sudo vector kargs add rd.driver.blacklist=nouveau
```

## 🚀 Roadmap Milestones

The current focus is on **User Friendliness (Milestone 3)** and **New Technologies (Milestone 4)**.

### Milestone 4 (Future)

- [x] Rewrite core tooling in Go (`vector`) — completed (user-facing and build/dev commands migrated).
- [x] Implement proper CI/CD pipelines and testing.
- [ ] Migrate to `bootc` or wrapper on top of `ostree` + UKI support, moving away from direct `ostree` usage.

## 🙏 Contributing

Contributions are welcome!

- **Code**: helping with the migration to `bootc` or improving CLI tools.
- **Resources**: Mirrors for images/OSTree repo and compute power for builds.
- **Donations**: Please donate to [Gentoo Linux](https://gentoo.org/donate).

## 📄 License

First-party code is released under the **BSD 2-Clause "Simplified" License**. See [LICENSE](LICENSE) for the full text.
Third-party applications retain their respective licenses.
