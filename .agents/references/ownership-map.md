# Single Source of Truth & Canonical Ownership Map

Duplicating matrixOS domain logic, path/marker conventions, or shared helpers across Go, Bash, or JS is a **`P1` blocking defect**, never a `P2` nit.

## Rules

- **Search-first gate (before writing any code)**: Before adding any new helper, parser, scanner, validator, config reader, path/marker check, or domain rule (including in sibling modules like `dev/appimage/gui/` and wrappers like `dev/appimage/stage0/stage0-init.sh`), grep `vector/lib/`, `vector/commands/`, `build/seeders/lib/`, and `conf/` first.
- **Extend the canonical owner — never reimplement in callers**: If a wrapper script, GUI, or sibling Go module needs functionality that `vector`, `vector/lib/...`, or `build/seeders/lib/...` does not yet expose (a machine-readable flag, config query, exported Go helper, or shared shell function), **extend the canonical owner** and delegate to it via CLI invocation, direct Go import, or sourcing the shared shell library. Never work around a missing flag or export by reimplementing domain logic in a caller.
- **Scope boundary**: Standalone unit-test fixtures and genuine pre-`vector` bootstrap setup (e.g., PID-1 fs/device setup in `stage0-init.sh` before `vector` can run) are exempt as long as they do not reimplement matrixOS domain rules.

## Canonical Ownership Map

| Concern | Canonical Owner | Never Reimplement In Callers |
| --- | --- | --- |
| Config loading, INI parsing, path expansion | `vector/lib/config` & `vector cfg get` | Hand-parsing `conf/*.conf` or hardcoding configurable directories |
| Seeder/flavor/chroot discovery & completion markers (`params.sh`, `seeder.complete_*`) | `vector/lib/seeder` & `vector dev enter --list` | Globbing `out/seeder/chroots/` or hardcoding marker filenames |
| Seeder in-chroot & prepper shell helpers (phase markers, locking, emerge/cgroup, active-mount & rootfs checks, bedrock sync, `chroots_lib.update_dconf`) | `build/seeders/lib/{chroots_lib.sh,preppers_lib.sh}` (PID-1 namespace/bind-mount: `build/init/init.sh`; chroot enter: `vector/commands/enter.go`) | Copying seeder/prepper/mount/enter/dconf logic into wrappers |
| Parallel worker pool, synchronized IO, ANSI stripping & failure tailing (`RunPool`, `IO`, `FlushWriters`, `StripANSI`, `TailBuffer`/`TailError`/`SummaryError`) | `vector/lib/worker` | Reimplementing worker pools, ANSI stripping, or failure-log tailing in callers |
| Filesystem, mountinfo, rootfs-safety, overlay/confined-write (`MergeDirIntoRoot`, `WriteConfinedFile`, `EnsureRealDir`), hash, copy, move, size, lock, trim, block-device helpers (and flashing workflow) | `vector/lib/filesystems` (`dev/appimage/gui/go.mod` has `replace matrixos => ../../..`); flashing workflow: `vector flash` | Duplicating mount/copy/overlay/confined-write/hash/lock/block-device/flash logic in `dev/appimage/gui/`, `imager/`, `releaser/`, or scripts |
| Hostname / environment validation (`ValidateHostname`) | `vector/lib/validation` | Reimplementing RFC 1123 hostname checks in callers |
| OSTree & release GPG signing operations, branch shortname helpers (`BranchShortname`, `ReplaceBranchShortname`) | `vector/lib/ostree` (stage3 shell GPG verify/decrypt: `build/seeders/lib/preppers_lib.sh`; Gentoo keyring import: `vector/lib/seeder/worker.go`) | Calling/wrapping OSTree or release GPG signing outside `ostree` |
| Releaser multi-variant overlays (`release/variants/<name>/`, `DetectVariants`, `LoadVariant`, `ResolveVariantBaseRef`) | `vector/lib/releaser` | Reimplementing variant discovery/parsing/fallback logic in callers |
| QEMU/VM boot & disk/image helpers | `vector/commands/vm.go` & `vector/lib/imager` | Reimplementing image/VM logic in wrappers |
| Workspace/artifact cleanup policies | `vector/commands/cleaners/` & `vector dev janitor` | Duplicating cleanup discovery/policy rules |
