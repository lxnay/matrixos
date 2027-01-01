---
name: matrixos-system-admin
description: >-
  Administer a running, deployed matrixOS system: atomic upgrades, rollbacks,
  branch switching, pinning, kernel arguments, systemd-sysext overlays,
  readwrite hotfixes, client config overrides, and jailbreaking to mutable
  Gentoo. Use for day-2 operations on an installed matrixOS host.
---

# matrixOS System Administration

Most commands below require `sudo`. Run `vector <cmd> --help` for full flags.

## 1. Atomic Upgrades & Rollbacks

```bash
sudo vector upgrade --pretend              # Fetch & diff without deploying
sudo vector upgrade                        # Pull & deploy latest commit
sudo vector upgrade --update-bootloader    # Also update /efi (verifies SecureBoot sigs)
sudo vector upgrade --to <commit-hash>     # Pin/deploy a specific OSTree commit
sudo vector upgrade --force -y             # Force re-deploy non-interactively
```

To roll back a bad update, reboot and pick the previous deployment entry (`ostree:1`) in the boot menu.

## 2. Branch Management & Pinning

```bash
sudo vector branch show                                   # Currently booted deployment
sudo vector branch deployment                             # List all local deployments
sudo vector branch pin <index>                            # Keep deployment across GC/upgrades
sudo vector branch unpin <index>                          # Allow pruning
sudo vector branch remote                                 # List available remote branches
sudo vector branch local                                  # List local branches
sudo vector branch switch matrixos/amd64/dev/cosmic       # Switch desktop (reboot after)
```

## 3. Kernel Arguments & Client Config

```bash
sudo vector kargs add modprobe.blacklist=nouveau rd.driver.blacklist=nouveau
sudo vector kargs rm modprobe.blacklist=nouveau
vector cfg get Ostree.RemoteUrl Ostree.Remote
```

Local deployed-system config overrides live in `conf/client.conf.d/*.conf` (or `/etc/matrixos/conf/client.conf.d/*.conf`).

## 4. Custom Overlays (`systemd-sysext`)

Declarative image customizations placed under `/var/lib/extensions/matrixos-custom.raw` survive `vector upgrade` and `vector branch switch`. Inspect or reload live:
```bash
sudo systemd-sysext status
sudo systemd-sysext refresh
```

## 5. Mutability & Escape Hatch

- **Temporary RW (until reboot)**: `sudo vector readwrite`
- **Hotfix RW (persists across reboots until next upgrade)**: `sudo vector readwrite --permanent`
- To use `emerge`, switch to a `*-full` branch first (e.g. `matrixos/amd64/dev/gnome-full`), which includes headers, static libs, and the toolchain.
- **Permanent conversion to mutable Gentoo (one-way, irreversible)**:
  1. Switch to a `*-full` branch and reboot.
  2. Run `sudo vector jailbreak` (creates `matrixos-jailbroken.conf` BLS entry and removes atomic OSTree upgrades).
