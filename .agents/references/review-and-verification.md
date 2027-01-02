# Review, Self-Audit & Verification Procedures

## Never Rely on the User to Catch Your Bugs

Do not treat the user as a second-pass reviewer for correctness, deadlocks, or missing edge cases. Perform a full adversarial self-audit of your own diff **before** reporting completion.

Every completed code change or commit **must** go through an **iterative, fresh antagonistic, security-aware, anti-overengineering, debloat, and soundness review** cycle — never skip this step when finishing changes:
1. Review the full diff and all new files adversarially (using fresh independent review passes on non-trivial changes) for security flaws, privilege/path/shell hazards, host-side execution of target chroot binaries (P0/P1 violation), concurrency/lifecycle bugs, overengineering (speculative knobs, extra indirection/config layers, duplicated checks, brittle custom allowlists, unnecessary code or abstraction), unnecessary bloat/duplication, and soundness gaps. Include an explicit **Duplication & Single-Source-of-Truth Audit** (per [ownership-map.md](ownership-map.md)) in every pass and every subagent reviewer prompt: grep the canonical owners for every newly added helper, regex, config key, marker scan, or domain rule.
2. Classify findings by severity (`P0`, `P1`, `P2`, ...). **Any duplication or caller-side reimplementation of canonical domain logic MUST be classified as `P1` (blocking).**
3. Fix all flagged `P0` and `P1` issues (including overengineering and [ownership-map.md](ownership-map.md) duplication), re-run all required verification checks, and **always run a fresh follow-up review pass on the updated diff** (never stop immediately after fixing Round 1 without re-auditing). Repeat the review-fix-re-review cycle until a fresh review pass confirms **zero `P0` and zero `P1` issues remain**.

If an audit or task identifies multiple issues in scope, fix all of them (or explicitly confirm scope before stopping) rather than silently omitting harder fixes.

**Act decisively — do not ask "Want me to…?" for obvious fixes**: When the user asks to fix, improve, or de-hardcode something, or clearly implies a change (e.g., "is there a way to de-hardcode this?", "this must be nailed as UX"), implement the clear, safe, non-destructive change directly instead of stopping to ask permission. Reserve confirmation prompts strictly for genuinely ambiguous design forks or destructive/irreversible actions (`git push`, wiping data, adding third-party dependencies).

Before claiming any repo/file state or recommending remaining follow-up actions at wrap-up, verify every referenced path (including sibling repos like `matrixos-overlay` or `zenpower`) directly on disk rather than inferring from earlier turns.

## Reproduce-First Rule for Bugs and Race Conditions

- **Prove the bug exists before fixing it**: Write a minimal, deterministic unit test that reproduces the bug or race condition and confirm it **fails** (under `go test -race` for concurrency issues) against the unmodified code. Do not speculate or claim fixes for unverified issues.
- **Keep the reproducer as a regression test**: After applying the fix, re-run the test (e.g. `go test -race -count=3`) to confirm it reliably passes.

## Mandatory Pre-Completion Self-Audit Checklist

Before declaring any change done or committing it, review your own diff line by line for:

1. **Lock ordering & re-entrancy (deadlock check)**:
   - Trace every lock acquisition (`sync.Mutex`, `sync.RWMutex`, per-resource locks) across all callers and callees.
   - Verify no lock can be re-entered on the same goroutine and no two locks can be acquired in opposite orders.
   - Ensure mutexes are never held across arbitrary user callbacks or blocking I/O unless explicitly required and verified cycle-free.
2. **Channel / pipe backpressure & goroutine lifecycle**:
   - Never feed an OS pipe (`cmd.StdoutPipe()`, `io.Pipe()`, etc.) into a bounded channel whose consumer can stop reading early (e.g. on timeout or before `cmd.Wait()`). Ensure readers drain continuously and goroutines always terminate without leaking.
3. **Subtle behavioral & OS-level regressions**:
   - **File permissions**: Replacing `os.Create` (`0666 &^ umask`) with `os.CreateTemp` silently changes permissions to `0600`. Always preserve or explicitly set file modes before atomic rename.
   - **Call-site assumptions**: Grep all callers of any modified helper before changing signatures, return semantics, error messages, or side effects.
   - **Edge cases**: Check nil receivers/options, empty slices/maps, zero/negative timeouts, `Parallelism <= 0`, idempotent `Close()`/`Disarm()`/`Cleanup()`, and LIFO `defer` ordering (e.g. flush writers before closing log files; cancel contexts before waiting on child processes).
