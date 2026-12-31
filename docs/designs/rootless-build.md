# Rootless Build Pipeline Architecture

- **Status:** Implemented & Verified
- **Branch:** `main`
- **Scope:** Rootless seeding (`seeds`, `enter`, `janitor`), releases (`release`, `releases`), and disk-image creation (`image`, `images`), plus full `all` pipeline orchestration
- **Companion docs:** [appimage-builder.md](appimage-builder.md), [dev/docker/README.md](../../dev/docker/README.md)

---

## 1. Overview & Unified Single-Path Pipeline

Unprivileged users on modern Linux hosts can run the entire matrixOS build pipeline — **Seeder → Releaser → Imager** — without host root privileges or `sudo`:

- `./dev/build.sh {all,seeds,release,releases,image,images} [args...]`
- `./vector/vector build {all,seeds,release,releases,image,images} [args...]`
- `./vector/vector dev enter [--list | [--skiplock] <target>]`
- `./vector/vector dev janitor` (including `SeedsCleaner` removal of subuid-owned seed chroots)

Rootless (`euid != 0`) and legacy `root` (`euid == 0`) invocations share a **single unified code path** across `seeds`, `release`, `releases`, `image`, `images`, and `all`:

- `AllCommand` (`vector/commands/all.go`) runs `seeds` in-process and unconditionally dispatches `releases` and `images` via guarded subprocesses (`runGuardedSubprocess`) for both root and rootless runs, forwarding `--built-releases-file` and keeping `SignalGuard` cleanups ordered.
- `MATRIXOS_ROOTLESS` / `_is_rootless()` / `IsRootless()` have been removed. `build/init/init.sh` unconditionally uses pristine `tmpfs` `/sys`, synthetic `tmpfs` `/dev`, `newinstance` `devpts`, and tolerant `cgroup2` mounts for both root and non-root runs.
- **Exception (`ModeFlashToDevice`):** Direct block-device flashing (`--install-device`, `--{efi,boot,root}-device-path`, and `vector flash`) still requires host root privileges to access and mount physical block devices.

---

## 2. Multi-UID User Namespace Architecture (Option A1)

When `os.Geteuid() != 0`, `vector/lib/runner` wraps privileged operations in a multi-UID user namespace via `util-linux` `unshare`:

```text
unshare --user --map-auto --map-root-user --setgroups=allow ...
```

- Container `UID 0` / `GID 0` maps to host `euid` / `egid` (e.g., `1000:100`).
- Container `UID 1..65535` / `GID 1..65535` maps to the caller's `/etc/subuid` and `/etc/subgid` range (≥ 65536 IDs, e.g., `100000..165534`) via setuid or file-capability `newuidmap`/`newgidmap`.
- **Order matters:** `--map-root-user` implies `--setgroups=deny` in `util-linux`, so `--setgroups=allow` is always passed *after* `--map-root-user` to keep `setgroups(2)` usable for Portage `userpriv`/`usersandbox` and multi-group accounts.
- Host-side writes performed directly by `vector` (`resolv.conf`, `/matrixos` clone, done flags, `private/` signing keys with `0600`) are owned by host `euid`, appearing as `root:root` inside the namespace.
- **Why Option A1:** Single-UID mapping (`--map-root-user` alone) breaks non-zero `chown`, `setgroups`, and Portage `userpriv`, flattening ownership to `0:0`. External container runtimes (`bwrap`/`podman`) either lack multi-UID mapping or add heavy runtime dependencies that conflict with directory-based reflink cloning and dynamic worker boosting.

### `NeedsUserNS()` vs `InUserNS()`

Once re-exec'd into a user namespace, `os.Geteuid()` reports `0`. `vector/lib/runner` distinguishes the two states explicitly:

| Helper | Definition | Meaning |
| --- | --- | --- |
| `NeedsUserNS()` | `getEuid() != 0` | Caller is unprivileged on the host and must enter a multi-UID userns. |
| `InUserNS()` | `os.Getenv("MATRIXOS_IN_USERNS") == "1"` | Process was re-exec'd into a rootless multi-UID userns. |

