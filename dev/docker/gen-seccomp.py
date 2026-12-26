#!/usr/bin/env python3
"""Generate dev/docker/seccomp.json from pinned Moby default.json + overlay."""

import argparse
import copy
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import urllib.request

MAX_BASE_BYTES = 1024 * 1024
HEX40_RE = re.compile(r"^[0-9a-f]{40}$")
HEX64_RE = re.compile(r"^[0-9a-f]{64}$")


class _HttpsOnlyRedirectHandler(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if not newurl.startswith("https://"):
            raise ValueError(f"refusing non-https redirect to {newurl!r}")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def load_base_bytes(overlay: dict, base_path: str | None) -> bytes:
    if base_path is not None:
        raw = Path(base_path).read_bytes()
    else:
        url = overlay["upstream"]["url"]
        opener = urllib.request.build_opener(_HttpsOnlyRedirectHandler())
        with opener.open(url, timeout=30) as resp:
            raw = resp.read(MAX_BASE_BYTES + 1)
    if len(raw) > MAX_BASE_BYTES:
        raise ValueError(f"base profile exceeds {MAX_BASE_BYTES} bytes")
    return raw


def verify_sha256(raw: bytes, expected: str) -> None:
    actual = hashlib.sha256(raw).hexdigest()
    if actual != expected:
        raise ValueError(
            f"upstream sha256 mismatch: expected {expected}, got {actual}"
        )


def validate_name_list(label: str, items: object) -> list[str]:
    if not isinstance(items, list) or not all(isinstance(x, str) and x for x in items):
        raise ValueError(f"overlay '{label}' must be a list of non-empty strings")
    if items != sorted(set(items)):
        raise ValueError(f"overlay '{label}' must be sorted and unique")
    return items


def validate_overlay(overlay: dict) -> tuple[set[str], set[str], bool]:
    upstream = overlay.get("upstream")
    if not isinstance(upstream, dict):
        raise ValueError("overlay missing 'upstream' object")
    commit = upstream.get("commit", "")
    sha256 = upstream.get("sha256", "")
    url = upstream.get("url", "")
    if not isinstance(commit, str) or not HEX40_RE.match(commit):
        raise ValueError(f"invalid upstream commit SHA: {commit!r}")
    if not isinstance(sha256, str) or not HEX64_RE.match(sha256):
        raise ValueError(f"invalid upstream sha256: {sha256!r}")
    if not isinstance(url, str) or not url.startswith("https://") or commit not in url:
        raise ValueError(f"upstream url must use https:// and pin commit {commit}: {url!r}")

    if overlay.get("defaultAction") != "SCMP_ACT_ERRNO":
        raise ValueError(
            f"overlay defaultAction must be 'SCMP_ACT_ERRNO', got {overlay.get('defaultAction')!r}"
        )
    errno_ret = overlay.get("defaultErrnoRet")
    if isinstance(errno_ret, bool) or not isinstance(errno_ret, int) or errno_ret < 0:
        raise ValueError(f"overlay defaultErrnoRet must be a non-negative int: {errno_ret!r}")

    drop_caps = overlay.get("dropCapConditionalRules", True)
    if not isinstance(drop_caps, bool):
        raise ValueError("overlay 'dropCapConditionalRules' must be a boolean")

    add_set = set(validate_name_list("add", overlay.get("add", [])))
    remove_set = set(validate_name_list("remove", overlay.get("remove", [])))
    overlap = add_set & remove_set
    if overlap:
        raise ValueError(f"overlay add/remove overlap: {sorted(overlap)}")
    return add_set, remove_set, drop_caps


def _is_unconditional_arg_filtered(rule: dict) -> bool:
    return bool(rule.get("args")) and not (rule.get("includes") or {}).get("caps") and not (rule.get("excludes") or {}).get("caps")


def build_profile(base: dict, overlay: dict) -> dict:
    add_set, remove_set, drop_caps = validate_overlay(overlay)

    syscalls = base.get("syscalls")
    if not isinstance(syscalls, list):
        raise ValueError("base profile missing 'syscalls' list")

    base_idx = None
    for idx, rule in enumerate(syscalls):
        if (
            rule.get("action") == "SCMP_ACT_ALLOW"
            and not rule.get("args")
            and not rule.get("includes")
            and not rule.get("excludes")
        ):
            base_idx = idx
            break
    if base_idx is None:
        raise ValueError("base profile has no unconditional SCMP_ACT_ALLOW rule")

    # Derive arg-filtered protection from the upstream base itself so overlay.add
    # can never silently delete an args-filtered rule and promote it to allow-all.
    arg_filtered = {
        n
        for idx, r in enumerate(syscalls)
        if idx != base_idx and _is_unconditional_arg_filtered(r)
        for n in r["names"]
    }
    bad_add = add_set & arg_filtered
    if bad_add:
        raise ValueError(
            f"cannot add arg-filtered syscalls unconditionally: {sorted(bad_add)}"
        )

    merged_base = sorted((set(syscalls[base_idx]["names"]) - remove_set) | add_set)
    out_rules = [{"names": merged_base, "action": "SCMP_ACT_ALLOW"}]

    strip_from_extra = add_set | remove_set
    for idx, rule in enumerate(syscalls):
        if idx == base_idx:
            continue
        if drop_caps and (rule.get("includes") or {}).get("caps"):
            continue
        filtered_names = [n for n in rule["names"] if n not in strip_from_extra]
        if not filtered_names:
            continue
        new_rule = copy.deepcopy(rule)
        new_rule["names"] = filtered_names
        out_rules.append(new_rule)

    profile = {
        "defaultAction": overlay["defaultAction"],
        "defaultErrnoRet": overlay["defaultErrnoRet"],
        "archMap": copy.deepcopy(base["archMap"]),
        "syscalls": out_rules,
    }
    verify_profile(profile, add_set, remove_set, arg_filtered, drop_caps)
    return profile


def verify_profile(
    profile: dict,
    add_set: set[str],
    remove_set: set[str],
    arg_filtered: set[str],
    drop_caps: bool,
) -> None:
    rules = profile["syscalls"]
    base_names = set(rules[0]["names"])
    missing = add_set - base_names
    if missing:
        raise ValueError(f"missing added syscalls in base rule: {sorted(missing)}")
    for rule in rules:
        names = set(rule["names"])
        leaked = remove_set & names
        if leaked:
            raise ValueError(f"removed syscall still present in rule: {sorted(leaked)}")
        promoted = arg_filtered & names
        if promoted and not rule.get("args"):
            raise ValueError(f"arg-filtered syscall became unfiltered: {sorted(promoted)}")
        if drop_caps and (rule.get("includes") or {}).get("caps"):
            raise ValueError(f"capability-conditional rule was not dropped: {rule}")
        if rule.get("action") != "SCMP_ACT_ALLOW":
            raise ValueError(f"unexpected non-allow rule: {rule}")


def write_atomic(path: Path, content: str) -> None:
    fd, tmp_name = tempfile.mkstemp(prefix=".seccomp.", suffix=".tmp", dir=path.parent)
    try:
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            f.write(content)
            os.fchmod(f.fileno(), 0o644)
        os.replace(tmp_name, path)
    except Exception:
        Path(tmp_name).unlink(missing_ok=True)
        raise


def main(argv: list[str] | None = None) -> int:
    script_dir = Path(__file__).resolve().parent
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--overlay", default=str(script_dir / "seccomp-overlay.json"), help="overlay JSON path"
    )
    parser.add_argument(
        "--output", default=str(script_dir / "seccomp.json"), help="output profile path"
    )
    parser.add_argument(
        "--base", default=None, help="optional local Moby default.json path (skips download)"
    )
    parser.add_argument(
        "--check", action="store_true", help="verify output matches generated profile"
    )
    args = parser.parse_args(argv)

    overlay = json.loads(Path(args.overlay).read_text(encoding="utf-8"))
    validate_overlay(overlay)
    raw_base = load_base_bytes(overlay, args.base)
    verify_sha256(raw_base, overlay["upstream"]["sha256"])
    base = json.loads(raw_base.decode("utf-8"))
    rendered = json.dumps(build_profile(base, overlay), indent=2) + "\n"

    output_path = Path(args.output)
    if args.check:
        if not output_path.exists():
            print(f"ERROR: {output_path} does not exist", file=sys.stderr)
            return 1
        existing = output_path.read_text(encoding="utf-8")
        if existing != rendered:
            print(
                f"ERROR: {output_path} is out of date; regenerate with {Path(__file__).name}",
                file=sys.stderr,
            )
            return 1
        return 0

    write_atomic(output_path, rendered)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
