# Go Toolchain, Architecture & Invariants

## Go Toolchain & Language Compatibility

- `go.mod` and `.github/workflows/release-vendor.yml` pin **`go 1.27.0`**.
- Even if the local host runs a newer Go compiler, **never** use language features or stdlib APIs introduced after the Go version pinned in `go.mod` (`go 1.27.0`), which fail `go vet` / builds targeting `go 1.27.0`.
- Keep dependencies minimal (`go.mod` currently depends only on `golang.org/x/sys`). Do not add third-party dependencies without explicit user approval.

## Configuration (`vector/lib/config`)

- `IniConfig` loads base config + optional `ParentConfig` + `*.conf.d/*.conf`, storing per-key value history (`map[string][]string`) and expanding relative paths against `matrixOS.Root`, `matrixOS.DefaultRoot`, `matrixOS.ConfRoot`, `matrixOS.ArtifactsRoot`, `matrixOS.PrivateGitRepoPath`, and `matrixOS.DefaultPrivateGitRepoPath`.
- **`IniConfig.GetBool` vs `MockConfig.GetBool` quirk**: `IniConfig.GetBool(k)` checks `GetItem(k) == "true"`, whereas `MockConfig.GetBool(k)` reads `m.Bools[k]` (separate from `m.Items[k]`). Before switching any caller between `GetItem(k) == "true"` and `GetBool(k)`, audit all tests using `MockConfig` so mock fixtures populate the matching field.
- Always isolate per-worker configuration overrides by calling `cfg.Clone()` + `AddOverlay(...)` rather than mutating a shared `IConfig`.

## Parallelism, Worker Isolation & Shared Resources

- **Per-worker instances**: Parallel stages (`seeder`, `releaser`, `imager`) run multiple goroutines concurrently. Never share mutable `*ostree.Ostree`, `*filesystems.Fsenc`, `*imager.Imager`, `*releaser.Releaser`, or `*seeder.Seeder` state across workers without explicit synchronization; construct isolated per-worker instances (`ostree.NewOstree`, cloned config, per-worker buffered writers).
- **Shared host/repo serialization**:
  - **GPG keyring/agent**: `ostree.gpgKeyIDLocked`, `ostree.GpgSignFile`, and `ostree.PatchGpgHomeDir` mutate shared GPG home dirs (`gpg-agent.conf`, keyrings) and must stay serialized under `ostree.gpgMu`.
  - **OSTree repository mutations**: Concurrent `ostree` repo operations (`InitRepo`, `MaybeInitializeRemote`, `Commit`, `Prune`, `GenerateStaticDelta`, `UpdateSummary`) targeting the same `repoDir` must be serialized per canonical repo path via `ostree.LockRepo` to avoid lock contention, TOCTOU races, and summary corruption.
  - **Offline LUKS2 encryption**: In `ModeCreateImageFile` (used by `ParallelImage` and `vector build image` without device flags), rootfs encryption shrinks the plaintext btrfs image via `mkfs.btrfs --shrink` (`compactLuksContainerSize`) and runs offline `cryptsetup reencrypt --encrypt` on a 4 KiB-aligned container file (`alignedLuksContainerSize`), leaving the remainder of partition 3 as sparse zeros so `systemd-growfs-root.service` expands it on first boot with no host `/dev/mapper/` devices. Guest kernel boot args use `rd.luks.uuid=<UUID>` (`imager/bootloader.go`).
  - **Signal handling**: `commands.SignalGuard` coordinates nested guards via a process-wide LIFO stack (`activeGuards`, serialized with per-guard `cleanupMu`) so inner guards (e.g. `all` calling `seeds`/`releases`/`images`) never clobber outer signal handlers or leak cleanups. Preserve `Disarm()` no-op semantics on unarmed guards.
  - **Cgroup v2 worker pools**: `cgroups.WorkerPool` enforces memory + CPU (`cpuset` or `cpu.max`) isolation for parallel seeders via `clone3(CLONE_INTO_CGROUP)` (`AcquireSysProcAttr`). Parent cgroup directories must be unique per pool instance within a process, and `Close()` must synchronize cleanly against concurrent `BoostWorker`/`UnboostWorker`/`AcquireSysProcAttr`.
  - **Worker pool & failure tailing**: `vector/lib/worker` owns `RunPool` (used by `releaser.ParallelRelease` and `imager.ParallelImage`; `seeder.ParallelSeed` uses its own DAG scheduler), synchronized `IO`/`FlushWriters`, canonical `StripANSI` (used by `vector/commands/styled_writer.go` and `tail.go`), and bounded `TailBuffer` (`DefaultTailLines = 80`) / `TailError` / `SummaryError` (wired into `seeder.ParallelSeed`, `releaser.ParallelRelease`, and `imager.ParallelImage`; preserved via `runErr` in `AllCommand` logs).