- **No nested `--user --map-auto`:** Inside a userns (`euid == 0`), `runner.chrootArgs`, `runner.UserNSRun`, and `cleaners.SeedsCleaner` check `NeedsUserNS()`, so nested operations (e.g., `worker.RunInitChroot` for `PostCleanShrink`) never call `newuidmap` again.
- **Block privileged host ops inside userns:** `commands.requireRootFn` rejects `InUserNS() == true`, and `cgroups.WorkerPool` returns `ErrCgroupUnavailable` when invoked inside a userns without a delegated host cgroup root.
- **Anti-loop guard:** Both `runner.ReexecInUserNS()` and `commands.ensureInUserNS()` reject `MATRIXOS_IN_USERNS=1` when `euid != 0`.
- **Environment slice safety:** `runner.withEnvVar` clones the input slice before setting `MATRIXOS_IN_USERNS=1`, avoiding aliasing bugs across parallel workers.

### Host-Side Execution Boundary

Host-side code (`vector` QA/validation, releaser service/hook code, `release/hooks/`, `image/`) **never executes binaries stored inside a target chroot/rootfs**, avoiding ABI/glibc/architecture mismatches. Only Gentoo Portage (`build/seeders` `chroot.sh`/`poster.sh`, including in-chroot seeder phases like `dconf update`, and `releaser` `PostCleanShrink` `emerge --depclean`) and interactive `vector dev enter` execute inside a chroot.

---

## 3. Stage 1 — Rootless Seeding (`seeds`, `enter`, `janitor`)

### Stage3 Unpack, Capabilities & Reflinks

- `build/seeders/00-bedrock/prepper.sh` unpacks stage3 tarballs with:
  ```bash
  tar -xpf "${stage3_file}" \
      --xattrs-include='*.*' \
      --numeric-owner \
      --exclude='./dev/?*' \
      --exclude='dev/?*' \
      -C "${unpack_dir}"
  ```
  - `-p` preserves `setuid`/`setgid`/sticky bits.
  - `--xattrs-include='*.*'` preserves `security.capability` (stored by Linux as v3 namespaced xattrs tied to the userns root UID).
  - `--numeric-owner` prevents host `/etc/passwd`/`/etc/group` from scrambling IDs.
  - `--exclude='./dev/?*' --exclude='dev/?*'` keeps the empty `/dev` directory while skipping device nodes that fail `mknod` with `EPERM` inside user namespaces.
- `Seeder.ExecutePrepper` runs via `runner.UserNSRun` so `tar -xpf`, `cp -a --preserve=links --reflink=auto`, `rm -rf`, and `_move_chroot_dir_away` all execute inside the mapped userns, preserving copy-on-write reflinks and hardlinks (`preppers_lib.check_hardlink_preservation`) across `00-bedrock` → `10-server` / `20-gnome` / `21-cosmic` / `22-kde`.

### Unified `build/init/init.sh` Mounts

`build/init/init.sh` runs as PID 1 inside `unshare` namespaces with `--mount-proc=<chroot>/proc` and host networking (no `--net` / `slirp4netns` overhead), setting up the same isolated mounts for both root and rootless runs:

| Mount | Setup |
| --- | --- |
| `/sys` | Pristine `tmpfs` (`rw,nosuid,nodev,noexec,mode=0755`) + `--make-private` |
| `/sys/fs/cgroup` | `mount -t cgroup2 none` (warns and continues on failure; works under `--user --cgroup` via `FS_USERNS_MOUNT`) |
| `/dev` | Synthetic `tmpfs` (`rw,nosuid,mode=0755`) + bind-mounted `/dev/{null,zero,full,random,urandom,tty}` + symlinks (`/dev/fd`, `/dev/stdin`, `/dev/stdout`, `/dev/stderr`, `/dev/ptmx -> pts/ptmx`) |
| `/dev/pts` | `devpts` (`newinstance,gid=5,mode=600,ptmxmode=0666`) |
| `/dev/shm` | `tmpfs` (`rw,nosuid,nodev,mode=1777`) |
| `/run/lock` | `tmpfs` (`size=5M`) |

Host caches (`SEEDER_DISTFILES_DIR`, `SEEDER_BINPKGS_DIR`, `SEEDER_PRIVATE_GIT_REPO_PATH`) are bind-mounted with `--make-private`. Env var contract includes `RUNNER_TYPE` (`seeder`/`releaser`) and `DEFAULT_PRIVATE_GIT_REPO_PATH`.

