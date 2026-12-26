# Agent Guidelines for matrixOS

This document defines the engineering, architecture, and verification standards that AI coding agents must follow when working in this repository. See also [README.md](README.md), [build/README.md](build/README.md), and [CONTRIBUTING.md](CONTRIBUTING.md).

## 1. Repository Layout & Boundaries

matrixOS is a Gentoo-based Linux distribution using OSTree for atomic upgrades. The build pipeline runs in three stages: **Seeder -> Releaser -> Imager**, orchestrated by the Go CLI in `vector/`.

- `vector/` — Go CLI (`vector/main.go`, `vector/commands/`, `vector/lib/`) and VM smoke-test suite (`vector/tests/`). User-facing commands (`upgrade`, `flash`, `setupOS`, `readwrite`, `jailbreak`, `branch`, `kargs`, `cfg`) and build/dev commands (`build seeds|release|releases|image|images|all`, `dev enter|janitor|check|vm`). Note that `vector dev vm` packs `vector/tests/vm-suite/` wholesale into the `TESTDATA` ext4 image (`mkfs.ext4 -d`), so host-side BATS tests must live in `vector/tests/`, not `vector/tests/vm-suite/`.
- `build/` — Seeder layer definitions (`build/seeders/00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`), shared shell libraries (`build/seeders/lib/{preppers_lib.sh,chroots_lib.sh}`), and the unshare/chroot PID-1 entrypoint (`build/init/init.sh`).
- `release/` — Releaser hooks (`release/hooks/`) and service configs (`release/services/`), following the `OSNAME/ARCH/SEEDER_NAME.{sh,conf}` convention.
- `image/` — Bootloader configs (`image/boot/`), imager hooks (`image/hooks/`) for partitioning, bootloaders, and image creation, and image test runners (`image/tests/`).
- `conf/` — INI configuration files: `conf/matrixos.conf` (build/base config) and `conf/client.conf` (deployed-system overlay with `ParentConfig=matrixos.conf`), plus `*.conf.d/*.conf` drop-in overrides. Toolkit root discovery walks up from CWD looking for the `.matrixos` marker file (falling back to `/etc/matrixos/conf` when `config.SystemSearchPathEnabled` is true).
- `dev/` — Developer wrapper scripts (`dev/install.sh`, `dev/build.sh`, `dev/test.sh`, `dev/cdn_pusher.example.sh`), their BATS tests, the portable Docker build setup (`dev/docker/`), and the standalone Wails + Stage 0 MicroVM AppImage builder (`dev/appimage/`).
  - **Keep AppImage UI screenshots in sync**: Whenever you change the AppImage Builder GUI (`dev/appimage/gui/frontend/dist/`), recapture and visually verify the affected screenshots under `dev/appimage/screenshots/` (and update the `## Screenshots` section in `dev/appimage/README.md` if tabs or views are added/removed).
- `pubkeys/` — Public GPG and SecureBoot keys.
- **Gitignored / host-state directories (NEVER commit, expose, or modify secrets/build outputs here)**:
  - `private/` — Local private signing keys repo (GPG, SecureBoot). Never read, print, copy, or commit anything under `private/`.
  - `out/`, `ostree/`, `locks/`, `logs/`, `conf/*.conf.d/*.conf` — Local build artifacts, OSTree repos, lock files, logs, and local config overrides.
  - **Keep `.gitignore` and `dev/appimage/Dockerfile.dockerignore` in sync**: Whenever you add or change an entry in any `.gitignore` file in the repo (e.g. `.gitignore`, `vector/.gitignore`, `build/seeders/*/portage/.gitignore`), update `dev/appimage/Dockerfile.dockerignore` to match so `COPY .` in `dev/appimage/Dockerfile` never leaks secrets, local overrides, or host build artifacts into the AppImage (enforced by `dev/appimage/build_test.bats`).

## 2. Go Toolchain & Language Compatibility

- `go.mod` and `.github/workflows/release-vendor.yml` pin **`go 1.27.0`**.
- Even if the local host runs a newer Go compiler, **never** use language features or stdlib APIs introduced after the Go version pinned in `go.mod` (`go 1.27.0`), which fail `go vet` / builds targeting `go 1.27.0`.
- Keep dependencies minimal (`go.mod` currently depends only on `golang.org/x/sys`). Do not add third-party dependencies without explicit user approval.

## 3. matrixOS Go Architecture & Invariants