## Safety, Testing & Dependency Injection Conventions

- **Lean, contained design — no overengineering**: Keep code, scripts, configs, and architecture minimal, direct, and easy to read. Do not introduce speculative knobs/env vars, redundant config or abstraction layers, duplicated checks across scripts, or brittle custom policy/allowlist files where standard OS or distro mechanisms suffice.
- **Zero bloat — reuse or extend canonical owners**: Enforce [ownership-map.md](ownership-map.md) (Single Source of Truth & Zero Duplication): reuse or extend `vector/lib/...`, `vector/commands/...`, and `build/seeders/lib/...` instead of reimplementing helpers or domain logic.
- **Never execute binaries from inside a target chroot/rootfs**: Host-side code (`vector` QA/validation, releaser service/hook code, `release/hooks/`, `image/`) must **never** invoke binaries stored inside a target chroot (`chroot <dir> <bin>`, or removed helpers like `ChrootOutput`) because host and chroot may have incompatible ABIs (different glibc/kernel versions or cross-architecture builds). Always inspect or mutate target filesystems from the host using host tools (`modinfo <path>`, `systemctl --root=<dir>`, `glib-compile-schemas <dir>`, direct file/header reads, `statInRoot`). The only permitted chroot executions are seeder chroot phases (Gentoo Portage and desktop `dconf update` in `build/seeders` `chroot.sh`/`poster.sh`), `releaser` `PostCleanShrink` (`emerge --depclean`), and interactive `vector dev enter`.
- **Small, focused functions**: Keep functions short, single-purpose, and easy to scan (target ~15–40 lines). Break multi-step logic into small helpers and share common setup/lookup tables instead of writing long, monolithic functions or duplicating boilerplate.
- **Rootfs safety**: Always guard destructive operations (`rm -rf`, mounts, chroot staging) with `filesystems.CheckDirIsRoot` or path validation so an empty/misconfigured path can never target `/`.
- **Command execution**: Inject `runner.Func` / `runner.ChrootRunFunc` (defaulting to `runner.Run` / `runner.ChrootRun`) instead of hardcoding `exec.Command` directly in library packages, so unit tests can mock subprocesses without root or external binaries.
- **Output writers**: Route library output through injected `io.Writer`s (`stdout`/`stderr`, synchronized for concurrent use) rather than writing directly to `os.Stdout`/`os.Stderr`, so parallel workers can buffer and prefix logs cleanly and commands can mirror output to log files.
- **Interface conformance**: Keep compile-time interface assertions (`var _ IFoo = (*Foo)(nil)` and mock checks) on library implementations and mocks.
- **Lifecycle cleanups in commands**: Unit tests may invoke internal command methods (e.g. `EnterCommand.run()`) directly without going through `RunWithGuard`; verify test call paths before removing local `defer Cleanup()` calls.
- **Upgrade ESP rollback safety**: Keep `--update-bootloader` opt-in in `vector upgrade`; normal upgrades may warn on outdated ESP bootloader binaries but must not silently mutate the ESP.