### Rootless Cgroups v2 (`vector/lib/cgroups.WorkerPool`)

When `os.Geteuid() != 0` and no explicit `CgroupRoot` override is set:

1. Checks `/sys/fs/cgroup/cgroup.controllers` and reads the caller's unified cgroup path from `/proc/self/cgroup`.
2. **Direct delegated fast-path (containers without systemd):** `tryDirectDelegatedParentCgroup` checks whether the caller's parent directory (e.g., `/sys/fs/cgroup/builder.slice` created by `dev/docker/entrypoint.sh` with the caller in `builder.slice/session.scope`) is strictly inside `/sys/fs/cgroup`, has a writable `cgroup.procs`, and exposes `memory` in `cgroup.controllers`. If so, it creates `vector-seeds-<pid>-<seq>` directly underneath with zero `systemd-run` dependency.
3. **Systemd user scope fallback (native hosts):** Launches a transient delegated user scope (`systemd-run --user --scope --quiet --unit=vector-seeds-<pid>-<seq> -p Delegate=yes -- /bin/sh -c '...'`), immediately moves the scope-holder shell into `<scope>/init/cgroup.procs` so the scope root has no internal processes, holds it open via stdin pipe (draining stdout/stderr continuously in dedicated goroutines), and tears it down cleanly on `Close()` with bounded timeout + `SIGKILL` fallback.
4. Validates that the scope path is strictly inside `/sys/fs/cgroup` and that the **common ancestor** between caller and scope has a writable `cgroup.procs` (required by `clone3(CLONE_INTO_CGROUP)`).
5. Enables `memory` plus `cpuset` (preferred) or `cpu` (`cpu.max` fallback).
6. On failure (`cgroups.ErrCgroupUnavailable`), `vector/commands/seeds.go` logs a warning and falls back to soft per-worker limits exported via `SEEDER_MAX_PROCS` and `SEEDER_MAX_MEM_GIB` (consumed by `build/seeders/lib/chroots_lib.sh` when cgroup limits are absent or to cap unconstrained host cgroup values when smaller).

### Key Recent Seeder Details

- **Gentoo GPG keyring import (`vector/lib/seeder/worker.go`):** `ImportGentooGpgKeys` fetches the pinned Gentoo release key (`13EBBDBEDE7A12775DFDB1BABB572E0E2D182910`) via `--keyserver=hkps://keys.gentoo.org --recv-keys`, falling back to WKD (`--auto-key-locate=clear,nodefault,wkd --locate-key releng@gentoo.org`) and cached keys.
- **In-chroot dconf compilation (`build/seeders/lib/chroots_lib.sh`):** Shared `chroots_lib.update_dconf()` runs `(umask 0022 && dconf update)` inside `20-gnome/chroot.sh` (`gnome.update_dconf`) and `21-cosmic/chroot.sh` (`cosmic.update_dconf`) to compile `/etc/dconf/db/*` with world-readable permissions so OSTree commits ship them under `/usr/etc/dconf/db/*`.
- **Canonical chroot discovery:** `vector dev enter --list` (`vector/commands/enter.go`) is the single source of truth for discovering seed chroots and flavors (also reused by Stage 0 in `dev/appimage/`).
- **Cleanup safety:** `SeedsCleaner` guards destructive removals with `filesystems.CheckDirIsRoot(path)` and `filesystems.CheckActiveMounts(path)` before invoking `runner.UserNSRun` on `rm -rf -- <path>`.

---

## 4. Stage 2 — Rootless Releases (`release`, `releases`)

### Single Self-Reexec Entry

Unlike seeding, the releaser runs many Go stdlib and external operations directly against subuid-owned files in `chrootDir` and `.ostree_rootfs` (`os.RemoveAll`, `cp -a --reflink=auto --preserve=links`, `CheckHardlinkPreservation`, `CleanRootfs`, `PrepareFilesystemHierarchy`, `ValidateFilesystemHierarchy`, `PostCleanShrink`, `NormalizeTimestamps`/`utimensat`, release hooks, and `ostree commit --consume`).

`ReleaseCommand.Run()` and `ReleasesCommand.Run()` therefore re-exec the current `vector` binary **once** via `syscall.Exec` (`commands.ensureInUserNS`):

