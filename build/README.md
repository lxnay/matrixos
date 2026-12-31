# matrixOS Build System

This directory contains the core build system for matrixOS, specifically the "seeders". Seeders are the architectural layers of the operating system, built sequentially to form the final distribution images.

## The Orchestrator: `vector build seeds`

The heart of the build system is the `vector build seeds` command (located at `vector/commands/seeds.go`). This command is responsible for orchestrating the entire build process. It is not just a simple runner; it handles:

* **Dependency Management:** It detects available seeders in `build/seeders/` and executes them in the correct order (lexicographically, e.g., `00-bedrock` -> `10-server`).
* **Environment Setup:** It prepares the build environment, ensuring necessary directories exist and permissions are correct.
* **Locking:** It uses file-based locking to ensure that multiple build processes do not interfere with each other when working on the same seeder.
* **Resumability:** It supports resuming builds from the last successful "phase" inside the chroot, saving massive amounts of time during development.
* **Artifact Management:** It handles the mounting and unmounting of filesystems, including binding the host's package caches (`distfiles`, `binpkgs`) into the build environments.

### Usage

Seeders run **rootless** (no `sudo` required) after running the one-time host setup script `sudo ./dev/install.sh`. Verify prerequisites with `./dev/install.sh --check`. See [docs/designs/rootless-build.md](../docs/designs/rootless-build.md) for how multi-UID user namespaces, synthetic `/dev`, pristine `/sys`, reflinks, and rootless cgroups v2 work. For zero-setup alternatives, see the containerized Docker workflow ([dev/docker/README.md](../dev/docker/README.md)) and the Desktop AppImage builder ([dev/appimage/README.md](../dev/appimage/README.md)).

While typically invoked via `./dev/build.sh seeds`, `vector build seeds` can be run manually for debugging or specific build tasks:

```bash
# Build all seeders (rootless)
./vector/vector build seeds --verbose

# Build only the bedrock and server layers, resuming if it failed previously
./vector/vector build seeds --only-seeders=00-bedrock,10-server --resume --verbose

# Force a fresh rebuild of a seeder from scratch (wipes existing chroot dir)
./vector/vector build seeds --only-seeders=22-kde --force --verbose

# Skip the bedrock layer
./vector/vector build seeds --skip-seeders=00-bedrock

# Enter a seeded chroot interactively (rootless)
./vector/vector dev enter 00-bedrock

# Clean up old seed chroots and artifacts (rootless)
./vector/vector dev janitor
```

## Seeder Architecture

The build process is defined by "seeders" located in `build/seeders/`. Each seeder represents a layer of the OS and contains the following standard components:

1. **`params.sh`**: Defines environment variables specific to the seeder, such as the target chroot directory name.
2. **`prepper.sh`**: A script executed on the **host** system. It prepares the chroot directory. For the base layer (`00-bedrock`), this involves downloading and unpacking the Gentoo Stage3 tarball. For subsequent layers, it usually involves cloning the previous layer's chroot using `cp --reflink=auto`.
3. **`chroot.sh`**: The main build script executed **inside** the chroot. It installs packages, configures system services, and performs customizations.
4. **`poster.sh`**: A post-build script executed **inside** each chroot after all parallel builds complete. It runs sequentially and is typically used for cleanup tasks (e.g. `eclean-dist`/`eclean-pkg`) that need exclusive access to shared bind mounts.
5. **`packages.conf`** (Optional): A configuration file listing the packages to be installed for that specific layer.

## The Build Library

To avoid code duplication and ensure consistency, the build logic is heavily abstracted into libraries located in `build/seeders/lib/`:

* **`preppers_lib.sh`**: Provides functions for the `prepper.sh` scripts, including GPG verification of Stage3 tarballs and safe directory handling.
* **`chroots_lib.sh`**: The most extensive library, used by `chroot.sh`. It manages:
  * **Portage Configuration:** Setting up `make.conf`, repos, and overlays.
  * **Build Phases:** Tracking which steps (bootstrap, kernel, system) have completed.
  * **Package Installation:** Wrappers around `emerge` to handle binary packages and retries.
  * **Desktop Configuration:** Compiling system dconf databases (`chroots_lib.update_dconf`).

## Efficiency and Speed

The build system is designed for rapid iteration:

* **Reflinks (Copy-on-Write):** We use `cp --reflink=auto` extensively. When building `10-server` on top of `00-bedrock`, we don't copy the data; we create a lightweight reference. This makes spinning up new build layers instantaneous and saves disk space.
* **Binary Packages:** The system is configured to build and use Gentoo binary packages (`binpkgs`). If a package hasn't changed, it's installed from the cache rather than recompiled.
* **Phase Tracking:** The `chroots_lib.sh` maintains state files inside the chroot. If a build fails at the "build_kernel" phase, running with `--resume` skips the already completed "bootstrap" and "sync" phases.

## Directory Structure

* `init/`: Contains `init.sh`, the initialization script for the matrixOS toolkit.
* `seeders/`: Contains the layer definitions (e.g., `00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`, `22-kde`).
* `seeders/common/`: Shared scripts and Portage configuration used across all seeders.
* `seeders/lib/`: Shell libraries for preppers and chroot operations.

## Seeder Layers

* **00-bedrock**: The foundation. Starts from a Gentoo Stage3. Builds the kernel, bootloaders (`systemd-boot` by default, plus GRUB), and essential filesystem tools.
* **10-server**: Adds virtualization support (libvirt), hardware drivers (NVIDIA), and system services.
* **20-gnome**: The desktop layer. Installs GNOME Shell, GUI applications, and desktop-specific configurations.
* **21-cosmic**: The COSMIC Desktop layer. Installs System76 COSMIC Desktop.
* **22-kde**: The KDE Plasma Desktop layer. Installs KDE Plasma and desktop-specific configurations.

For customizing an already-built OSTree branch without running seeders (hostname, kernel args, `usr/`/`opt/` overlays via `systemd-sysext`, `/etc` files, and bundled or first-boot Flatpaks), see [docs/custom-images.md](../docs/custom-images.md). For releasing multiple OSTree branches from one seed via additive overlays (`release/variants/<name>/`), see [docs/release-variants.md](../docs/release-variants.md).
