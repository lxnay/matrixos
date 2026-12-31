# Releaser Multi-Variant Overlays (1 Seed → N OSTree Branches)

Release multiple boot-level OS personas from a **single seeded chroot** without duplicating seeders or recompiling Gentoo packages. Each variant creates its own OSTree branch (and `-full` twin), reflink-cloned into an isolated `*.ostree_rootfs` staging directory and deduplicated automatically by OSTree's SHA256 object store.

## 1. Directory Layout

Create a subdirectory under `Releaser.VariantsDir` (default `release/variants/<variant-name>/`):

```text
release/variants/gnome-htpc/
├── variant.conf    # required: [Variant] BaseSeeder=20-gnome, optional Hostname=
├── rootfs/         # optional: additive file overlay merged onto staged rootfs before services/hooks
├── services.conf   # optional: additive systemd actions run AFTER base services.conf
└── hook.sh         # optional: executable release hook run AFTER base release hook
```

Example `variant.conf`:

```ini
[Variant]
BaseSeeder = 20-gnome
Hostname = matrixos-htpc
```

Example `services.conf` (supports `unmask`, `enable`, `disable`, `mask`, `preset-enable`, `preset-disable`, `preset-mask`, `set-default`):

```text
disable cups.service
enable htpc.service
set-default graphical.target
```

> `unmask` runs before `enable`, so a variant can cleanly unmask and enable a service masked by its base flavor.

## 2. How Release & Imager Handle Variants

- **Release order**: `CleanRootfs` → `ApplyVariantOverlay` (`rootfs/`) → `SetupServices` (base `services.conf`, then variant `services.conf`) → `SetupHostname` (variant `Hostname` or default) → `ReleaseHook` (base hook, then variant `hook.sh`).
- **Hook environment**: both hooks receive `REF`, `CHROOT_DIR`, `MATRIXOS_DEV_DIR`, `DEFAULT_PRIVATE_GIT_REPO_PATH`, `RELEASER_DEFAULT_USERNAME`, `RELEASER_OSNAME`, plus `BASE_REF` and `VARIANT_NAME` on variant releases.
- **Zero-boilerplate Imager fallback**: if `image/boot/<variant-ref>/`, `image/hooks/<variant-ref>.sh`, or `image/tests/<variant-ref>/` do not exist, Imager automatically falls back to the base flavor ref (explicit per-variant files always take precedence).
- **Cleanup**: staging directories use `<chroot>--<variant>.ostree_rootfs`, so AppImage release cleaners (`dev/appimage/gui/clean.go`, `dev/appimage/stage0/stage0-init.sh`) remove them automatically.
- **Validation**: variant names must match `^[a-z0-9][a-z0-9_-]{0,62}$`, must not end with `-<Ostree.FullBranchSuffix>` (default `-full`), must not collide with any base seeder shortname, must not be symlinks, and must reference an existing `BaseSeeder`.

## 3. CLI Usage

```bash
# Release all base seeders and all variants whose BaseSeeder is selected
./vector/vector build releases

# Release only specific variant(s) without re-releasing base seeders
./vector/vector build releases --only-variants=gnome-htpc

# Release a base seeder while skipping a variant
./vector/vector build releases --only-seeders=20-gnome --skip-variants=gnome-htpc

# Low-level single release with explicit variant overlay
./vector/vector build release \
  --ref matrixos/amd64/dev/gnome-htpc \
  --chroot-dir out/seeder/chroots/gnome-20261231 \
  --image-dir out/seeder/chroots/gnome-20261231--gnome-htpc.ostree_rootfs \
  --variant gnome-htpc
```

## 4. Which Customization Tier Should I Use?

| Need | Use |
| --- | --- |
| Personal/user image tweaks without running seeders (`usr/`/`opt/` sysext, `etc/`, `kargs`, `hostname`, Flatpaks) | [Imager `--custom-dir`](custom-images.md) |
| Multiple first-party OSTree branches from 1 existing seed (different `/etc`, units, configs, hooks, hostnames) | **Releaser Variants (this guide)** |
| Extra Gentoo packages / USE flags / kernel configs | `[Seeder.ExtraPackages]` or a derived seeder (`30-<name>`) |