```text
unshare --user --map-auto --map-root-user --setgroups=allow -- <os.Executable()> <os.Args[1:]...>
```

This runs **after** flag parsing, config loading, and `VerifyRootlessSetup`, and **before** `SignalGuard.Arm()`, lock acquisition, `imageDir` creation, or GPG daemon startup. `os.Executable()` is resolved *before* `unshare` because `/proc/self/exe` would otherwise point to `unshare` after `execve`.

### OSTree Archive Mode & Metadata Fidelity

`ostree.InitRepo()` uses `--mode=archive`. Objects (`.filez`) store numeric UIDs/GIDs, permission bits (`setuid`/`setgid`/sticky), and xattrs inside regular host-user-owned files. Inside the A1 userns:

- `ostree commit` observes real container UIDs/GIDs (`0:0`, `250:250`, service accounts).
- Linux strips the userns `rootid` when reading v3 `security.capability` xattrs, so OSTree records standard v2 file capabilities inside the archive.
- `ostree commit --consume` cleans up `.ostree_rootfs` natively without host root.

### Services, Hooks, QA & GPG Signing

- **`SetupServices` (`vector/lib/releaser/services.go`):** Runs **host-side** `systemctl --root=<imageDir>` with `SYSTEMCTL_SKIP_SYSV=1` (no chroot, no `build/init/init.sh`).
- **`PostCleanShrink` (`vector/lib/releaser/rootfs.go`):** Runs `emerge --depclean` inside the chroot via `worker.RunInitChroot` (no nested `--user`).
- **`ReleaseHook` (`release/hooks/matrixos/amd64/*.sh`):** Runs directly inside the userns using **host tools** only — `modinfo`, direct x86 bzImage header parsing (`_vmlinuz_kernel_ver`), direct `/var/db/pkg/*/*/SIZE` reads, and host `glib-compile-schemas` (`gnome.sh`). The legacy `release_common.chroot` helper has been removed.
- **`PreCleanQAChecks` (`vector/lib/releaser/qa.go` → `vector/lib/validation/qa.go`):** Uses host `modinfo -F sig_key` and `statInRoot` / `filesystems.ResolvePathInRoot`. The legacy `filesystems.ChrootOutput` helper has been removed.
- **`VerifyReleaserEnvironmentSetup` (`vector/lib/validation/qa.go`):** Requires host `glib-compile-schemas`, `modinfo`, and `systemctl`; checks `VerifyRootlessSetup()` only when `getEuid() != 0` (avoiding a false failure inside the userns where `user.Current()` reports `root`).
- **GPG signing:** `Ostree.DevGpgHomeDir` (`out/ostree-gpg-private/`) is owned by mapped root (the invoking host user). Shared GPG keyring mutations are serialized under `ostree.gpgMu`, and concurrent OSTree repo mutations are serialized per canonical repo path via `ostree.LockRepo`.

---

## 5. Stage 3 — Rootless Imager (`image`, `images`)

In `ModeCreateImageFile` (the default `.img` build path), `ImageCommand.Run()` and `ImagesCommand.Run()` re-exec into the A1 multi-UID userns via `ensureInUserNS`, eliminating `losetup`, `mount(2)`, `partprobe`, `udevadm`, and `dm-crypt` while preserving identical GPT layout, partition GUIDs, auto-grow bit (bit 59), UUIDs, labels, and kernel cmdline arguments.

### 1. Partition Table & Pre-Generated UUIDs

1. `CreateImage` allocates the sparse `.img` file.
2. `partitionImageFile` generates RFC 4122 UUIDv4s (`efiPartUUID`, `bootPartUUID`, `rootPartUUID`, `rootFsUUID`, optional `luksUUID`) and FAT32 volume IDs (`efiVolID`/`efiFsUUID`, `bootVolID`/`bootFsUUID`).
3. `sgdisk` partitions `imagePath` directly with explicit `-u` PARTUUIDs, partition type GUIDs, and `-A 3:set:59` (auto-grow).
4. `sfdisk -J <imagePath>` returns exact sector size and partition byte offsets/sizes, validated for positivity and non-overlapping ascending order.

### 2. Plain-Directory Staging & Pure-Go Bootloader Installation

