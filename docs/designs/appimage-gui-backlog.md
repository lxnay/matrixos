# matrixOS Builder AppImage GUI Backlog

Tickable checklist of GUI pipeline gaps and planned improvements.

## Done

- [x] **#1 — `Images only` remote OSTree pull & ref filtering** (`2cad13c`): Toggle between Local workspace OSTree and Remote OSTree pull, enable flavor/variant chips in `Images only`, pass `--only-releases`, and support `--include-full-branches`.
- [x] **#3 — Clean graceful `Stop` preserving `Resume seeders`** (`9b2b906`, `bee118f`): First Stop writes `stop-requested` so Stage 0 sends `SIGTERM` to `vector`, allowing `syncfs()` + `seeder.nosync_dirty_*` cleanup + clean `/workspace` unmount; second click (**Force Stop**) or grace timeout terminates QEMU immediately.
- [x] **#5 — Session persistence & lossless Load/Save Config** (`4172750`): Auto-save session preferences (`0600`, stripping `EncryptionKey`), preserve unknown INI sections/keys across `LoadConfig` → `RenderDropInConf` / `SaveConfig`, and persist all `Boot & Test` options.
- [x] **Sync `dev/appimage/README.md` for `#1`, `#3`, `#5`, and new GUI features**: Updated feature bullets covering all implemented backlog items.
- [x] **GUI `vector flash` support** (`f513b0d`, `c505383`): Collapsed **Install to Disk / Dual-Boot (`vector flash`)** section in the Flash tab using canonical flags (`--install-device`, `--{efi,boot,root}-device-path`, `--ref`, `--ostree-repo`, `--custom-dir`, `--dry-run`), **Dry Run Preview**, and **Launch in Terminal** (reusing `LaunchTerminal`).
- [x] **#2 — OSTree mirror/delta & read-only inspect controls** (`f513b0d`, `c505383`): Collapsed **OSTree Mirror & Deltas** section inside `Repository & Keys` exposing `Ostree.RemoteUrl`, `Releaser.GenerateStaticDeltas`, and read-only **Inspect Local OSTree** (`ostree refs`). *(Stage 0 `rclone` bundling intentionally omitted to avoid bloat.)*
- [x] **#4 — Interactive serial console input in `Boot & Test`** (`c505383`): Wires `cmd.StdinPipe()` on serial-mode VMs with `App.SendTestVMInput` and a compact input bar (**Send**, **Ctrl-C**, Enter/paste) shown only when a serial VM is running.
- [x] **#6 — Custom profile skeleton & external editor (`xdg-open`)** (`f513b0d`, `c505383`): **Create Skeleton** (`O_CREAT|O_EXCL`, never overwrites), **Open Folder**, **Edit `profile.conf`**, and **Edit `flatpaks.txt`** buttons inside `Personal Image Tweaks`.
- [x] **#8 — Live build progress & stage indicator** (`c505383`): Compact 1-line `Seeds → Releases → Images` status bar with active flavor detail parsed from log lines via `ParseBuildProgressLine` (`build:progress` events).
- [x] **#9 — Search/find & error jump in console logs** (`c505383`): Shared `attachConsoleSearch` helper wired to all 4 consoles (`terminal`, `boot-terminal`, `flash-terminal`, `clean-terminal`) with `Ctrl+F`, match count, Prev/Next, and **Err** jump.
- [x] **#11 — Resource & disk pre-flight guardrails** (`2ed2e5a`, `c505383`): Non-blocking low-disk-space warnings using canonical `filesystems.AvailableBytes` and `LoadWorkspaceSpaceCache`.
- [x] **#12 — Multi-image / SHA-256 & GPG verification UX** (`2ed2e5a`, `c505383`): **Verify** button in Flash tab backed by canonical `filesystems.VerifySha256` and isolated temp-homedir `gpg --verify` against repo `pubkeys/`.
- [x] **#13 — Key generation & public SecureBoot cert export** (`f513b0d`, `c505383`): **Generate Keys…** terminal launcher (`private/make.sh` or bootstrap guide) and public-only **Export MOK/KEK Certs…** using `config.RebasePrivateRepoPath` (refusing `.key` and `PRIVATE KEY` headers).
- [x] **#14 — Post-build desktop notifications** (`c505383`): Best-effort `notify-send` alert on Build, Flash, and Convert completion when the window is unfocused.
- [x] **#15 — Reproducible config sharing**: **Share Config** button in the topbar copies a sanitized INI profile via `RenderSanitizedConfig` (sharing `renderPortableConfig` with `SaveConfig`/`SaveSessionConfig`), redacting `EncryptionKey`, URL credentials, host-specific paths, and sensitive `ExtraSections` keys.
- [x] **Agent Skill static lint & AGENTS.md sync rule** (`3aad3ca`): `dev/skills_test.bats` (run by `./dev/test.sh`), Hard Rule 9 in `AGENTS.md`, and on-demand agent-as-judge procedure in `.agents/references/review-and-verification.md`.

## Deferred

- [ ] **Automated Agent Skill Judge Harness (microVM, standalone)**: Self-contained, forkable directory (extractable to its own repo for reuse across projects) that runs performer + judge skill evaluations inside a clean, ephemeral microVM with only the agent CLIs wired, repo checked out, and API keys or a host-to-microVM TCP pipe — eliminating host side effects. *(Static lint `dev/skills_test.bats`, `AGENTS.md` Rule 9, and the on-demand rubric in `.agents/references/review-and-verification.md` remain in place.)*

## Dropped

- [x] ~~**#7 — Headless / GUI parity for `Boot & Test` & `Flash USB`**~~ *(dropped 2027-01-01: not useful)*
- [x] ~~**#10 — Variant management in GUI**~~ *(dropped 2027-01-01: too complicated for the GUI)*
