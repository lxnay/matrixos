# Agent Guidelines for matrixOS

matrixOS is a Gentoo-based Linux distribution using OSTree for atomic upgrades. The build pipeline runs in three stages: **Seeder -> Releaser -> Imager**, orchestrated by the Go CLI in `vector/`. See also [README.md](README.md), [build/README.md](build/README.md), and [CONTRIBUTING.md](CONTRIBUTING.md).

## Repository Layout & Boundaries

- `vector/` — Go CLI (`vector/vector.go`, `vector/commands/`, `vector/lib/`) and VM smoke-test suite (`vector/tests/`). User-facing commands: `upgrade`, `flash`, `setupOS`, `readwrite`, `jailbreak`, `branch`, `kargs`, `cfg`; build/dev commands: `build seeds|release|releases|image|images|all`, `dev enter|janitor|check|vm`. Host-side BATS tests must live in `vector/tests/`, not `vector/tests/vm-suite/` (`vector dev vm` packs `vm-suite/` wholesale into `TESTDATA`).
- `build/` — Seeder layers (`build/seeders/00-bedrock`, `10-server`, `20-gnome`, `21-cosmic`, `22-kde`), shared shell libs (`build/seeders/lib/{preppers_lib.sh,chroots_lib.sh}`), and PID-1 unshare entrypoint (`build/init/init.sh`).
- `release/` — Releaser hooks (`release/hooks/`) and service configs (`release/services/`), `OSNAME/ARCH/SEEDER_NAME.{sh,conf}`.
- `image/` — Bootloader configs (`image/boot/`), imager hooks (`image/hooks/`), and image tests (`image/tests/`).
- `conf/` — INI configs: `conf/matrixos.conf` (build/base config) and `conf/client.conf` (deployed-system overlay with `ParentConfig=matrixos.conf`), plus `*.conf.d/*.conf` overrides. Root discovery walks up from CWD for `.matrixos` (falling back to `/etc/matrixos/conf` when `config.SystemSearchPathEnabled` is true).
- `dev/` — Wrapper scripts (`dev/{install,build,test}.sh`, `dev/cdn_pusher.example.sh`), BATS tests, Docker build (`dev/docker/`), and Wails + Stage 0 AppImage builder (`dev/appimage/`).
  - **Keep AppImage UI screenshots in sync**: Whenever `dev/appimage/gui/frontend/dist/` changes, recapture and visually verify affected PNGs under `dev/appimage/screenshots/` using `./dev/appimage/screenshots.sh` (see the `matrixos-appimage-screenshots` skill), and update `## Screenshots` in `dev/appimage/README.md` if tabs/views change.
- `pubkeys/` — Public OSTree GPG keys (`pubkeys/ostree-gpg/`).
- **Gitignored / host-state (NEVER commit, expose, or modify)**:
  - `private/` — Local private signing keys repo. Never read, print, copy, or commit anything under `private/`.
  - `out/`, `ostree/`, `locks/`, `logs/`, `conf/*.conf.d/*.conf` — Local build artifacts, OSTree repos, locks, logs, and overrides.
  - **Keep `.gitignore` and `dev/appimage/Dockerfile.dockerignore` in sync** whenever any `.gitignore` changes (e.g. `vector/.gitignore`, `build/seeders/*/portage/.gitignore`) so `COPY .` in `dev/appimage/Dockerfile` never leaks secrets, local overrides, or host build artifacts into the AppImage (enforced by `dev/appimage/build_test.bats`).

## Non-Negotiable Hard Rules

