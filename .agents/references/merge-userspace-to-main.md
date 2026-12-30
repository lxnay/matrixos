# Merge Checklist: `userspace` → `main`

Read and follow this checklist when merging the `userspace` branch into `main`. Delete this file and its row in [AGENTS.md](../../AGENTS.md) once the merge is complete.

## 1. Pre-Merge Checks

- Ensure the working tree is clean (`git status`).
- Fetch latest refs and inspect commits on `main` not in `userspace`:
  ```bash
  git fetch origin main
  git log --oneline userspace..origin/main
  ```
- Confirm whether `origin/main` has moved past `3232e51`. Review any commits **newer** than `3232e51` individually before resolving conflicts against them.

## 2. Known Duplicate Commits on `main` (`df2d260..3232e51`)

These 7 commits already exist in `userspace` under different hashes:

- `df2d260` — `build/seeders: update gui-apps/foot to gui-terms/foot`
- `5717309` — `seeder: add exponential backoff to retry helper`
- `40e8ab1` — `seeder,commands: retry Gentoo GPG WKD import and fall back to cached keys`
- `5c1f7b2` — `vector/lib/seeder: fall back to hkps://keys.gentoo.org when WKD fails`
- `619d28f` — `vector/lib/seeder: fetch pinned Gentoo release key via --recv-keys with WKD fallback`
- `bec3a44` — `build/seeders/20-gnome: run dconf update inside chroot phase`
- `3232e51` — `build/seeders: share chroots_lib.update_dconf and wire 21-cosmic`

If merging produces conflicts in `build/seeders/` or `vector/lib/seeder/worker.go` originating only from these 7 commits, keeping `userspace`'s versions is safe (everything from `main` is already included).

## 3. Documentation & Reference Updates

- Update `- **Branch:** \`userspace\`` → `- **Branch:** \`main\`` in [docs/designs/rootless-build.md](../../docs/designs/rootless-build.md) (line 4).
- Scan for any other stray branch references:
  ```bash
  grep -rn "userspace" README.md docs/ .github/ dev/ build/ conf/
  ```
  Note: `GIT_BRANCH=userspace` in `dev/appimage/stage0/stage0_init_test.bats` is an intentional test fixture for custom branch handling — leave it as-is.
- Delete `.agents/references/merge-userspace-to-main.md` and remove its row from the `Reference Guides` table in [AGENTS.md](../../AGENTS.md).

## 4. GitHub Actions, AppImage & Related Checks

- `.github/workflows/release-appimage.yml` and `.github/workflows/release-vendor.yml` need no edits (both are tag/release-driven); merging enables `workflow_dispatch` on `main`.
- After the merge, remote clones inside the AppImage with **Local Repo Path** and **Git Branch** left empty will clone `main` directly with all rootless and Stage 0 features.
- Tag a new `appimage-*` release from `main` when ready to move the rolling `appimage-latest` tag/release onto `main`.
- Confirm `.gitignore` files remain in sync with `dev/appimage/Dockerfile.dockerignore` (also enforced by `dev/appimage/build_test.bats`).
- If deploying images externally, double-check that `~/repos/felicia.polsa.me` supports `.img.zst`/`.img.zstd` alongside `.img.xz` if not already updated.

## 5. Verification Before Finishing

Run all applicable checks after resolving conflicts and updating docs:

```bash
go build ./vector/...
go vet ./vector/...
gofmt -l vector/ dev/docker/ dev/appimage/stage0/
go test -race ./vector/...
./dev/test.sh
```

Do **not** run `git push` without explicit user instruction.

## Future Follow-Ups

*(Keep or move these notes somewhere persistent before deleting this file after the merge.)*

- Consider embedding **Option 2: Install from Live matrixOS** (`vector flash` / installing the running system to a target drive) into the matrixOS Builder AppImage GUI.
