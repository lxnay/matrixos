# Rootless Seeding Architecture

- **Status:** Implemented & Verified (Phase 1; unified single-path in Phase 4)
- **Branch:** `userspace`
- **Scope:** Building, inspecting, and cleaning matrixOS seed chroots without root privileges or `sudo`
- **Companion designs:** [rootless-releases.md](rootless-releases.md), [rootless-imager.md](rootless-imager.md)

---

## 1. Goals & Scope

Enable unprivileged users on modern Linux hosts to run:

- `./dev/build.sh seeds [args...]` / `vector build seeds`
- `vector dev enter <target>`
- `vector dev janitor` (including `SeedsCleaner` removal of subuid-owned seed chroots)

without losing any core build guarantees:

- Full chrooting and Gentoo Portage isolation (`userpriv`, `userfetch`, `usersandbox`, `fowners`, `systemd-sysusers`).
- Lossless preservation of `setuid`, `setgid`, sticky bits, extended attributes (`security.capability` v3 namespaced xattrs), numeric UIDs/GIDs, hardlinks, and copy-on-write reflinks (`cp -a --preserve=links --reflink=auto`).
- Host networking with a pristine `/sys` and minimal synthetic `/dev` so host hardware state does not leak into seed builds.
- Per-worker cgroup v2 resource limits when systemd delegation is available, with graceful fallback to soft CPU/memory env limits when not.
- Full backward compatibility when running as `root` (`euid == 0`) on the same unified code path (across `seeds`, `release`, `releases`, `image`, `images`, and `all`).

---

## 2. UID/GID Mapping Architecture (Option A1)

When `os.Geteuid() != 0`, `vector/lib/runner` wraps both chrooted and host-side privileged operations in a multi-UID user namespace via `util-linux` `unshare`:

```text
unshare --user --map-auto --map-root-user --setgroups=allow ...
```

- Container `UID 0` / `GID 0` maps to host `euid` / `egid` (e.g., `1000:100`).
- Container `UID 1..65535` / `GID 1..65535` maps to the user's `/etc/subuid` and `/etc/subgid` range (e.g., `100000..165534`), configured via setuid/file-cap `newuidmap` and `newgidmap`.
- **Order matters:** `--map-root-user` implies `--setgroups=deny` in `util-linux`, so `--setgroups=allow` is always passed *after* `--map-root-user` to keep `setgroups(2)` usable inside the namespace for Portage `userpriv`/`usersandbox` and multi-group service accounts.
- Host-side writes performed by `vector` directly (`resolv.conf`, `/matrixos` clone, done flags, `private/` signing keys with `0600`) are owned by host `euid`, which automatically appears as `root:root` inside the chroot.
- **Why A1 over alternatives:**
  - *Single-UID A2 (`unshare --user --map-root-user`)* breaks `chown` to non-zero UIDs/GIDs, `setgroups`, and Portage `userpriv`, and permanently flattens ownership to `0:0`, forcing brittle UID reconstruction later in Releaser/Imager.
  - *External container runtimes (`bwrap`/`podman`)* either lack multi-UID mapping (`bwrap`) or add heavy runtime dependencies that conflict with matrixOS's directory-based chroot tree, reflink cloning, and dynamic worker boosting.

### Forward Compatibility for Releaser & Imager

Because real container UIDs/GIDs are preserved on disk via `/etc/subuid` and `/etc/subgid`, future rootless Releaser and Imager stages can run `ostree commit`, filesystem tooling, and image creation inside the same user namespace and observe exact UIDs (`0`, `250`, etc.) without ad-hoc ownership rewriting.

---

## 3. Preservation Invariants

### Setuid, Setgid, Sticky, and Extended Attributes

- `build/seeders/00-bedrock/prepper.sh` extracts stage3 tarballs with:
  ```bash
  tar -xpf "${stage3_file}" \
      --xattrs-include='*.*' \
      --numeric-owner \
      --exclude='./dev/?*' \
      --exclude='dev/?*' \
      -C "${unpack_dir}"
  ```
  - `-p` preserves full mode bits (`setuid`, `setgid`, sticky).
  - `--xattrs-include='*.*'` is required because GNU `tar --xattrs` alone skips `security.*` namespaces such as `security.capability`.
  - `--numeric-owner` prevents host `/etc/passwd` or `/etc/group` name resolution from scrambling IDs.
  - `--exclude='./dev/?*' --exclude='dev/?*'` keeps the empty `/dev` directory itself (satisfying `sanity_check_latest_bedrock`) while skipping device nodes that fail `mknod` with `EPERM` inside unprivileged user namespaces.
- Inside the user namespace, Linux stores `security.capability` as v3 namespaced xattrs tied to the root UID of the user namespace (`host euid`), allowing capabilities to work inside the chroot without granting host privileges.

### Reflinks & Hardlinks

