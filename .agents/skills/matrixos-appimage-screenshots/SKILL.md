---
name: matrixos-appimage-screenshots
description: >-
  How to recapture and visually verify matrixOS Builder AppImage GUI screenshots
  under dev/appimage/screenshots/ using dev/appimage/screenshots.sh (Xvfb + xdotool +
  scrot, native or cached Docker helper). Use this skill whenever
  dev/appimage/gui/frontend/dist/ changes or the user asks to recapture, refresh, or
  update AppImage screenshots.
---

# matrixOS AppImage GUI Screenshots

Use [dev/appimage/screenshots.sh](../../../dev/appimage/screenshots.sh) to capture screenshots deterministically without writing ad-hoc Docker/Xvfb commands. It shares the cached `matrixos-appimage-ui-test:trixie` helper image and window/tab coordinates with `dev/appimage/test.sh` via [dev/appimage/ui_test_lib.sh](../../../dev/appimage/ui_test_lib.sh).

## Step 1: Pre-Flight

If `dev/appimage/gui/frontend/dist/` or GUI Go code changed since the last AppImage build, rebuild first:

```bash
./dev/appimage/build.sh
```

Default artifact path: `out/appimage/matrixOS-Builder-x86_64.AppImage`.

## Step 2: Capture Screenshots

Capture all 5 canonical shots (`build-dark`, `build-light`, `boot-test`, `flash-usb`, `cleanup`):

```bash
./dev/appimage/screenshots.sh
```

Or recapture only affected shots with `--only=<csv>`:

```bash
./dev/appimage/screenshots.sh --only=build-dark,build-light
./dev/appimage/screenshots.sh --only=boot-test
```

Useful flags:
- `--appimage=<path>` — capture from a non-default AppImage path.
- `--output-dir=<dir>` — write PNGs to a custom directory.
- `--rebuild-ui-image` — force rebuild of the cached `matrixos-appimage-ui-test:trixie` Docker image.

When running in a sandboxed environment, allow access to the Docker daemon socket if using the Docker fallback.

## Step 3: Visually Verify Captured PNGs

Inspect **every** recaptured PNG under `dev/appimage/screenshots/` with `read_file`:
- Confirm dark mode (`build-dark.png`, `boot-test.png`, `flash-usb.png`, `cleanup.png`) and light mode (`build-light.png`) rendered with proper contrast.
- Check for clipped labels, overlapping controls, or broken layout.

## Step 4: Keep Docs & Layout Constants in Sync

If tabs or views were added, renamed, or removed:
1. Update `UI_TAB_*` (and `UI_WIN_*` if needed) in [dev/appimage/ui_test_lib.sh](../../../dev/appimage/ui_test_lib.sh).
2. Update the shot list / tab handlers in [dev/appimage/screenshots.sh](../../../dev/appimage/screenshots.sh) and smoke-test navigation in [dev/appimage/test.sh](../../../dev/appimage/test.sh).
3. Update `## Screenshots` in [dev/appimage/README.md](../../../dev/appimage/README.md).

## Step 5: Verify Runtime Warnings

Run the UI loading smoke test (zero GTK markup/critical or JSC signal warnings):

```bash
./dev/appimage/test.sh --ui
```