### Configuration (`vector/lib/config`)
- `IniConfig` loads base config + optional `ParentConfig` + `*.conf.d/*.conf`, storing per-key value history (`map[string][]string`) and expanding relative paths against `matrixOS.Root`, `matrixOS.DefaultRoot`, `matrixOS.ConfRoot`, `matrixOS.ArtifactsRoot`, and `matrixOS.PrivateGitRepoPath`.
- **`IniConfig.GetBool` vs `MockConfig.GetBool` quirk**: `IniConfig.GetBool(k)` checks `GetItem(k) == "true"`, whereas `MockConfig.GetBool(k)` reads `m.Bools[k]` (separate from `m.Items[k]`). Before switching any caller between `GetItem(k) == "true"` and `GetBool(k)`, audit all tests using `MockConfig` so mock fixtures populate the matching field.
- Always isolate per-worker configuration overrides by calling `cfg.Clone()` + `AddOverlay(...)` rather than mutating a shared `IConfig`.

### Parallelism, Worker Isolation & Shared Resources
- **Per-worker instances**: Parallel stages (`seeder`, `releaser`, `imager`) run multiple goroutines concurrently. Never share mutable `*ostree.Ostree`, `*filesystems.Fsenc`, `*imager.Imager`, `*releaser.Releaser`, or `*seeder.Seeder` state across workers without explicit synchronization; construct isolated per-worker instances (`ostree.NewOstree`, cloned config, per-worker buffered writers).
- **Shared host/repo serialization**:
  - **GPG keyring/agent**: `ostree.gpgKeyIDLocked`, `ostree.GpgSignFile`, and `ostree.PatchGpgHomeDir` mutate shared GPG home dirs (`gpg-agent.conf`, keyrings) and must stay serialized under `ostree.gpgMu`.
  - **OSTree repository mutations**: Concurrent `ostree` repo operations (`InitRepo`, `MaybeInitializeRemote`, `Commit`, `Prune`, `GenerateStaticDelta`, `UpdateSummary`) targeting the same `repoDir` must be serialized per canonical repo path via `ostree.LockRepo` to avoid lock contention, TOCTOU races, and summary corruption.
  - **Offline LUKS2 encryption**: In `ModeCreateImageFile` (used by `ParallelImage` and `vector build image` without device flags), rootfs encryption shrinks the plaintext btrfs image via `mkfs.btrfs --shrink` (`compactLuksContainerSize`) and runs offline `cryptsetup reencrypt --encrypt` on a 4 KiB-aligned container file (`alignedLuksContainerSize`), leaving the remainder of partition 3 as sparse zeros so `systemd-growfs-root.service` expands it on first boot with no host `/dev/mapper/` devices. Guest kernel boot args use `rd.luks.uuid=<UUID>` (`imager/bootloader.go`).
  - **Signal handling**: `commands.SignalGuard` coordinates nested guards via a process-wide LIFO stack (`activeGuards`, serialized with per-guard `cleanupMu`) so inner guards (e.g. `all` calling `seeds`/`releases`/`images`) never clobber outer signal handlers or leak cleanups. Preserve `Disarm()` no-op semantics on unarmed guards.
  - **Cgroup v2 worker pools**: `cgroups.WorkerPool` enforces memory + CPU (`cpuset` or `cpu.max`) isolation for parallel seeders via `clone3(CLONE_INTO_CGROUP)` (`AcquireSysProcAttr`). Parent cgroup directories must be unique per pool instance within a process, and `Close()` must synchronize cleanly against concurrent `BoostWorker`/`UnboostWorker`/`AcquireSysProcAttr`.

