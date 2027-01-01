# matrixOS Builder AppImage GUI Backlog

Tickable checklist of GUI pipeline gaps and planned improvements.

## Done

- [x] **#1 — `Images only` remote OSTree pull & ref filtering**: Toggle between Local workspace OSTree and Remote OSTree pull, enable flavor/variant chips in `Images only`, pass `--only-releases`, and support `--include-full-branches`. *(Follow-up: sync `dev/appimage/README.md` with `#1`/`#3`/`#5` and queued items.)*
- [x] **#3 — Clean graceful `Stop` preserving `Resume seeders`**: First Stop writes `stop-requested` so Stage 0 sends `SIGTERM` to `vector`, allowing `syncfs()` + `seeder.nosync_dirty_*` cleanup + clean `/workspace` unmount; second click (**Force Stop**) or grace timeout terminates QEMU immediately.
- [x] **#5 — Session persistence & lossless Load/Save Config**: Auto-save session preferences (`0600`, stripping `EncryptionKey`), preserve unknown INI sections/keys across `LoadConfig` → `RenderDropInConf` / `SaveConfig`, and persist all `Boot & Test` options.

## Queued Next (Triaged 2027-01-01)

- [ ] **Sync `dev/appimage/README.md` for `#1` (and `#3`/`#5`)**: Document the already-implemented `#1` (`Images only` remote OSTree pull & ref filtering), `#3`, and `#5` behavior in `dev/appimage/README.md`.
- [ ] **GUI `vector flash` support**: Direct OS installation to an internal disk or dual-boot ESP (`vector flash` / `vector build image --install-device` + `--{efi,boot,root}-device-path` + `--custom-dir` + `--dry-run` preview + non-USB safety confirmation), complementing the existing raw `.img` USB flasher.
- [ ] **#2 — OSTree export / publish / remote controls** *(only if it does not clutter the GUI)*: Expose `Ostree.RemoteUrl`, `--release-stage=dev|prod`, and `Releaser.GenerateStaticDeltas`; add read-only `Inspect OSTree` (`ostree refs` + commit timestamps) and `Export OSTree Repo` (copy/hardlink `/workspace/matrixos/ostree/repo` to host); optionally bundle `rclone` in Stage 0 with a read-only 9p mount of `~/.config/matrixos/r2.env` for direct `--cdn-pusher`.
- [ ] **#4 — Interactive serial console input in `Boot & Test`**: Wire stdin, copy/paste, and `Ctrl-C` into the embedded `Test VM Serial Console` when `Display Mode = serial`.
- [ ] **#6 — Custom profile overlay editor/preview** *(lean approach)*: Scaffold a skeleton profile if missing and open the folder, `profile.conf`, or `flatpaks.txt` in the user's external GUI editor via `xdg-open` instead of building an in-app editor.
- [ ] **#8 — Live build progress & stage indicator**: Parse active stage/phase (`seeds` → `releases` → `images` + per-flavor status) into a compact status bar above the raw log.
- [ ] **#9 — Search, filter & download in console logs** *(if easy and simple code change)*: Find-in-log and quick jump to errors across Build, Boot & Test, Flash USB, and Cleanup consoles.
- [ ] **#11 — Resource & disk pre-flight guardrails**: Warn before starting a build when host disk free space or `workspace.img` free space falls below flavor estimates.
- [ ] **#12 — Multi-image / SHA-256 verification UX**: One-click SHA-256 and GPG signature verification for exported images before flashing.
- [ ] **#13 — Key generation & SecureBoot cert export**: Guided `private/` key generation (`./make.sh`) and one-click export of MOK/KEK certs to a folder or USB drive.
- [ ] **#14 — Post-build notifications**: Desktop notification on build, flash, or convert completion when the window is unfocused.

## Deferred

- [ ] **#15 — Reproducible config sharing**: Copy/export a sanitized config (redacting `EncryptionKey` and host-specific absolute paths) for bug reports or sharing.
- [ ] **Agent Skill Evaluation Harness (deferred)**: Automated agent-performs-skill + judge-agent evaluation suite for `.agents/skills/*`.

## Dropped

- [x] ~~**#7 — Headless / GUI parity for `Boot & Test` & `Flash USB`**~~ *(dropped 2027-01-01: not useful)*
- [x] ~~**#10 — Variant management in GUI**~~ *(dropped 2027-01-01: too complicated for the GUI)*
