# Customizing matrixOS Images (`--custom-dir`)

Create custom, bootable matrixOS images in minutes **without Gentoo seeding or compiling packages**. Drop your customizations into a single directory, pass `--custom-dir` to `vector build image` / `vector build images` / `vector flash` (or set `Imager.CustomDir` in `conf/matrixos.conf.d/*.conf`), and pull any prebuilt OSTree branch.

Every piece applied by `--custom-dir` is designed to **survive `vector upgrade` and `vector branch`**.

## 1. Quick Start

Create a profile directory with only the pieces you need:

```text
my-profile/
├── profile.conf    # optional: hostname, kernel args, Flatpak delivery mode
├── usr/            # optional: overlaid onto /usr via systemd-sysext
│   └── local/bin/mytool
├── opt/            # optional: overlaid onto /opt via systemd-sysext
│   └── myapp/
├── etc/            # optional: merged into deployed /etc (OSTree 3-way merge)
│   └── sysctl.d/99-custom.conf
└── flatpaks.txt    # optional: one Flathub/remote app ID per line
```

Example `profile.conf`:

```ini
[Profile]
Hostname = my-workstation
Kargs = amd_pstate=active
# bundle (default, offline/airgapped) or firstboot (smaller image, online)
FlatpakMode = bundle
# Optional custom remote (defaults to Flathub):
# FlatpakRemoteName = flathub
# FlatpakRemoteURL = https://dl.flathub.org/repo/flathub.flatpakrepo
```

Example `flatpaks.txt`:

```text
# Productivity
org.mozilla.firefox
com.obsproject.Studio   # inline comments supported
```

Build a rootless disk image from a prebuilt branch (or add `--local-ostree` to use your local repo):

```bash
./vector/vector build image --ref matrixos/amd64/dev/gnome --custom-dir ./my-profile
```

Or flash directly to a device (as root):

```bash
sudo ./vector/vector flash --ref matrixos/amd64/dev/gnome --ostree-repo /ostree/repo --custom-dir ./my-profile --install-device /dev/sdX
```

Or configure it persistently in `conf/matrixos.conf.d/99-custom.conf`:

```ini
[Imager]
CustomDir=/path/to/my-profile
```

## 2. How It Survives `vector upgrade` and `vector branch`

| Profile Item | Where It Lands | Why It Survives Upgrades |
| --- | --- | --- |
| `usr/`, `opt/` | `/var/lib/extensions/matrixos-custom.raw` (zstd squashfs, `systemd-sysext`) | Lives in persistent OSTree `/var` with `ID=matrixos` + `VERSION_ID=_any`, re-merged on every boot. |
| `etc/` | Deployed `/etc` (read-write) | Preserved by OSTree's native 3-way `/etc` merge (no read-only `systemd-confext` lockouts). |
| `Hostname` | `/etc/hostname` (takes precedence over `etc/hostname`) | Preserved by OSTree's 3-way `/etc` merge. |
| `Kargs` | Bootloader entry `options` line | OSTree copies existing kernel arguments across deployments. |
| `flatpaks.txt` (`bundle`) | Persistent `/var/lib/flatpak` (pre-installed at image build time) | Lives in persistent `/var`; works offline on first boot. |
| `flatpaks.txt` (`firstboot`) | `/var/lib/matrixos/custom/flatpaks.txt` + `matrixos-custom-flatpaks.service` | Installs once on first boot when online; re-runs only if the list changes (SHA256 stamp). |

## 3. Right Tool for the Job (Gotchas)

| Need | Use |
| --- | --- |
| Static/self-contained binaries, scripts, AppImages, themes, fonts, `.desktop` files, systemd units, `/etc` configs, Flatpaks, custom `kargs` & `hostname` | **`--custom-dir` (this guide)** — fast, no seeding. |
| Quick extra Gentoo packages on an existing flavor (no new branch) | `[Seeder.ExtraPackages]` in `conf/matrixos.conf.d/*.conf`. |
| Custom OS variant with dynamically linked Gentoo packages tracking rolling `glibc`/soname ABIs | **Derived Seeder** (e.g. `30-myflavor` with `SEEDER_DEPENDS="20-gnome"`) — see `build/README.md`. |
| Per-user dev tools or distro-specific binaries | Flatpak or Distrobox. |

### Important Gotchas

- **Do NOT put `usr/lib/os-release` in `usr/`**: it overrides host OS identity and breaks `systemd-sysext` matching. Imager rejects it fail-fast.
- **No dynamically linked Gentoo libs in `usr/`**: files inside `matrixos-custom.raw` are not rebuilt when the base OSTree branch bumps `glibc`, OpenSSL, or Qt sonames. Use static binaries, AppImages, Flatpaks, or a derived Seeder instead.
- **Why `etc/` does not use `systemd-confext`**: upstream `systemd-confext` mounts `/etc` read-only by default, breaking `passwd`, `NetworkManager`, `vector`, and OSTree's 3-way `/etc` merge. Merging directly into `/etc` keeps it writable and upgrade-safe.
- **Host tool requirements**:
  - `usr/` or `opt/` requires `squashfs-tools` (`mksquashfs`) and `systemctl` on the build host.
  - `flatpaks.txt` with `FlatpakMode = bundle` (default) requires `flatpak` on the build host (both `dev/docker/Dockerfile` and the AppImage Stage 0 include both).
  - `flatpaks.txt` with `FlatpakMode = firstboot` requires only `systemctl` on the build host and network access on the target's first boot.
- **Updating or removing on a running system**: replace `/var/lib/extensions/matrixos-custom.raw` and run `sudo systemctl reload systemd-sysext`, or remove the `.raw` file and reboot (or `sudo systemd-sysext unmerge`).
- **Note on Flatpak `.flatpakrepo` URLs**: URLs ending in `.flatpakrepo` automatically pass `--from` to `flatpak remote-add`; bare repository URLs do not.