`stageRoot` (`out/mounts/rootfs-*`), `stageRoot/efi`, and `stageRoot/boot` are plain directories inside the A1 userns:

- `ostree.Deploy(stageRoot, bootArgs)` deploys bare-mode OSTree directly into `stageRoot`, preserving modes, hardlinks, and v2 `security.capability` xattrs.
- `prepareBootloaderConfig` (`vector/lib/imager/bootloader.go`), `GenerateKernelBootArgs`, and `GrubBootloader.BootArgs` read pre-generated UUIDs/PARTUUIDs from `imageLayout` instead of querying `/dev/disk/by-*`.
- Both `systemd-boot` and `GRUB` install their EFI and support files directly in pure Go (unified implementation for both `ModeCreateImageFile` and `ModeFlashToDevice`):
  - **systemd-boot:** Creates `EFI/systemd`, `<RelativeEfiBootPath>`, `EFI/Linux`, `loader/entries`, and `<boot>/EFI/Linux`; copies `systemd-bootx64.efi.signed` (fallback `systemd-bootx64.efi`); copies IA32 binaries if present; writes a 32-byte `crypto/rand` `loader/random-seed` (`0600`).
  - **GRUB:** Copies `grub-x86_64.efi.signed` (fallback `grub-x86_64.efi`) to `GRUBX64.EFI`, regular files from `<rootfs>/usr/share/shim`, and `unicode.pf2` / `x86_64-efi` modules (skipping `*.module` files) when present.
- Legacy `bootctl`/`grub-install` chroot paths, `imager/rootfs.go`, `IMAGER_{EFI,BOOT}_{MOUNT,ROOT}`, and `filesystems/loop.go` have been removed.

### 3. Userspace Partition Packing & Sparse Splicing

`packImagePartitions()` (`vector/lib/imager/pack.go`) moves `stageRoot/efi` and `stageRoot/boot` into a sibling temp dir (`packDir/{efi,boot}`) and recreates empty `stageRoot/{efi,boot}` mountpoint dirs (`0755`):

- **EFI (p1, FAT32):** `mergeCaseInsensitiveDir` merges case-colliding dirs (failing loudly on file collisions) → `mkfs.vfat -F 32 -n ME<date> -i <efiVolID>` → `mcopy -i part1.img -s -p -Q <entries...> ::/` (`MTOOLS_SKIP_CHECK=1`) → `writeSparsePartition` (`SEEK_DATA` extents, full-copy fallback) into `imagePath` at `p1.offsetBytes`.
- **BOOT (p2, `vfat` or `btrfs`):**
  - `vfat` (default in `conf/matrixos.conf`): `normalizeOstreeBootForVfat` promotes the `loader` symlink target (e.g., `loader.1`) to a real directory (rejecting path traversal), removes `boot -> .`, verifies zero symlinks remain, merges case-colliding dirs, formats with `mkfs.vfat`, populates with `mcopy`, splices sparsely.
  - `btrfs`: `mkfs.btrfs -q -f -L MB<date> -U <bootFsUUID> --rootdir packDir/boot part2.img`, splices sparsely.
- **ROOT (p3, `btrfs`, optional offline LUKS2):**
  - Both encrypted (`pack.go:823`) and unencrypted (`pack.go:836`) roots pass `shrink=true` to `packBtrfsPartition`, running `mkfs.btrfs -q -f -L MR<date> -U <rootFsUUID> --compress zstd:6 --rootdir stageRoot --shrink <partImg>`.
  - Encrypted (`Imager.Encryption=true`): computes the compact 4 KiB-aligned container size plus 32 MiB (`compactLuksContainerSize`, capped by `alignedLuksContainerSize(p3.sizeBytes)`), copies sparsely into `part3.img`, and runs:
    ```text
    cryptsetup reencrypt --encrypt --type luks2 --cipher aes-xts-plain64 --key-size 512 --uuid <luksUUID> --reduce-device-size 32M --disable-locks --batch-mode --key-file=<file|-> part3.img
    ```
    (zero host `dm-crypt` mapping). The remaining tail of partition 3 stays sparse zeros on disk; `systemd-growfs-root.service` expands btrfs on first boot.
  - Splices `part3.img` sparsely into `imagePath` at `p3.offsetBytes` and removes `part3.img`.

