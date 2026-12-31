---
name: matrixos-seeding
description: >-
  End-to-end guide for building, inspecting, and cleaning matrixOS seed chroots
  without root privileges. Use this skill when the user asks to seed matrixOS,
  build Gentoo stage3-based seeds (00-bedrock, 10-server, 20-gnome, 21-cosmic, 22-kde),
  resume a seed build, enter a seeded chroot, or troubleshoot rootless seeding setup.
---

# matrixOS Rootless Seeding

Use this workflow to build matrixOS seed chroots directly on a Linux host without root privileges via multi-UID user namespaces, delegated systemd user cgroups v2, pristine `/sys`, synthetic `/dev`, and btrfs/XFS reflinks. For portable containerized builds (the recommended primary workflow), use the [matrixos-docker-build](../matrixos-docker-build/SKILL.md) skill instead. To create a new flavor or customize a derived seed (such as `22-kde`), use the [matrixos-custom-flavor](../matrixos-custom-flavor/SKILL.md) skill.

Design reference: [docs/designs/rootless-build.md](../../../docs/designs/rootless-build.md).

## Step 1: Pre-Flight Verification

Run the read-only host check as the regular user (never run with `sudo`):

```bash
./dev/install.sh --check
./vector/vector dev check
```

- If `./dev/install.sh --check` fails, stop and ask the user to run the one-time root setup script:
  ```bash
  sudo ./dev/install.sh
  ```
  Wait for confirmation before proceeding.
- Note any warnings about `cpuset` delegation (normal until re-login after `dev/install.sh`; `cpu.max` throttling works immediately), CPU virtualization (`vmx`/`svm`) / `/dev/kvm`, or Ubuntu AppArmor userns restrictions.
- `dev/install.sh --check` hard-fails if `out/` (or the repo root) is not on a reflink-capable filesystem (**btrfs**, **XFS** with `reflink=1`, or **bcachefs**).

## Step 2: Gather Seeding Options Interactively

Before launching a build, if the user did not already specify all parameters, ask concisely using `ask_question`:

1. **Which seeds to build?**
   - `(Recommended) All seeds (00-bedrock, 10-server, 20-gnome, 21-cosmic, 22-kde)`
   - `00-bedrock only`
   - `00-bedrock and 10-server`
   - `20-gnome`, `21-cosmic`, or `22-kde` (with dependencies)
2. **Build mode:**
   - `(Recommended) Resume existing partial chroots (--resume)`
   - `Force clean rebuild of selected chroots (--force; keeps warm binpkgs)`
   - `Fresh build from scratch`
3. **Output verbosity & common options:**
   - Verbose output (`--verbose`)
   - Custom stage3 tarball (`--stage3-file <path>`) or skip list (`--skip-seeders <csv>`)
   - Custom chroot dir (`--chroot-dir <path>`) — warn that this is only safe for a single seed at a time.

Remind the user if they have uncommitted changes in `build/` that `conf/matrixos.conf` clones `matrixOS.GitRepo` by default (unless `UseLocalGitRepoInsideChroot=true` is configured, which still only clones committed changes).

## Step 3: Run Seeding

Execute as the unprivileged user:

```bash
# Via dev wrapper (automatically runs ./dev/install.sh --check)
./dev/build.sh seeds --only-seeders=00-bedrock,10-server --resume --verbose

# Or directly via vector
./vector/vector build seeds --only-seeders=00-bedrock,10-server --resume --verbose

# Force clean rebuild of selected chroot(s) while keeping warm binpkgs
# (--force and --resume are mutually exclusive)
./vector/vector build seeds --only-seeders=22-kde --force --verbose
```

## Step 4: Post-Build Verification

1. Confirm done flags exist under `out/seeder/chroots/<seed-name>/build/.seeders_phases/seeder.complete_<seeder>`.
2. Verify preservation invariants inside the user namespace:
   ```bash
   unshare --user --map-auto --map-root-user --setgroups=allow -- \
     ls -ln out/seeder/chroots/bedrock-*/usr/bin/su out/seeder/chroots/bedrock-*/usr/bin/passwd
   ```
   - `setuid`/`setgid` bits should be intact (`-rwsr-xr-x` / `04755` etc.).
   - Check multi-UID ownership (e.g. `0:0` for root binaries, `250:250` for `/var/cache/edb`, `/var/cache/{distfiles,binpkgs}`, or `/var/db/repos` portage-owned files).
   - Check xattrs where installed (e.g. `getcap` inside the chroot).
3. To inspect interactively:
   ```bash
   ./vector/vector dev enter 00-bedrock
   ```
4. To clean up old seed chroots (handles subuid-owned trees safely):
   ```bash
   ./vector/vector dev janitor
   ```

## Troubleshooting

- **Missing `/etc/subuid` or `/etc/subgid` range (< 65536):** Ask the user to run `sudo ./dev/install.sh`.
- **`cpuset` not delegated yet:** `cpu.max` throttling works immediately; log out and back in to activate `cpuset` delegation (do not restart `user@$(id -u).service` from inside an active desktop session, as that terminates the session).
- **Rootless cgroup v2 unavailable (non-systemd or SSH session):** `vector build seeds` automatically logs a warning and falls back to `SEEDER_MAX_PROCS` / `SEEDER_MAX_MEM_GIB` soft limits.
- **Permission denied deleting `out/seeder/chroots/*`, `distfiles/*`, or `binpkgs/*` manually:** Files written by non-root container UIDs (e.g. `portage` UID `250`) are owned by mapped subuids on the host. Use `./vector/vector dev janitor` or:
  ```bash
  unshare --user --map-auto --map-root-user --setgroups=allow -- rm -rf -- <path>
  ```
- **Stage3 device node errors (`mknod: EPERM`):** Ensure `build/seeders/00-bedrock/prepper.sh` passes `--exclude='./dev/?*' --exclude='dev/?*'`.
