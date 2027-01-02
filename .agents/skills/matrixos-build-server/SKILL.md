---
name: matrixos-build-server
description: >-
  Run unattended or scheduled matrixOS build servers: vector build all
  --on-build-server, locks/logs, mail alerts (msmtp/mutt in Docker), janitor
  retention, OSTree static deltas and GC window, and CDN pushing. Use when
  setting up cron/systemd-timer builds, CI, or troubleshooting build-server runs.
---

# matrixOS Build Server Operations

## 1. Unattended Full Pipeline

```bash
./vector/vector build all \
  --on-build-server \
  --build-id weekly \
  --build-name "matrixOS weekly" \
  --cdn-pusher ./dev/cdn_pusher.example.sh \
  [--only-seeders 00-bedrock,20-gnome] \
  [--only-variants my-variant] \
  [--skip-variants other-variant] \
  [--force | --force-seeds | --resume] \
  [--force-release] [--force-images | --skip-images] \
  [--disable-janitor] \
  [--disable-send-mail] [--mail-user ops@example.com]
```

Via `dev/build.sh` wrapper (non-interactive):
```bash
MATRIXOS_SKIP_BUILD_WARNING=1 MATRIXOS_ENABLE_SEND_MAIL=1 \
  ./dev/build.sh all --cdn-pusher ./dev/cdn_pusher.example.sh
```

Locks and logs are scoped by `--build-id`:
- Locks: `locks/<buildID>-builder/`
- Logs: `logs/<buildID>-builder/`

## 2. Retention, Deltas & Cadence (`conf/matrixos.conf`)

- `Seeder.SeedsVersioningCadence`: `daily`, `subdaily` (`YYYYMMDD.NN`), `weekly` (default), or `monthly` — controls when fresh seed chroots are started (override per run via `SEEDER_DATE_CADENCE=<value>`; on the same day, `subdaily` prioritizes `YYYYMMDD.NN` while other cadences prioritize `YYYYMMDD`).
- `Releaser.GenerateStaticDeltas`: `true` generates incremental OSTree static deltas for fast client upgrades.
- `Ostree.KeepObjectsYoungerThan`: `2 months` (default rollback retention window before GC).
- Janitor cleaners (`[DownloadsCleaner]`, `[LogsCleaner]`, `[ImagesCleaner]`, `[SeedsCleaner]`): toggle `DryRun=true|false` and `MinAmountOfImages` / `MinAmountOfSeeds` (default `2`).

## 3. Docker Build Server Mail (`mutt` / `msmtp`)

When running in `dev/docker/`, attach a host mail config via `MATRIXOS_DOCKER_COMPOSE_EXTRA`:
- Mount `/etc/msmtprc` **readable by the unprivileged `builder` user** (the container runs non-setgid `msmtp` with `DAC_OVERRIDE` dropped, so `0600 root:root` fails silently).
- Always pass an explicit `--mail-user user@domain.tld` — bare `root` expands to `root@<container-id>` in `mutt`.

## 4. Publishing to Cloudflare R2

Pair `--cdn-pusher ./dev/cdn_pusher.example.sh` with the one-time setup in the `matrixos-cloudflare-r2` skill (`dev/setup-r2.sh`). Routine pushes run incremental `-cnewer` uploads with `--no-traverse`; full GC sync runs every 30 days (`MATRIXOS_R2_FULL_SYNC=1` forces GC, `0` forces incremental).
