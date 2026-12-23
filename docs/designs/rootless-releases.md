# Rootless Releases Design

Status: Implemented & Verified (Phase 2)  
Date: 2026-12-23  
Related: [rootless-seeding.md](rootless-seeding.md)

## Goal

Enable `vector build release` and `vector build releases` to run without host
root privileges while preserving:

- Multi-UID/GID ownership (`0:0`, `250:250`, service accounts, etc.) inside
  OSTree commits.
- `setuid`, `setgid`, sticky bits, hardlinks, and `security.capability` xattrs.
- Copy-on-write reflinks (`cp -a --reflink=auto --preserve=links`) when staging
  `.ostree_rootfs`.
- Full release hook execution (`release/hooks/*/*.sh`), systemd service setup,
  `emerge --depclean` post-clean shrinking, QA checks, and GPG signing.

## Why Self-Reexec Into a Multi-UID User Namespace

Unlike the seeder (which delegates most filesystem work into a chroot script),
the releaser performs many Go stdlib and external operations directly on
subuid-owned files in `chrootDir` and `imageDir` (`.ostree_rootfs`):

- `os.RemoveAll` and `cp -a --reflink=auto --preserve=links`
- `CheckHardlinkPreservation` (walks restricted dirs such as `0700 polkitd`)
- `CleanRootfs` (`RemoveDir`, `EmptyDir`, `RemoveFileWithGlob`)
- `PrepareFilesystemHierarchy` and `ValidateFilesystemHierarchy`
- `PostCleanShrink` (`WalkDir` removing `.a`/`.la`, plus chrooted `emerge --depclean`)
- `NormalizeTimestamps` (`utimensat`, which returns `EPERM` on subuid-owned files
  from outside the user namespace)
- `ReleaseHook` (`chown root`, `grep -rlFI` across `0700`/`0600` files,
  `release_common.chroot`)
- `ostree commit --consume` (reads subuid-owned files and deletes `imageDir`)

Rather than wrapping a dozen separate host syscalls, `ReleaseCommand.Run()` and
`ReleasesCommand.Run()` re-exec the current `vector` binary **once** at command
entry via `syscall.Exec`:

```text
unshare --user --map-auto --map-root-user --setgroups=allow -- <os.Executable()> <os.Args[1:]...>
```

This happens **after** flag parsing, config loading, and rootless prerequisite
verification (`VerifyRootlessSetup`), and **before** `SignalGuard.Arm()`, file
lock acquisition, `imageDir` creation, or GPG daemon startup.

Important implementation detail: `os.Executable()` is resolved before calling
`unshare`. Passing `/proc/self/exe` would resolve to `unshare` after `execve`.

## Distinguishing `NeedsUserNS`, `InUserNS`, and `IsRootless`

Once inside the re-exec'd user namespace, `os.Geteuid()` is `0` (mapped to the
invoking host user). `vector/lib/runner` separates three predicates:

| Helper | Definition | Meaning |
| --- | --- | --- |
| `NeedsUserNS()` | `getEuid() != 0` | Caller is unprivileged on the host and must enter a multi-UID userns. |
| `InUserNS()` | `os.Getenv("MATRIXOS_IN_USERNS") == "1"` | Process was re-exec'd into a rootless multi-UID userns. |
| `IsRootless()` | `NeedsUserNS() \|\| InUserNS()` | Execution is rootless overall (host unprivileged or already inside userns). |

This separation avoids two failure modes:

1. **No nested `--user --map-auto`**: Inside the userns (`euid == 0`),
   `runner.chrootArgs`, `runner.UserNSRun`, and `cleaners.SeedsCleaner` check
   `NeedsUserNS()`, so nested chroots (`worker.RunInitChroot`,
   `filesystems.ChrootOutput`, `release_common.chroot`) do not invoke
   `newuidmap` again.
2. **Keep `MATRIXOS_ROOTLESS=1` for `build/init/init.sh`**: `runner.chrootEnv`
   checks `IsRootless()`, so even minimal environments constructed by
   `worker.RunInitChroot` (without inheriting `os.Environ()`) still receive
   `MATRIXOS_ROOTLESS=1` and mount pristine `tmpfs` `/sys`, synthetic `tmpfs`
   `/dev`, and tolerant `cgroup2`.

An anti-loop guard rejects `MATRIXOS_IN_USERNS=1` when `euid != 0` in both
`runner.ReexecInUserNS()` and `commands.ensureInUserNS()`, preventing infinite
re-exec loops if the environment variable is accidentally set outside a userns.

## OSTree Archive Mode and Metadata Fidelity

`ostree.InitRepo()` uses `--mode=archive`. Archive objects (`.filez`) store
numerical UID/GID, full permission bits (including `setuid`/`setgid`/sticky),
and xattrs as serialized metadata inside regular files owned on the host by the
invoking user.

Inside the A1 multi-UID user namespace (`0 -> host euid`, `1..65535 -> subuid`):

- The kernel exposes container UIDs/GIDs natively (`0:0`, `250:250`, service
  accounts) to `ostree commit` and all release hooks.
- When reading v3 namespaced `security.capability` xattrs from inside the
  matching userns, Linux strips the userns `rootid`, so `ostree commit` records
  standard v2 file capabilities inside the archive.
- `ostree commit --consume` cleans up `.ostree_rootfs` natively without root.

## Hooks, QA, and GPG Signing

- `SetupServices` and `PostCleanShrink` run `build/init/init.sh` through
  `worker.RunInitChroot` with `MATRIXOS_ROOTLESS=1` and no nested `--user`.
- `ReleaseHook` runs directly inside the userns, where `chown root`,
  `grep -rlFI`, and `release_common.chroot` (`unshare --pid --fork ...`) work
  natively.
- `PreCleanQAChecks` uses `filesystems.ChrootOutput` (no nested `--user`).
- `validation.QA.VerifyReleaserEnvironmentSetup("/")` checks
  `VerifyRootlessSetup()` only when `getEuid() != 0`, avoiding a false failure
  inside the userns where `user.Current()` reports `root`.
- `Ostree.DevGpgHomeDir` (`out/ostree-gpg-private/`) is owned by the mapped
  root user inside the userns (the invoking host user outside).

## Host Setup (`dev/install.sh`)

In addition to the seeding directories, `dev/install.sh` manages ownership for:

- `locks/releaser`
- `ostree` (and recursively `ostree/repo`, safe because `--mode=archive` holds
  only host-user objects, never subuid chroot trees)
- `out/ostree-gpg-private` (when present, recursively; never follows symlinks)

`dev/install.sh --check` fails if existing `ostree/`, `ostree/repo/`, or
`out/ostree-gpg-private/` directories are not writable by the target user.

## Future Unification

Superseded by Phase 4 single-path unification: `_is_rootless()` /
`MATRIXOS_ROOTLESS` and `IsRootless()` have been removed, `build/init/init.sh`
always uses pristine `tmpfs` `/sys` and synthetic `tmpfs` `/dev`, and
`vector build all` now runs rootless via subprocess dispatch for `releases` and
`images`.