4. **Function size, formatting & static checks**:
   - Check that no newly added or modified function grew unnecessarily long or monolithic; decompose multi-phase blocks into small, single-purpose helpers.
   - Run `gofmt -l vector/` (must be empty on all modified files; keep formatting clean).
   - Run `go vet ./vector/...` (must report zero warnings, including `copylocks`).
5. **Anti-overengineering & Single Source of Truth ([ownership-map.md](ownership-map.md))**:
   - Confirm the search-first grep ran for every new helper, parser, scanner, or domain convention, and no caller reimplements canonical owner logic.
   - Delete speculative options, indirection variables, duplicated checks, and boilerplate that do not earn their keep.
   - Verify no host-side code executes binaries from inside a target chroot/rootfs.
   - Verify every new file, helper, and config key is strictly required by the task.

## Required Verification Commands & Known Test Caveats

Run all applicable checks after your final edit:

```bash
go build ./vector/...
go vet ./vector/...
gofmt -l vector/
go test -race ./vector/...
./dev/test.sh
```

For concurrency or race fixes, stress-test the affected packages with `-count=3` (or higher):

```bash
go test -race -count=3 ./vector/<pkg>
```

`./dev/test.sh` runs Go tests for both `vector/` and `dev/appimage/gui/`, discovers all `*_test.bats` files, and automatically runs AppImage `--live` tests when `out/appimage/matrixOS-Builder-x86_64.AppImage` exists (pass `--no-live` to skip or `--live` to require them).

**Area-specific integration triggers:**
- Whenever `dev/appimage/gui/` or `dev/appimage/packaging/` changes: rebuild (`./dev/appimage/build.sh`) and run the UI loading integration test (`./dev/appimage/test.sh --ui` or full `./dev/test.sh`), confirming zero GTK markup/critical warnings and zero JavaScriptCore signal-override warnings.
- Whenever `dev/appimage/stage0/` or Stage 0 integration changes: rebuild (`./dev/appimage/build.sh`) and run `./dev/appimage/test.sh --live` (or `./dev/test.sh --live`). See [docs/designs/appimage-builder.md](../../docs/designs/appimage-builder.md) for the full `--live` suite checklist (note `--live` skips the UI loading check when Xvfb/Docker is absent, whereas `--ui` requires it).

**Known host-environment test caveats:**
- Root-only tests (such as loop/mount integration tests) skip automatically when `os.Getuid() != 0`.
- Report exact test outcomes transparently, including any pre-existing host-environment failures (never hide or gloss over failures).

## Agent Skill Sync & Evaluation

- **Every pass**: grep `.agents/skills/` for each changed command, flag, script option, config key, and path, and fix affected skills in the same change. Reviewer prompts must include this check.
- **Static lint (automatic)**: `dev/skills_test.bats` verifies frontmatter `name`/`description`, the `README.md` skills table, referenced repo paths, relative links, `vector` commands/subcommands (against `vector --help`), `vector` flags (against `vector/commands/`), and repo script options. It only proves references exist, not that the workflow is right.
- **Agent-as-judge (on demand, only when code, `AGENTS.md`, or `.agents/skills/` changes materially impact skills)**: launch two fresh subagents or run the standalone ephemeral microVM harness in `dev/skill-eval/` (`./skill-eval run ...`). Never wire `dev/skill-eval/` into `./dev/test.sh` or routine test suites so we don't burn LLM tokens on unrelated edits. The *performer* gets only the skill and a realistic user request, works in a throwaway checkout/microVM, and must not run destructive, privileged, or unapproved networked steps (use `--dry-run`/`--help` where available). The *judge* gets the skill, the request, deterministic check results, and the performer's transcript/diff, and reports wrong commands/flags, missing prerequisites or safety steps, unnecessary steps, and places the performer had to guess, with `P0`/`P1`/`P2` severities. Fix the skill until the judge reports zero `P0`/`P1`.