### 4. VM Smoke Testing & USB Flash Hints

- **Encrypted VM unlock:** `vector dev vm` unlocks LUKS2 images via systemd credentials (`io.systemd.credential.binary:cryptsetup.passphrase`) passed through QEMU SMBIOS type 11 (`0600` temp file; never logged or placed in argv).
- **Non-destructive VM snapshots:** `vector/tests/smoke.sh` passes `--snapshot` (RAM-backed `filesystems.QemuSnapshotTmpDir` in `vector/commands/vm.go`) instead of copying the image.
- **USB flash hints:** `ShowImageTestInfo` (`vector/lib/imager/artifacts.go`) emits `dd` commands with `bs=4M conv=fsync status=progress` (never `conv=sparse`, which skips zero blocks and can leave stale data on reused drives).

---

## 6. Parallel Worker Diagnostics & Failure Tailing

`vector/lib/worker` owns the shared parallel-execution primitives:

- `RunPool` (`pool.go`) — used by `releaser.ParallelRelease` and `imager.ParallelImage` (`seeder.ParallelSeed` uses its own dependency-graph `runWorkerPool`).
- Synchronized `IO` (`io.go`) and `FlushWriters`.
- Canonical ANSI stripping: `StripANSI` (`io.go`), shared by `commands/styled_writer.go` and `worker/tail.go`.
- Bounded worker failure tailing (`tail.go`): `TailBuffer` (`DefaultTailLines = 80`, `maxTailLineBytes = 4096`), `Tee(io.Writer)` (preserves `nil` writers and forwards `Flush()`), `TailError`, and `SummaryError`.
- Failure tailing is wired into `seeder.ParallelSeed`, `releaser.ParallelRelease`, and `imager.ParallelImage` (where `OnError` prints `SummaryError` to avoid duplicating the tail mid-run). `AllCommand.run()` (`vector/commands/all.go`) persists the final `Error: <runErr>` (including the worker tail) into `build-*.log` before closing/emailing it.

---

## 7. Host Prerequisites, Security & Build Environments

### One-Time Host Setup (`dev/install.sh`)

- `--check`: read-only check callable as a regular user; exits `1` with remediation (`sudo ./dev/install.sh`) if a prerequisite is missing.
- Apply mode (root):
  1. Verifies `unshare`, `newuidmap`, `newgidmap` exist with setuid or `cap_setuid`/`cap_setgid`.
  2. Configures non-overlapping `/etc/subuid` and `/etc/subgid` ranges (≥ 65536 IDs) for `--user` (defaults to `${SUDO_USER:-$(id -un)}`; refuses `root`).
  3. Configures `kernel.unprivileged_userns_clone = 1` and `user.max_user_namespaces = 28633` via `/etc/sysctl.d/99-matrixos-rootless.conf` when needed, and warns on Ubuntu's `kernel.apparmor_restrict_unprivileged_userns = 1`.
  4. Writes `/etc/systemd/system/user@.service.d/delegate.conf` (`Delegate=cpu cpuset io memory pids`) and reloads systemd when active.
  5. Creates/chowns top-level workspace directories (`locks`, `logs`, `ostree`, `out`, `out/images`, `out/mounts`, `out/seeder/{downloads,distfiles,binpkgs,gpg-keys,chroots}`). Runs non-symlink recursive chown (`chown -h -R -P`) **only** on `locks`, `logs`, `ostree`, `out/images`, `out/ostree-gpg-private`, and `out/seeder/{downloads,gpg-keys}` — never on `out/mounts` or `out/seeder/{chroots,distfiles,binpkgs}` (which may contain subuid-owned files).
  6. Hard-checks reflink support via a 4 KiB non-zero `cp --reflink=always` probe (**btrfs**, **XFS** `reflink=1`, or **bcachefs**).
  7. Checks CPU virtualization (`vmx`/`svm`) and `/dev/kvm` access on `x86_64`/`amd64` (warns with nested-virt hints when absent; adds user to `kvm` in apply mode).

### Runtime Binary Checks (`vector dev check`)