1. **Single Source of Truth & Zero Duplication (`P1` blocking)**: Before adding any helper, parser, scanner, validator, config reader, path/marker check, or domain rule (in Go, Bash, or JS — including `dev/appimage/gui/` and `dev/appimage/stage0/stage0-init.sh`), grep `vector/lib/`, `vector/commands/`, `build/seeders/lib/`, and `conf/` first. Extend the canonical owner instead of reimplementing in callers. See [ownership-map.md](.agents/references/ownership-map.md).
2. **Never execute target chroot/rootfs binaries from host-side code**: Use host tools (`modinfo`, `systemctl --root=<dir>`, `glib-compile-schemas`, direct reads, `statInRoot`). Only seeder chroot phases (Gentoo Portage and desktop `dconf update` in `build/seeders`), `releaser` `PostCleanShrink`, and interactive `vector dev enter` may execute inside a chroot.
3. **Go `1.27.0` pin & minimal deps**: Do not use Go language/stdlib features newer than `go 1.27.0` (`go.mod`, `.github/workflows/release-vendor.yml`), and do not add third-party dependencies without explicit user approval.
4. **No Python in repository code, scripts, or tests (`P1` blocking)**: Do not add `.py` files or invoke `python`/`python3` in repository tooling, generators, build scripts, or tests. Use Go (within `go 1.27.0` stdlib and approved deps) or Bash with standard host utilities. Only upstream Gentoo Portage package/USE/mask/ebuild metadata under `build/seeders/` may reference Python.
5. **Lean, small functions (~15–40 lines) & idiomatic stdlib matching**: No speculative knobs, redundant abstraction layers, duplicated checks, or unnecessary files. Never hand-roll character-by-character ASCII/validation loops (e.g., `b >= 'a' && b <= 'z'`, manual byte scanners for `isAlnum`/`isHostnameChar`) when a compiled `regexp` or stdlib helper (`unicode`, `strings`, `strconv`) expresses the rule cleanly.
6. **Iterative adversarial review & reproduce-first**: Every completed change requires fresh independent antagonistic review passes (including a Duplication & SSOT audit in every pass and subagent prompt) until **zero `P0` and zero `P1`** issues remain. For bugs/races, write a failing reproducer test first and keep it as a regression test.
7. **Act decisively & verify on disk**: Implement clear, safe, non-destructive fixes directly without asking "Want me to…?". Confirm permission only for ambiguous design forks or destructive/irreversible actions (`git push`, wiping data, adding dependencies). Verify every referenced path directly on disk before reporting wrap-up state.
8. **Git hygiene**: Keep commits small, focused, and stacked with messages explaining *why*. Do **not** run `git push` or rewrite published history unless explicitly instructed by the user.
9. **Keep agent skills in sync (`P1` blocking)**: Any change to a `vector` command/flag, repo script option, config key, path, or workflow must grep `.agents/skills/` (and `README.md`'s Built-in Agent Skills table) and update every skill it affects — directly or inversely (e.g. a skill whose advice becomes wrong or incomplete). `dev/skills_test.bats` (run by `./dev/test.sh`) statically lints skills; see [review-and-verification.md](.agents/references/review-and-verification.md#agent-skill-sync--evaluation) for the on-demand agent-as-judge evaluation. **Do not wire `dev/skill-eval/` into `./dev/test.sh` or routine test runs**: live `skill-eval run` consumes LLM tokens and should be run **only on-demand** when changes to code, `AGENTS.md`, or `.agents/skills/` materially impact skills (run `go -C dev/skill-eval test -race ./...` only when editing `dev/skill-eval/` itself).

## Reference Guides (Read Before Editing Each Area)

| Area | Reference |
| --- | --- |
| Canonical ownership map, search-first gate & SSOT rules | [ownership-map.md](.agents/references/ownership-map.md) |
| Go config quirks, parallelism/locking, LUKS2, SignalGuard, cgroups, DI & safety | [go-architecture.md](.agents/references/go-architecture.md) |
| Bash `set -eu`, systemd ordering, `build/init/init.sh` contract & BATS | [shell-systemd-bats.md](.agents/references/shell-systemd-bats.md) |
| Adversarial review cycle, pre-completion checklist, reproduce-first & test caveats | [review-and-verification.md](.agents/references/review-and-verification.md) |

## Required Verification Commands

Run all applicable checks after your final edit (add `-count=3` on concurrency fixes):

```bash
go build ./vector/...
go vet ./vector/...
gofmt -l vector/ dev/docker/ dev/appimage/stage0/
go test -race ./vector/...
./dev/test.sh
```

- `./dev/test.sh` runs Go tests for `vector/`, `dev/docker/`, `dev/appimage/stage0/`, and `dev/appimage/gui/`, BATS shell tests, and AppImage live tests automatically when `out/appimage/matrixOS-Builder-x86_64.AppImage` exists (pass `--no-live` to skip or `--live` to require them). (`dev/skill-eval/` is intentionally excluded from `./dev/test.sh`; run it on-demand per Rule 9.)
- When `dev/appimage/gui/` or `dev/appimage/packaging/` changes: also run `go -C dev/appimage/gui vet -tags "desktop,production,webkit2_41" ./...` and `go -C dev/appimage/gui test -race ./...`, rebuild (`./dev/appimage/build.sh`), and run `./dev/appimage/test.sh --ui` (or `./dev/test.sh`) — zero GTK markup/critical warnings and zero JSC signal-override warnings.
- When `dev/appimage/stage0/` or Stage 0 integration changes: rebuild (`./dev/appimage/build.sh`) and run `./dev/appimage/test.sh --live` (or `./dev/test.sh --live`).