### Safety, Testing & Dependency Injection Conventions
- **Lean, contained design — no overengineering**: Keep code, scripts, configs, and architecture minimal, direct, and easy to read. Do not introduce speculative knobs/env vars, redundant config or abstraction layers, duplicated checks across scripts, or brittle custom policy/allowlist files where standard OS or distro mechanisms suffice.
- **Zero bloat — reuse existing codebase packages**: Before writing new helpers (filesystem, mountinfo, file copy, size parsing, INI/config loading, seeder/flavor discovery, locking, or shell utilities), check `vector/lib/...` and `build/seeders/lib/...` and reuse (or export/promote into the shared library) existing implementations instead of duplicating them.
- **Never execute binaries from inside a target chroot/rootfs**: Host-side code (`vector` QA/validation, releaser service/hook code, `release/hooks/`, `image/`) must **never** invoke binaries stored inside a target chroot (`chroot <dir> <bin>`, `ChrootOutput`) because host and chroot may have incompatible ABIs (different glibc/kernel versions or cross-architecture builds). Always inspect or mutate target filesystems from the host using host tools (`modinfo <path>`, `systemctl --root=<dir>`, `glib-compile-schemas <dir>`, direct file/header reads, `statInRoot`). The only permitted chroot executions are Gentoo Portage itself (`build/seeders` `chroot.sh`/`poster.sh`, `releaser` `PostCleanShrink` `emerge --depclean`) and interactive `vector dev enter`.
- **Small, focused functions**: Keep functions short, single-purpose, and easy to scan (target ~15–40 lines). Break multi-step logic into small helpers and share common setup/lookup tables instead of writing long, monolithic functions or duplicating boilerplate.
- **Rootfs safety**: Always guard destructive operations (`rm -rf`, mounts, chroot staging) with `filesystems.CheckDirIsRoot` or path validation so an empty/misconfigured path can never target `/`.
- **Command execution**: Inject `runner.Func` / `runner.ChrootRunFunc` (defaulting to `runner.Run` / `runner.ChrootRun`) instead of hardcoding `exec.Command` directly in library packages, so unit tests can mock subprocesses without root or external binaries.
- **Output writers**: Route library output through injected `io.Writer`s (`stdout`/`stderr`, synchronized for concurrent use) rather than writing directly to `os.Stdout`/`os.Stderr`, so parallel workers can buffer and prefix logs cleanly and commands can mirror output to log files.
- **Interface conformance**: Keep compile-time interface assertions (`var _ IFoo = (*Foo)(nil)` and mock checks) on library implementations and mocks.
- **Lifecycle cleanups in commands**: Unit tests may invoke internal command methods (e.g. `EnterCommand.run()`) directly without going through `RunWithGuard`; verify test call paths before removing local `defer Cleanup()` calls.
- **Upgrade ESP rollback safety**: Keep `--update-bootloader` opt-in in `vector upgrade`; normal upgrades may warn on outdated ESP bootloader binaries but must not silently mutate the ESP.

## 4. Shell, Systemd & BATS Conventions

- All bash scripts (`build/`, `release/`, `image/`, `vector/tests/`, `dev/`) must use `set -eu` and quote variable expansions (`"${var}"`).
  - Prefer `if [[ cond ]]; then ...; fi` over `[[ cond ]] && ...` (which exits `1` when false under `set -e`).
  - Always terminate options with `--` (or `--unit="${unit}"`) before dynamic unit/file arguments to `systemctl`/`journalctl` — real systemd units such as `-.mount` begin with `-`.
  - Never write predictable `/tmp/*.log` filenames as `root`; stream directly to stdout or use `mktemp`.
- **Systemd service ordering**: `power-profiles-daemon.service` orders itself `After=multi-user.target`. Any service installed under `multi-user.target.wants` that declares `After=power-profiles-daemon.service` must also set `After=multi-user.target`, otherwise systemd breaks the ordering cycle by deleting the job and can report `State: degraded` even with `Failed: 0 units`.
- `build/init/init.sh` runs as PID 1 inside `unshare` namespaces, mounts pristine `tmpfs` `/sys` and synthetic `tmpfs` `/dev` (with `newinstance` `devpts` and `/dev/shm`), and bind-mounts host caches (`SEEDER_DISTFILES_DIR`, `SEEDER_BINPKGS_DIR`, `SEEDER_PRIVATE_GIT_REPO_PATH`) with `--make-private` before `exec`ing into the target chroot script. Keep its env var contract in sync with `vector/lib/runner/` and `vector/lib/{seeder,releaser}/`.
- Shell tests use BATS (`*_test.bats` under `build/`, `vector/`, and `dev/`) and are discovered and executed by `./dev/test.sh`.

## 5. Never Rely on the User to Catch Your Bugs

Do not treat the user as a second-pass reviewer for correctness, deadlocks, or missing edge cases. Perform a full adversarial self-audit of your own diff **before** reporting completion.

Every completed code change or commit **must** go through an **iterative, fresh antagonistic, security-aware, anti-overengineering, debloat, and soundness review** cycle — never skip this step when finishing changes:
1. Review the full diff and all new files adversarially (using fresh independent review passes on non-trivial changes) for security flaws, privilege/path/shell hazards, host-side execution of target chroot binaries (P0/P1 violation), concurrency/lifecycle bugs, overengineering (speculative knobs, extra indirection/config layers, duplicated checks, brittle custom allowlists, unnecessary code or abstraction), unnecessary bloat/duplication, and soundness gaps.
2. Classify findings by severity (`P0`, `P1`, `P2`, ...).
3. Fix all flagged `P0` and `P1` issues (including cutting overengineering and unnecessary bloat flagged as `P1`), re-run all required verification checks, and **always run a fresh follow-up review pass on the updated diff** (never stop immediately after fixing Round 1 without re-auditing). Repeat the review-fix-re-review cycle until a fresh review pass confirms **zero `P0` and zero `P1` issues remain**.

