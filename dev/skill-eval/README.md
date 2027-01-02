# `skill-eval` — Standalone Ephemeral MicroVM Agent Skill Judge Harness

`skill-eval` evaluates AI Agent Skills (`SKILL.md`) end-to-end without host side effects:

1. **Performer (inside ephemeral microVM)**: Exports strictly git-tracked files from `HEAD` via `git archive` (so gitignored secrets like `private/`, `.env`, `conf/*.conf.d/` and multi-GB build artifacts like `out/`/`ostree/` never enter the VM), boots a diskless QEMU/KVM microVM (read-only `squashfs` + tmpfs overlay), unpacks the snapshot into tmpfs as a fresh single-commit git repo, runs the performer agent as unprivileged `evaluser` (unable to traverse root-only `0700 /run/skill-eval`), captures tracked + untracked diffs and bounded check results, and powers off cleanly.
2. **Network & Secret Isolation**: Runs QEMU with `-netdev user,restrict=on` (blocking LAN and arbitrary internet egress) paired with a built-in loopback HTTP/HTTPS `CONNECT` **allowlist proxy** (`--allow-host`) that also rejects loopback/private/RFC1918/metadata IPs at dial time. Forwarded API keys (`--forward-env`) are written to a `0600` file inside a read-only `0700` temp share and wiped on VM exit — never passed on argv.
3. **Judge (strictly on host)**: Runs outside the performer's microVM, receiving `SKILL.md`, the task prompt, deterministic check results, tracked + untracked `git diff`, and transcript, and returns a structured JSON verdict (`pass`, `score` 1–5, `summary`, `findings`).

Zero third-party Go dependencies (`go 1.27.0` stdlib only) and zero imports from `matrixos/vector/` — this directory is self-contained and ready to fork into its own repository.

## Quickstart

### 1. Build the harness & validate cases

```bash
cd dev/skill-eval
go build -o skill-eval .
./skill-eval validate --cases examples/matrixos-skills.json --repo ../..
./skill-eval list --cases examples/matrixos-skills.json
```

### 2. Build the ephemeral microVM rootfs

Install whichever agent CLI you want inside the microVM via `EXTRA_NPM_PACKAGES` (e.g. `@google/gemini-cli`, `@anthropic-ai/claude-code`, `@openai/codex`):

```bash
EXTRA_NPM_PACKAGES="@google/gemini-cli" ./vm/build-rootfs.sh out/vm
```

### 3. Run an evaluation suite

```bash
./skill-eval run \
  --cases examples/matrixos-skills.json \
  --repo ../.. \
  --assets out/vm \
  --forward-env GEMINI_API_KEY \
  --allow-host generativelanguage.googleapis.com \
  --performer-cmd 'gemini -p "$(cat "$SKILL_EVAL_PROMPT_FILE")" --yolo' \
  --judge-cmd 'gemini -p "$(cat)"' \
  --report out/report.json
```

Inside the microVM, the performer command runs as `evaluser` with:
- Prompt on `stdin` and in `$SKILL_EVAL_PROMPT_FILE`
- Ephemeral repo copy at `$SKILL_EVAL_REPO` (current working directory)
- Target skill relative path in `$SKILL_EVAL_SKILL_PATH`
- `HTTP_PROXY` / `HTTPS_PROXY` pointing to the host allowlist proxy when `--allow-host` is set

Omit `--judge-cmd` to run deterministic checks only.

## Forking Into Its Own Repository

Copy `dev/skill-eval/` wholesale into a new repository — it has its own `go.mod`, `.gitignore`, `vm/` image builder, `examples/`, and standalone unit tests with zero references to the parent repository.