- `Seeder.ExecutePrepper` runs via `runner.UserNSRun` so `tar -xpf`, `cp -a --preserve=links --reflink=auto`, `rm -rf`, and `_move_chroot_dir_away` all execute inside the same mapped user namespace.
- Copy-on-write reflinks on btrfs/XFS and hardlink preservation checks (`preppers_lib.check_hardlink_preservation`) remain fully intact across layered seeds (`00-bedrock` -> `10-server` -> `20-gnome` / `21-cosmic`).

---

## 4. Rootless Mounts & Networking (Option C1)

> **Phase 4 update**: `MATRIXOS_ROOTLESS` and `_is_rootless()` have been
> removed. `build/init/init.sh` now unconditionally uses the pristine `tmpfs`
> `/sys`, synthetic `tmpfs` `/dev`, `newinstance` `devpts`, and tolerant
> `cgroup2` mount path for both root and non-root invocations.

Previously, `vector/lib/runner` passed `MATRIXOS_ROOTLESS=1` in the child environment (without mutating the caller's `Env` slice; starting from `os.Environ()` when `c.Env == nil`). `build/init/init.sh` switched mount behavior based on this flag:

| Mount | Root mode (`euid == 0`) | Rootless mode (`MATRIXOS_ROOTLESS=1`) |
| --- | --- | --- |
| Network | Host network | Host network (no `--net`, no `slirp4netns` overhead) |
| `/proc` | `unshare --mount-proc=<chroot>/proc` | `unshare --mount-proc=<chroot>/proc` |
| `/sys` | `mount -t sysfs sys` | Pristine `tmpfs` (`rw,nosuid,nodev,noexec,mode=0755`) + `--make-private` |
| `/sys/fs/cgroup` | `mount -t cgroup2 none` | `mount -t cgroup2 none` (warning + continue on failure) |
| `/dev` | `mount -t devtmpfs` | Synthetic `tmpfs` (`rw,nosuid,mode=0755`) + bind-mounted `/dev/{null,zero,full,random,urandom,tty}` + symlinks (`/dev/fd`, `/dev/stdin`, `/dev/stdout`, `/dev/stderr`, `/dev/ptmx -> pts/ptmx`) |
| `/dev/pts` | `devpts` (`gid=5,mode=600,ptmxmode=000`) | `devpts` (`newinstance,gid=5,mode=600,ptmxmode=0666`) |
| `/dev/shm` | `tmpfs` (`rw,nosuid,nodev,mode=1777`) | `tmpfs` (`rw,nosuid,nodev,mode=1777`) |
| `/run/lock` | `tmpfs` (`size=5M`) | `tmpfs` (`size=5M`) |

Using a pristine `tmpfs` at `/sys` prevents leaking host hardware/firmware/sysfs state into the seed build environment. Mounting `cgroup2` over `/sys/fs/cgroup` still works under `--user --cgroup` because `cgroup2` supports `FS_USERNS_MOUNT`.

---

## 5. Rootless Cgroups v2 (Option B1)

When `os.Geteuid() != 0` and no explicit `CgroupRoot` override is set, `vector/lib/cgroups.WorkerPool`:

1. Checks `/sys/fs/cgroup/cgroup.controllers` and reads the caller's unified cgroup path from `/proc/self/cgroup`.
2. **Direct delegated fast-path (containers without systemd):** `tryDirectDelegatedParentCgroup` checks whether the caller's parent directory (e.g., `/sys/fs/cgroup/builder.slice` prepared by `dev/docker/entrypoint.sh` with the caller placed in `builder.slice/session.scope`) is strictly inside `/sys/fs/cgroup`, has a writable `cgroup.procs`, and exposes `memory` in `cgroup.controllers`. If so, it creates `vector-seeds-<pid>-<seq>` directly underneath that parent with zero `systemd-run` dependency.
3. **Systemd user scope fallback (native hosts):** Launches a transient delegated user scope:
   ```text
   systemd-run --user --scope --quiet --unit=vector-seeds-<pid>-<seq> -p Delegate=yes -- /bin/sh -c '...'
   ```
3. Moves the scope-holder shell into `<scope>/init/cgroup.procs` immediately so the scope root contains no internal processes (required by cgroup v2 before enabling controllers in `cgroup.subtree_control`).
4. Holds the scope open via an open stdin pipe and tears it down cleanly on `Close()` (closing stdin, waiting with a bounded timeout, falling back to `SIGKILL`, and removing `init/` + scope dir best-effort).
5. Validates that the returned scope path is strictly inside `/sys/fs/cgroup` and that the **common ancestor** between the caller's cgroup and the scope directory has a writable `cgroup.procs` (required by Linux for `clone3(CLONE_INTO_CGROUP)`).
6. Enables `memory` plus `cpuset` (preferred when delegated) or `cpu` (`cpu.max` fallback).
7. If delegation, `systemd-run`, common-ancestor write permission, or `+memory` is unavailable, returns `cgroups.ErrCgroupUnavailable`.

In `vector/commands/seeds.go`, `ErrCgroupUnavailable` logs a warning and degrades gracefully to soft per-worker limits passed via `SEEDER_MAX_PROCS` and `SEEDER_MAX_MEM_GIB`, consumed by `build/seeders/lib/chroots_lib.sh` only when cgroup limits are absent.

---

## 6. Host One-Time Setup (`dev/install.sh`)

`dev/install.sh` is an idempotent, distro-agnostic setup script covering host prerequisites:

- `--check`: read-only check callable as a regular user; exits `1` with actionable remediation (`sudo ./dev/install.sh`) if any required prerequisite is missing.
- Apply mode (requires root):
  1. Verifies `unshare`, `newuidmap`, `newgidmap` exist and carry setuid or `cap_setuid`/`cap_setgid` capabilities.
  2. Ensures non-overlapping `/etc/subuid` and `/etc/subgid` ranges (≥ 65536 IDs) for the target user (`--user`, defaulting to `${SUDO_USER:-$(id -un)}`). Refuses to configure `root` implicitly.
  3. Configures `kernel.unprivileged_userns_clone = 1` and `user.max_user_namespaces = 28633` via `/etc/sysctl.d/99-matrixos-rootless.conf` when host sysctls restrict unprivileged user namespaces, and warns on Ubuntu's `kernel.apparmor_restrict_unprivileged_userns = 1`.
  4. Writes `/etc/systemd/system/user@.service.d/delegate.conf` with `Delegate=cpu cpuset io memory pids` and runs `systemctl daemon-reload` when systemd is active.
  5. Creates/chowns top-level workspace directories (`locks/{seeder,releaser,imager}`, `logs`, `ostree`, `out`, `out/images`, `out/mounts`, `out/seeder/{downloads,distfiles,binpkgs,gpg-keys,chroots}` — plus recursive non-symlink chown of `locks`, `logs`, `ostree`, `out/images`, `out/ostree-gpg-private`, `out/seeder/{downloads,gpg-keys}`) without ever running `chown -R` on `out/mounts` or `out/seeder/{chroots,distfiles,binpkgs}`.
  6. Hard-checks reflink support via a 4 KiB non-zero `cp --reflink=always` probe in `out/` (or `REFLINK_PROBE_DIR` / workspace root), failing with an actionable message recommending **btrfs**, **XFS** (`reflink=1`), or **bcachefs**.
  7. Checks CPU virtualization (`vmx`/`svm`) and `/dev/kvm` access on `x86_64`/`amd64` (warning with nested-virtualization guidance for AMD Ryzen / Intel hosts when unavailable, and adding the user to `kvm` in apply mode when lacking r/w access).

`dev/build.sh` runs `dev/install.sh --check` when invoked as a non-root user (while preserving legacy `sudo ./dev/build.sh` root support) and supports `./dev/build.sh {all,seeds,release,releases,image,images} [args...]`.

For portable, reproducible builds across host distros, [dev/docker/](../../dev/docker/README.md) is the recommended primary build environment (Debian Trixie slim + `cgroup: private` + tight custom `seccomp.json` + single repo mount at `/matrixos` configured strictly by `conf/matrixos.conf`).

---

## 7. Security & Soundness Notes

- **Destructive cleanup safety:** `SeedsCleaner` verifies `filesystems.CheckDirIsRoot(path)` and `filesystems.CheckActiveMounts(path)` before invoking `runner.UserNSRun` on `rm -rf -- <path>`.
- **No recursive chown on chroot/staging trees:** `dev/install.sh` only `chown -h -R -P`s `locks`, `logs`, `ostree`, `out/images`, `out/ostree-gpg-private`, `out/seeder/downloads`, and `out/seeder/gpg-keys` (never `out/mounts` or `out/seeder/{chroots,distfiles,binpkgs}`, which may hold subuid-owned files).
- **Shared host caches (`distfiles`, `binpkgs`):** Files written by Portage as `portage:portage` (`250:250`) appear on the host under subuid `100249`. In-chroot cleanup (`poster.sh`) works transparently; host-side manual cleanup requires the userns helper (`unshare --user --map-auto --map-root-user --setgroups=allow -- rm -rf ...`).
- **Environment slice safety:** `runner.withEnvVar` always clones the input slice before setting `MATRIXOS_IN_USERNS=1`, preventing aliasing bugs across parallel workers.
- **Pipe backpressure & goroutine lifecycle:** The rootless cgroup scope holder drains stdout/stderr continuously in dedicated goroutines with bounded timeouts so child processes can never deadlock on full pipes.
- **Root backward compatibility:** When `os.Geteuid() == 0`, `runner.ChrootRun` and `runner.UserNSRun` skip `--user --map-auto` and run directly, while `build/init/init.sh` always uses the same unified pristine `tmpfs` `/sys` and synthetic `tmpfs` `/dev` mount setup for both root and non-root invocations.