If an audit or task identifies multiple issues in scope, fix all of them (or explicitly confirm scope before stopping) rather than silently omitting harder fixes.

**Act decisively — do not ask "Want me to…?" for obvious fixes**: When the user asks to fix, improve, or de-hardcode something, or clearly implies a change (e.g., "is there a way to de-hardcode this?", "this must be nailed as UX"), implement the clear, safe, non-destructive change directly instead of stopping to ask permission. Reserve confirmation prompts strictly for genuinely ambiguous design forks or destructive/irreversible actions (`git push`, wiping data, adding third-party dependencies).

Before claiming any repo/file state or recommending remaining follow-up actions at wrap-up, verify every referenced path (including sibling repos like `matrixos-overlay` or `zenpower`) directly on disk rather than inferring from earlier turns.

## 6. Reproduce-First Rule for Bugs and Race Conditions

- **Prove the bug exists before fixing it**: Write a minimal, deterministic unit test that reproduces the bug or race condition and confirm it **fails** (under `go test -race` for concurrency issues) against the unmodified code. Do not speculate or claim fixes for unverified issues.
- **Keep the reproducer as a regression test**: After applying the fix, re-run the test (e.g. `go test -race -count=3`) to confirm it reliably passes.

## 7. Mandatory Pre-Completion Self-Audit Checklist

Before declaring any change done or committing it, review your own diff line by line for:

1. **Lock ordering & re-entrancy (deadlock check)**:
   - Trace every lock acquisition (`sync.Mutex`, `sync.RWMutex`, per-resource locks) across all callers and callees.
   - Verify no lock can be re-entered on the same goroutine and no two locks can be acquired in opposite orders.
   - Ensure mutexes are never held across arbitrary user callbacks or blocking I/O unless explicitly required and verified cycle-free.
2. **Channel / pipe backpressure & goroutine lifecycle**:
   - Never feed an OS pipe (`cmd.StdoutPipe()`, `io.Pipe()`, etc.) into a bounded channel whose consumer can stop reading early (e.g. on timeout or before `cmd.Wait()`). Ensure readers drain continuously and goroutines always terminate without leaking.
3. **Subtle behavioral & OS-level regressions**:
   - **File permissions**: Replacing `os.Create` (`0666 &^ umask`) with `os.CreateTemp` silently changes permissions to `0600`. Always preserve or explicitly set file modes before atomic rename.
   - **Call-site assumptions**: Grep all callers of any modified helper before changing signatures, return semantics, error messages, or side effects.
   - **Edge cases**: Check nil receivers/options, empty slices/maps, zero/negative timeouts, `Parallelism <= 0`, idempotent `Close()`/`Disarm()`/`Cleanup()`, and LIFO `defer` ordering (e.g. flush writers before closing log files; cancel contexts before waiting on child processes).
4. **Function size, formatting & static checks**:
   - Check that no newly added or modified function grew unnecessarily long or monolithic; decompose multi-phase blocks into small, single-purpose helpers.
   - Run `gofmt -l vector/` (must be empty on all modified files; keep formatting clean).
   - Run `go vet ./vector/...` (must report zero warnings, including `copylocks`).
5. **Anti-overengineering & leanness check**:
   - Delete speculative options, indirection variables, duplicated checks, and boilerplate that do not earn their keep.
   - Verify no new helper duplicates functionality already present in `vector/lib/...` or `build/seeders/lib/...`.
   - Verify no host-side code executes binaries from inside a target chroot/rootfs.
   - Verify every new file, helper, and config key is strictly required by the task.

## 8. Required Verification Commands & Known Test Caveats

Run all applicable checks after your final edit:

```bash
go build ./vector/...
go vet ./vector/...
gofmt -l vector/
go test -race ./vector/...
./dev/test.sh
```

For concurrency or race fixes, stress-test the affected packages with `-count=3` (or higher):

```bash
go test -race -count=3 ./vector/<pkg>
```

**Known host-environment test caveats:**
- Root-only tests (such as loop/mount integration tests) skip automatically when `os.Getuid() != 0`.
- Report exact test outcomes transparently, including any pre-existing host-environment failures (never hide or gloss over failures).

## 9. Git & Commit Hygiene

- Keep commits small, focused, and logically stacked (one concern per commit) with commit messages explaining *why*, not just *what*.
- Do **not** run `git push` or rewrite published history unless explicitly instructed by the user.