`VerifyImageFileEnvironmentSetup` (`vector/lib/validation/qa.go`) verifies required host binaries via `LookPath` (including `mcopy`, `sfdisk`, `mkfs.btrfs`, `mkfs.vfat`, `mkfs.ext4`, `sgdisk`, `cryptsetup`, `qemu-system-x86_64`, `qemu-img`, `ostree`, `gpg`, `openssl`, `xz`, plus base tools `chroot`, `findmnt`, `fstrim`, `partprobe`, `udevadm`, `unshare`). It does not probe `mkfs.btrfs --rootdir` or `/dev/kvm` (`/dev/kvm` is checked by `dev/install.sh`).

### Shared Host Caches (`distfiles`, `binpkgs`)

Files written by Portage as `portage:portage` (`250:250`) appear on the host under subuid `100249`. In-chroot cleanup (`poster.sh`) works transparently; manual host-side deletion requires:

```bash
unshare --user --map-auto --map-root-user --setgroups=allow -- rm -rf -- <path>
```

### Supported Build Environments

- **Docker (recommended primary workflow):** [dev/docker/README.md](../../dev/docker/README.md) — rootless Debian Trixie slim container with `cgroup: private`, default-deny [seccomp.json](../../dev/docker/seccomp.json) allowlist (`SCMP_ACT_ERRNO` / `ENOSYS`), `apparmor=unconfined`/`systempaths=unconfined` (required for unprivileged `unshare` and fresh `/proc` mounts), zero setuid/setgid regular files (file-capability `newuidmap`/`newgidmap`), `cap_drop: ALL` with no `DAC_OVERRIDE` (startup caps `CHOWN`, `SETPCAP`, and optional `SYS_ADMIN` permanently stripped from `CapBnd` via `setpriv --inh-caps=-all --bounding-set=-all,+setuid,+setgid`), and a single `/matrixos` repo mount.
- **Desktop AppImage (zero host edits):** [dev/appimage/README.md](../../dev/appimage/README.md) / [appimage-builder.md](appimage-builder.md) — ephemeral Stage 0 MicroVM with Wails v2 GUI, Boot & Test, Flash USB, selective cleanup, and interactive Chroot / Stage 0 shells.
- **Native rootless host:** `sudo ./dev/install.sh` once, then `./dev/build.sh` as a regular user (`dev/build.sh` auto-runs `dev/install.sh --check` when non-root).
- **Legacy root host:** `sudo ./dev/build.sh` continues to work on the exact same unified code path.

### Architectural Tradeoffs: Native-in-Docker vs Stage 0 VM-in-Docker

For headless servers and homelabs, `dev/docker/` intentionally runs the rootless pipeline **natively inside Docker** instead of booting the AppImage's Stage 0 MicroVM inside Docker.

```text
  ENGINE A: Native Rootless (host kernel)       ENGINE B: Stage 0 MicroVM (own kernel)
  =======================================       ======================================
  Needs: btrfs/XFS + /etc/subuid + cgroup v2    Needs: nothing on host (just /dev/kvm)
  Chroots & ostree/ live directly on host       Chroots & ostree/ live in workspace.img

       ┌─────────────────────────┐                   ┌─────────────────────────┐
       │   1. dev/docker/        │                   │   2. dev/appimage/      │
       │   (Current server path) │                   │   (Desktop GUI + CLI)   │
       │                         │                   │                         │
       │  Docker container       │                   │  Wails GUI + QEMU       │
       │   └─ entrypoint.sh      │                   │   └─ Stage 0 MicroVM    │
       │       └─ ./dev/build.sh │                   │       └─ ./dev/build.sh │
       └─────────────────────────┘                   └───────────┬─────────────┘
                                                                 │
                                                                 │ same kernel, initramfs,
                                                                 │ & --headless runner
                                                                 │ (just strip Wails GUI)
                                                                 ▼
                                                     ┌─────────────────────────┐
                                                     │   3. "Stage 0 in Docker"│
                                                     │   (Hypothetical option) │
                                                     │                         │
                                                     │  Docker container       │
                                                     │   └─ QEMU (headless)    │
                                                     │       └─ Stage 0 MicroVM│
                                                     │           └─ build.sh   │
                                                     └─────────────────────────┘
```

