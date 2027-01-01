---
name: matrixos-cloudflare-r2
description: >-
  Automate one-time Cloudflare R2 CDN setup for hosting a personal matrixOS
  OSTree repository and downloadable images using dev/setup-r2.sh and
  dev/cdn_pusher.example.sh (buckets, r2.dev or custom domains, scoped S3 keys,
  rclone install, 0600 r2.env, and gitignored 90-cdn.conf). Use when a user
  wants to publish, host, or distribute their own matrixOS builds on Cloudflare
  R2 or set up a CDN mirror.
---

# matrixOS Cloudflare R2 Setup

matrixOS publishes two static HTTP trees via `rclone` (`dev/cdn_pusher.example.sh`):
- **`<prefix>-ostree`**: OSTree `archive` repository (`objects/`, `deltas/`, `refs/`, `summary`, `summary.sig`).
- **`<prefix>-images`**: compressed disk images (`.img.zst`/`.img.xz`), checksums, `LATEST`, and `index.html`.

`dev/setup-r2.sh` automates the one-time Cloudflare setup idempotently without storing your bootstrap API token anywhere.

## 1. Ask the User Only for These Inputs

Before running `dev/setup-r2.sh`, ask the user for:
1. **Bucket prefix** (default `matrixos` → `matrixos-ostree` and `matrixos-images`; bucket names are per-account, 3–63 lowercase alphanumeric/hyphens).
2. **Public URL mode**:
   - **Quickest**: free managed `*.r2.dev` URLs (default, no domain required).
   - **Custom domain**: e.g. `ostree.example.com` and `images.example.com` (domain's zone must already live on the same Cloudflare account).
3. **Optional region hint**: `wnam`, `enam`, `weur`, `eeur`, `apac`, or `oc`.
4. **Short-lived bootstrap Cloudflare API Token** (Cloudflare Dashboard → My Profile → API Tokens → Create Custom Token):
   - Account → **Workers R2 Storage**: Edit
   - Account → **Account Settings**: Read (for auto-detecting Account ID; optional if `--account-id` is passed)
   - Account → **Account API Tokens**: Edit (to mint scoped per-bucket S3 keys; optional if creating R2 S3 keys manually and using `--reuse-s3-keys`, or **User API Tokens: Edit** when falling back to `/user/tokens`)
   - Zone → **Zone**: Read (only if attaching custom domains)
   - Set a short TTL (e.g. 1 day) and **revoke it right after setup**.

> **Secret handling rule:** Never accept the token as a CLI argument, never echo/print/log it, and never commit `r2.env` or `conf/*.conf.d/*.conf`. Have the user export `CLOUDFLARE_API_TOKEN` in their shell or write it to a temporary `0600` file passed via `--token-file <path>` (then delete the temp file).

## 2. Run the Setup Script

Preview first:
```bash
./dev/setup-r2.sh --dry-run \
  --prefix <prefix> \
  [--ostree-domain ostree.example.com --images-domain images.example.com] \
  [--location-hint weur]
```

Run live (add `--install-rclone` if `rclone` is missing — downloads and SHA256-verifies into `~/.local/bin/rclone` without root):
```bash
./dev/setup-r2.sh \
  --prefix <prefix> \
  --install-rclone \
  [--account-id <id>] \
  [--ostree-domain ostree.example.com --images-domain images.example.com] \
  [--location-hint weur] \
  [--token-file /path/to/cf-token]
```

What it creates (idempotently):
1. `<prefix>-ostree` and `<prefix>-images` R2 buckets (skips if they already exist).
2. Public access via managed `*.r2.dev` or attached custom domains.
3. Separate bucket-scoped S3 credentials (`Access Key ID = token id`, `Secret Access Key = SHA-256(token value)`).
4. `~/.config/matrixos/r2.env` (mode `0600`, atomic write, symlink-refusing) — automatically read by `dev/cdn_pusher.example.sh`.
5. Gitignored `conf/matrixos.conf.d/90-cdn.conf` setting `[Ostree] RemoteUrl=<ostree_url>`.

If the bootstrap token cannot mint API tokens (HTTP 403), have the user create R2 S3 tokens manually in **Dashboard → R2 → Manage R2 API Tokens → Object Read & Write**, populate `~/.config/matrixos/r2.env`, and re-run with `--reuse-s3-keys`.

## 3. Verify & Wire Up Pushing

```bash
# Confirm rclone S3 access to both buckets and HTTP reachability of public URLs
./dev/setup-r2.sh --verify-only

# Confirm matrixOS resolves the new OSTree mirror URL
./vector/vector cfg get Ostree.RemoteUrl
```

Push after builds:
```bash
./dev/build.sh all --cdn-pusher ./dev/cdn_pusher.example.sh
```

Or push existing artifacts standalone:
```bash
MATRIXOS_BUILT_RELEASES="matrixos/amd64/dev/gnome" MATRIXOS_BUILT_IMAGES=1 \
  ./dev/cdn_pusher.example.sh
```

`dev/cdn_pusher.example.sh` uses **incremental `-cnewer` `--no-traverse` uploads** (zero R2 bucket `LIST` operations on routine pushes), uploads `summary`/`summary.sig` **last** for atomic updates, and runs a full GC sync every 30 days (`MATRIXOS_R2_FULL_SYNC=1` forces GC; `0` forces incremental).

## 4. Post-Setup Checklist (Tell the User)

- **Revoke** the temporary bootstrap `CLOUDFLARE_API_TOKEN` (and delete any `--token-file`).
- **Signing keys**: When publishing your own mirror, generate and keep your own OSTree GPG + SecureBoot keys under `private/` and distribute your public key in `pubkeys/ostree-gpg/` (never point clients at official/throwaway keys for a custom mirror).
- **Optional Cloudflare Cache Rules** (custom domains): cache `/objects/*` and `/deltas/*` aggressively (immutable content-addressed objects), and bypass cache on `/summary` and `/summary.sig` so clients see new commits immediately.
