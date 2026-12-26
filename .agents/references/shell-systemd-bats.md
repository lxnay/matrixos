# Shell, Systemd & BATS Conventions

## Bash Scripts

- All bash scripts (`build/`, `release/`, `image/`, `vector/tests/`, `dev/`) must use `set -eu` and quote variable expansions (`"${var}"`).
  - Prefer `if [[ cond ]]; then ...; fi` over `[[ cond ]] && ...` (which exits `1` when false under `set -e`).
  - Always terminate options with `--` (or `--unit="${unit}"`) before dynamic unit/file arguments to `systemctl`/`journalctl` — real systemd units such as `-.mount` begin with `-`.
  - Never write predictable `/tmp/*.log` filenames as `root`; stream directly to stdout or use `mktemp`.

## Systemd Service Ordering

- `power-profiles-daemon.service` orders itself `After=multi-user.target`. Any service installed under `multi-user.target.wants` that declares `After=power-profiles-daemon.service` must also set `After=multi-user.target`, otherwise systemd breaks the ordering cycle by deleting the job and can report `State: degraded` even with `Failed: 0 units`.

## `build/init/init.sh` Contract

- `build/init/init.sh` runs as PID 1 inside `unshare` namespaces, selects mounts by `RUNNER_TYPE` (`seeder` or `releaser`), mounts pristine `tmpfs` `/sys`, `cgroup2` `/sys/fs/cgroup`, synthetic `tmpfs` `/dev` (with `newinstance` `devpts` and `/dev/shm`), and `/run/lock` `tmpfs`, and for `seeder` bind-mounts host caches (`SEEDER_DISTFILES_DIR`, `SEEDER_BINPKGS_DIR`, and `SEEDER_PRIVATE_GIT_REPO_PATH` at `DEFAULT_PRIVATE_GIT_REPO_PATH`) with `--make-private` before `exec`ing into the target chroot script. Keep its env var contract in sync with `vector/lib/runner/` and `vector/lib/{seeder,releaser}/`.

## BATS Tests

- Shell tests use BATS (`*_test.bats` under `build/`, `vector/`, and `dev/`) and are discovered and executed by `./dev/test.sh`.
- Host-side BATS tests must live in `vector/tests/`, **not** `vector/tests/vm-suite/`, because `vector dev vm` packs `vector/tests/vm-suite/` wholesale into the `TESTDATA` ext4 image (`mkfs.ext4 -d`).
