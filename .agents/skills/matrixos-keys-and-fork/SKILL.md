---
name: matrixos-keys-and-fork
description: >-
  Set up a personal matrixOS fork and signing keys (private/ GPG + SecureBoot
  keys, pubkeys/ostree-gpg/, conf/matrixos.conf overrides, Portage SecureBoot
  settings, and ESP MOK/KEK enrollment). Use when a user wants to fork
  matrixOS, generate or rotate their own signing keys, configure SecureBoot, or
  troubleshoot CheckSecureBoot or private/ key-isolation issues.
---

# matrixOS Keys & Fork Setup

> **Secret handling rule:** Never read, print, copy, or commit anything under `private/`. It is gitignored and holds private signing keys.

## 1. Fork Configuration (`conf/matrixos.conf` or `conf/matrixos.conf.d/*.conf`)

Keep local overrides in a gitignored drop-in (`conf/matrixos.conf.d/10-fork.conf`) or edit `conf/matrixos.conf` directly in your fork:

| Key | Purpose |
| --- | --- |
| `matrixOS.OsName` / `FancyOsName` | Lowercase technical ID (branch prefixes, paths) and display name |
| `matrixOS.GitRepo` | Your matrixOS fork URL (cloned inside chroots during seeding) |
| `matrixOS.OverlayGitRepo` | Custom Portage overlay git URL |
| `matrixOS.PrivateGitRepoPath` | Local path to your private keys git repo (default `private/`) |
| `Ostree.RemoteUrl` | Your published OSTree mirror URL (use `matrixos-cloudflare-r2` to provision) |
| `Ostree.Gpg` | Enable/disable OSTree commit & image GPG signing (`true`/`false`) |
| `Ostree.GpgOfficialPublicKey` | Public GPG key shipped to clients (`pubkeys/ostree-gpg/...`) |
| `Ostree.GpgPrivateKey` / `GpgPublicKey` | Paths inside `PrivateGitRepoPath` for signing |
| `Seeder.SecureBootPrivateKey` / `SecureBootPublicKey` / `SecureBootKekPublicKey` | Paths inside `PrivateGitRepoPath` (`secureboot/keys/db/db.{key,pem}`, `KEK/KEK.pem`) |

Verify resolved settings anytime:
```bash
./vector/vector cfg get matrixOS.GitRepo Ostree.RemoteUrl Ostree.Gpg
```

## 2. Bootstrap `private/`

`private/` **must be a git repository** containing the generated keys and a `.built` marker:
```bash
git clone https://github.com/lxnay/matrixos-private-example.git private
cd private && ./make.sh
```

Never commit `private/` to your main repo. To publish your own OS, export only your **public** OSTree GPG key into `pubkeys/ostree-gpg/` and update `Ostree.GpgOfficialPublicKey` (and keep `private/` backed up securely offline).

## 3. Portage SecureBoot Signing

Seeder `make.conf` files under `build/seeders/*/portage/make.conf` sign kernel modules and boot binaries with the bind-mounted keys inside the chroot:
- Private key: `/etc/matrixos-private/secureboot/keys/db/db.key`
- Public cert: `/etc/matrixos-private/secureboot/keys/db/db.pem`

During image creation, public certs are installed to the ESP (`matrixos-secureboot-cert.pem`, `matrixos-secureboot-mok.der`, `matrixos-secureboot-kek.pem`, `matrixos-secureboot-kek.der`) for BIOS `db` or Shim MOK Manager enrollment.

## 4. Gotchas & QA Checks

- **Uncommitted changes in chroots**: Even with `Seeder.UseLocalGitRepoInsideChroot=true`, seeding runs `git clone` against your repo — **uncommitted edits are ignored** until committed.
- **SecureBoot verification**: `vector/lib/validation/qa.go` (`CheckSecureBoot`) checks `usb-storage.ko` `sig_key` against `SecureBootPublicKey`. Mismatched keys after rotating `private/` require rebuilding kernel/modules.
- **Leaking buckets check**: Release hooks call `release_common.check_leaking_buckets` (`release/hooks/matrixos/amd64/common.sh`) to catch unintended files before committing to OSTree.
- **AppImage isolation**: Leaving **Private Keys Dir** empty in matrixOS Builder keeps unsigned builds' `binpkgs` isolated inside `workspace.img` so unsigned packages never pollute shared signed caches.