```text
Native-in-Docker (dev/docker/) — adopted for servers / CI:
  Bare metal:   L0 Host ──► Docker ──► unshare/chroot ──► L1 Smoke-Test VM
  In L1 VM:     L0 Host ──► L1 Build VM (e.g. Proxmox) ──► Docker ──► unshare/chroot ──► L2 Smoke-Test VM

Stage 0 VM-in-Docker — not adopted:
  Bare metal:   L0 Host ──► Docker ──► L1 Stage 0 VM ──► unshare/chroot ──► L2 Smoke-Test VM
  In L1 VM:     L0 Host ──► L1 Build VM (e.g. Proxmox) ──► Docker ──► L2 Stage 0 VM ──► L3 Smoke-Test VM (slow/fragile or TCG)
```

| Dimension | Native-in-Docker (`dev/docker/`) | Stage 0 VM-in-Docker (not adopted) | Desktop AppImage (`dev/appimage/`) |
| --- | --- | --- | --- |
| **Nesting depth (bare metal)** | L1 (smoke-test VM only) | L2 (Stage 0 + smoke-test VM) | L2 (Stage 0 + smoke-test VM) |
| **Nesting depth (inside L1 VM)** | L2 (manageable nested KVM) | **L3** (fragile/slow or TCG fallback) | L3 if run inside an L1 VM |
| **Security boundary** | Hardened container + host-kernel userns | Guest-kernel VM (container needs only `/dev/kvm`) | Guest-kernel VM (zero host edits) |
| **Host prerequisites** | Docker + reflink FS (`/dev/kvm` optional for smoke tests) | Docker (`/dev/kvm` / nested KVM recommended) | Zero host edits (`/dev/kvm` recommended) |
| **Filesystem & I/O** | Direct reflink bind mount (`/matrixos`) | 9p + sparse btrfs `workspace.img` overhead | 9p + sparse btrfs `workspace.img` |
| **Monitoring & containment** | Native cgroup v2 per-worker metrics & limits (hard limits with `SYS_ADMIN`) | Opaque single QEMU process from Docker's view | GUI console & RAM/vCPU sliders |

**Why native-in-Docker remains the better server architecture:**

- **Only two unconfined flags remain** — both mandated by Linux/Docker mechanics when running `unshare` directly on the host kernel:
  - `apparmor=unconfined` — Docker's `docker-default` profile denies `mount(2)` propagation even inside an unprivileged user namespace (`cannot change root filesystem propagation`).
  - `systempaths=unconfined` — Docker's masked `/proc/*` paths cause the kernel's `mount_too_revealing()` check to reject fresh `unshare --mount-proc` mounts (`Operation not permitted`). This flag disables **all** Docker `MaskedPaths` and `ReadonlyPaths` (including `/proc/sys`, `/proc/bus`, `/proc/irq`, `/proc/sysrq-trigger`, and `/sys/firmware`), mitigated by running builds as non-root `builder` with `cap_drop: ALL`, `CapBnd=0xc0`, and `seccomp.json`.
- **All other configured guardrails stay strictly enforced** in `dev/docker/`: `privileged: false`, `cgroup: private`, `cap_drop: ALL`, no `DAC_OVERRIDE`, all setuid/setgid regular-file bits stripped across `/` (with `newuidmap`/`newgidmap` converted to file capabilities, enforced by exact `getcap -r /usr` equality at image build time), `CapBnd` permanently locked to `0x00000000000000c0` (`CAP_SETUID | CAP_SETGID` only) before `builder` runs (startup-only `SYS_ADMIN` can also be removed in `compose.yml` for soft worker limits), and the default-deny `dev/docker/seccomp.json` allowlist (`SCMP_ACT_ERRNO` / `ENOSYS`, with argument-filtered `personality`). Note that `no-new-privileges` is intentionally omitted because file-capability elevation on `newuidmap`/`newgidmap` requires it.
- **Stage 0 VM-in-Docker** would eliminate `apparmor=unconfined` and `systempaths=unconfined` in exchange for a guest-kernel boundary, but on virtualized homelab hosts (e.g. a Proxmox L1 VM running Docker) it pushes smoke tests to **L3 nested virtualization**, adds 9p/`workspace.img` I/O overhead, and hides per-worker build processes behind a single QEMU process. Keep `dev/docker/` for servers/CI and `dev/appimage/` for zero-setup desktops.
