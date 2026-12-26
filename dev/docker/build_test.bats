#!/usr/bin/env bats
# Unit tests for dev/docker/build.sh, compose.yml, and seccomp.json

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    EXPECTED_COMPOSE="$(realpath "${BATS_TEST_DIRNAME}")/compose.yml"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

@test "docker/build.sh fails cleanly when docker is missing" {
    local bash_bin
    bash_bin="$(command -v bash)"
    PATH="${STUB_BIN}" run "${bash_bin}" "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 1 ]
    [[ "$output" == *"docker is not installed"* ]]
}

@test "docker/build.sh invokes docker compose run with no extra args" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/build.sh"
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh" ]
}

@test "docker/build.sh forwards arguments verbatim to dev/build.sh" {
    cat > "${STUB_BIN}/docker" << 'EOF'
#!/bin/bash
printf '%s\n' "$*"
EOF
    chmod 0755 "${STUB_BIN}/docker"

    PATH="${STUB_BIN}:${PATH}" run bash "${BATS_TEST_DIRNAME}/build.sh" seeds --only-seeders=00-bedrock,10-server --verbose
    [ "$status" -eq 0 ]
    [ "$output" = "compose -f ${EXPECTED_COMPOSE} run --rm matrixos-builder ./dev/build.sh seeds --only-seeders=00-bedrock,10-server --verbose" ]
}

@test "docker/seccomp.json is valid default-deny allowlist referenced by compose.yml" {
    grep -qE '^[[:space:]]*-[[:space:]]*seccomp=\./seccomp\.json[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
    ! grep -qE 'seccomp[:=]unconfined' "${BATS_TEST_DIRNAME}/compose.yml"
    python3 -B - "${BATS_TEST_DIRNAME}/seccomp.json" "${BATS_TEST_DIRNAME}/seccomp-overlay.json" "${BATS_TEST_DIRNAME}/gen-seccomp.py" <<'EOF'
import importlib.util, json, socket, sys

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("gen_seccomp", sys.argv[3])
gen = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gen)

data = json.load(open(sys.argv[1]))
overlay = json.load(open(sys.argv[2]))

# Reuse gen-seccomp.py as the single validator for overlay metadata and rules.
add_set, remove_set, drop_caps = gen.validate_overlay(overlay)
assert drop_caps is True

# Validate generated seccomp profile.
assert data["defaultAction"] == "SCMP_ACT_ERRNO"
assert data["defaultErrnoRet"] == 38
arch_map = {a["architecture"]: set(a.get("subArchitectures") or []) for a in data["archMap"]}
assert arch_map["SCMP_ARCH_X86_64"] == {"SCMP_ARCH_X86", "SCMP_ARCH_X32"}
assert arch_map["SCMP_ARCH_AARCH64"] == {"SCMP_ARCH_ARM"}

rules = data["syscalls"]
assert len(rules) >= 2
assert all(r["action"] == "SCMP_ACT_ALLOW" for r in rules)
assert all(not (r.get("includes") or {}).get("caps") for r in rules), "cap-conditional rules must be stripped"

main = rules[0]
assert set(main.keys()) == {"names", "action"}
names = main["names"]
assert names == sorted(set(names)), "allowlist names must be sorted and unique"
assert add_set <= set(names), f"overlay add missing from rules[0]: {sorted(add_set - set(names))}"

# personality, socket, and socketpair must stay arg-filtered across ALL rules.
for r in rules:
    for filtered in ("personality", "socket", "socketpair"):
        if filtered in r["names"]:
            assert r["names"] == [filtered] and r.get("args"), f"{filtered} must stay arg-filtered: {r}"

required = {
    "clone", "clone3", "unshare",
    "mount", "umount2", "fsopen", "fsconfig", "fsmount", "fspick",
    "move_mount", "open_tree", "mount_setattr", "statmount", "listmount",
    "chroot", "prctl", "ioctl", "capget", "capset",
    "rseq", "sync", "sysinfo", "mknodat",
}
assert required <= set(names), f"missing required syscalls: {required - set(names)}"

# arch_prctl is inherited via arch-scoped rule for amd64 and x32.
arch_prctl_arches = set()
for r in rules[1:]:
    if "arch_prctl" in r["names"]:
        arch_prctl_arches.update((r.get("includes") or {}).get("arches") or [])
assert {"amd64", "x32"} <= arch_prctl_arches, f"arch_prctl arches={arch_prctl_arches}"

# personality arg-filtered rules preserved.
pers_vals = set()
for r in rules[1:]:
    if "personality" not in r["names"]:
        continue
    assert len(r["args"]) == 1
    arg = r["args"][0]
    assert set(arg.keys()) == {"index", "value", "op"}
    assert arg["index"] == 0 and arg["op"] == "SCMP_CMP_EQ"
    pers_vals.add(arg["value"])
assert pers_vals == {0, 8, 131072, 131080, 4294967295}, f"unexpected personality values: {pers_vals}"

# socket and socketpair AF filters allow required families and block AF_ALG/AF_VSOCK.
def socket_allows_family(rule_name, family):
    for r in rules[1:]:
        if r["names"] != [rule_name]:
            continue
        assert not r.get("includes") and not r.get("excludes"), f"unexpected condition on {rule_name}: {r}"
        args = r.get("args", [])
        assert len(args) == 1 and args[0].get("index") == 0, f"unexpected args on {rule_name}: {r}"
        op, val = args[0].get("op"), args[0].get("value")
        assert op in ("SCMP_CMP_EQ", "SCMP_CMP_LT"), f"overly broad op on {rule_name}: {r}"
        if op == "SCMP_CMP_EQ" and family == val:
            return True
        if op == "SCMP_CMP_LT" and family < val:
            return True
    return False

for fam in (socket.AF_UNIX, socket.AF_INET, socket.AF_INET6, socket.AF_NETLINK):
    assert socket_allows_family("socket", fam), f"socket family {fam} not allowed"
for blocked_fam in (38, 40):  # AF_ALG, AF_VSOCK
    assert not socket_allows_family("socket", blocked_fam), f"socket family {blocked_fam} must be blocked"
assert socket_allows_family("socketpair", socket.AF_UNIX), "socketpair AF_UNIX not allowed"

# Every overlay.remove and forbidden syscall must be absent from ALL rules.
all_allowed = {n for r in rules for n in r["names"]}
assert not (remove_set & all_allowed), f"overlay remove leaked: {sorted(remove_set & all_allowed)}"
forbidden = {
    "io_uring_setup", "io_uring_enter", "io_uring_register",
    "io_setup", "io_submit", "io_cancel", "io_destroy",
    "io_getevents", "io_pgetevents", "io_pgetevents_time64",
    "setns", "bpf", "userfaultfd", "perf_event_open",
    "kexec_load", "kexec_file_load",
    "init_module", "finit_module", "delete_module",
    "reboot", "swapon", "swapoff",
    "open_by_handle_at", "name_to_handle_at",
    "keyctl", "add_key", "request_key",
    "ptrace", "process_vm_readv", "process_vm_writev", "pidfd_getfd",
    "vmsplice", "modify_ldt", "syslog",
    "clock_settime", "clock_settime64", "settimeofday", "stime",
    "adjtimex", "clock_adjtime", "clock_adjtime64",
    "pivot_root", "quotactl", "quotactl_fd", "iopl", "ioperm", "acct",
    "fanotify_init", "fanotify_mark", "memfd_secret",
    "sethostname", "setdomainname", "get_mempolicy", "set_mempolicy", "mbind",
    "remap_file_pages", "process_mrelease",
}
assert not (forbidden & all_allowed), f"forbidden syscalls allowed: {sorted(forbidden & all_allowed)}"
EOF
}

@test "docker/gen-seccomp.py merges overlay, strips cap rules, verifies sha256, and supports --check" {
    local base_json="${TEST_TMPDIR}/base.json"
    local overlay_json="${TEST_TMPDIR}/overlay.json"
    local out_json="${TEST_TMPDIR}/out.json"
    python3 -B - "${base_json}" "${overlay_json}" <<'EOF'
import hashlib, json, sys
base = {
    "defaultAction": "SCMP_ACT_ERRNO",
    "defaultErrnoRet": 1,
    "archMap": [
        {"architecture": "SCMP_ARCH_X86_64", "subArchitectures": ["SCMP_ARCH_X86"]},
        {"architecture": "SCMP_ARCH_LOONGARCH64", "subArchitectures": None},
    ],
    "syscalls": [
        {"names": ["write", "read", "ptrace", "vmsplice"], "action": "SCMP_ACT_ALLOW"},
        {"names": ["ptrace", "futimesat"], "action": "SCMP_ACT_ALLOW", "includes": {"minKernel": "4.8"}},
        {"names": ["modify_ldt", "arch_prctl"], "action": "SCMP_ACT_ALLOW", "includes": {"arches": ["amd64"]}},
        {"names": ["personality"], "action": "SCMP_ACT_ALLOW", "args": [{"index": 0, "value": 0, "op": "SCMP_CMP_EQ"}]},
        {"names": ["socket"], "action": "SCMP_ACT_ALLOW", "args": [{"index": 0, "value": 1, "op": "SCMP_CMP_EQ"}]},
        {"names": ["bpf", "clone3", "unshare"], "action": "SCMP_ACT_ALLOW", "includes": {"caps": ["CAP_SYS_ADMIN"]}},
        {"names": ["clone"], "action": "SCMP_ACT_ALLOW", "args": [{"index": 0, "value": 1, "op": "SCMP_CMP_MASKED_EQ"}], "excludes": {"caps": ["CAP_SYS_ADMIN"]}},
        {"names": ["clone3"], "action": "SCMP_ACT_ERRNO", "errnoRet": 38, "excludes": {"caps": ["CAP_SYS_ADMIN"]}},
    ],
}
raw = (json.dumps(base, indent=2) + "\n").encode("utf-8")
open(sys.argv[1], "wb").write(raw)
overlay = {
    "upstream": {
        "repo": "example/profiles",
        "commit": "0" * 40,
        "path": "seccomp/default.json",
        "url": "https://example.invalid/" + "0" * 40 + "/default.json",
        "sha256": hashlib.sha256(raw).hexdigest(),
    },
    "defaultAction": "SCMP_ACT_ERRNO",
    "defaultErrnoRet": 38,
    "dropCapConditionalRules": True,
    "add": ["clone", "clone3", "unshare"],
    "remove": ["modify_ldt", "ptrace", "vmsplice"],
}
open(sys.argv[2], "w", encoding="utf-8").write(json.dumps(overlay, indent=2) + "\n")
EOF

    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --base "${base_json}" --overlay "${overlay_json}" --output "${out_json}"
    [ "${status}" -eq 0 ]

    python3 -B - "${out_json}" <<'EOF'
import json, sys
p = json.load(open(sys.argv[1]))
assert p["defaultAction"] == "SCMP_ACT_ERRNO"
assert p["defaultErrnoRet"] == 38
rules = p["syscalls"]
assert rules[0] == {"names": ["clone", "clone3", "read", "unshare", "write"], "action": "SCMP_ACT_ALLOW"}
assert all(r["action"] == "SCMP_ACT_ALLOW" for r in rules)
assert all(not (r.get("includes") or {}).get("caps") for r in rules)
assert rules[1:] == [
    {"names": ["futimesat"], "action": "SCMP_ACT_ALLOW", "includes": {"minKernel": "4.8"}},
    {"names": ["arch_prctl"], "action": "SCMP_ACT_ALLOW", "includes": {"arches": ["amd64"]}},
    {"names": ["personality"], "action": "SCMP_ACT_ALLOW", "args": [{"index": 0, "value": 0, "op": "SCMP_CMP_EQ"}]},
    {"names": ["socket"], "action": "SCMP_ACT_ALLOW", "args": [{"index": 0, "value": 1, "op": "SCMP_CMP_EQ"}]},
]
EOF

    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --check --base "${base_json}" --overlay "${overlay_json}" --output "${out_json}"
    [ "${status}" -eq 0 ]

    # Missing output file fails --check.
    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --check --base "${base_json}" --overlay "${overlay_json}" --output "${TEST_TMPDIR}/missing.json"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"does not exist"* ]]

    # Drift fails --check.
    printf '\n' >> "${out_json}"
    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --check --base "${base_json}" --overlay "${overlay_json}" --output "${out_json}"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"out of date"* ]]

    # Promoting an arg-filtered syscall fails loudly (derived from base, not hardcoded).
    python3 -B - "${overlay_json}" "${TEST_TMPDIR}/bad-add.json" <<'EOF'
import json, sys
ov = json.load(open(sys.argv[1]))
ov["add"] = sorted(ov["add"] + ["socket"])
open(sys.argv[2], "w", encoding="utf-8").write(json.dumps(ov, indent=2) + "\n")
EOF
    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --base "${base_json}" --overlay "${TEST_TMPDIR}/bad-add.json" --output "${out_json}"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"arg-filtered"* ]]

    # Non-https URL and add/remove overlap fail loudly.
    python3 -B - "${overlay_json}" "${TEST_TMPDIR}/bad-url.json" "${TEST_TMPDIR}/bad-overlap.json" "${TEST_TMPDIR}/bad-action.json" <<'EOF'
import json, sys
ov = json.load(open(sys.argv[1]))
bad_url = dict(ov, upstream=dict(ov["upstream"], url="http://example.invalid/" + "0" * 40 + "/default.json"))
open(sys.argv[2], "w", encoding="utf-8").write(json.dumps(bad_url))
bad_ov = dict(ov, add=["clone"], remove=["clone"])
open(sys.argv[3], "w", encoding="utf-8").write(json.dumps(bad_ov))
bad_act = dict(ov, defaultAction="SCMP_ACT_ALLOW")
open(sys.argv[4], "w", encoding="utf-8").write(json.dumps(bad_act))
EOF
    for bad in "${TEST_TMPDIR}/bad-url.json" "${TEST_TMPDIR}/bad-overlap.json" "${TEST_TMPDIR}/bad-action.json"; do
        run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --base "${base_json}" --overlay "${bad}" --output "${out_json}"
        [ "${status}" -ne 0 ]
    done

    # SHA-256 mismatch fails loudly.
    printf ' ' >> "${base_json}"
    run env PYTHONDONTWRITEBYTECODE=1 "${BATS_TEST_DIRNAME}/gen-seccomp.py" --base "${base_json}" --overlay "${overlay_json}" --output "${out_json}"
    [ "${status}" -ne 0 ]
    [[ "${output}" == *"sha256 mismatch"* ]]
}

@test "docker/compose.yml enforces privileged:false, cap_drop:ALL, and minimal cap_add" {
    python3 - "${BATS_TEST_DIRNAME}/compose.yml" <<'EOF'
import re, sys

def norm_cap(raw):
    val = raw.strip().strip("'\"").upper()
    return val[4:] if val.startswith("CAP_") else val

section = None
section_indent = -1
caps = {"cap_drop": [], "cap_add": []}
privileged_false = False

for raw_line in open(sys.argv[1]):
    line = raw_line.split("#", 1)[0].rstrip()
    if not line.strip():
        continue
    indent = len(line) - len(line.lstrip())
    stripped = line.strip()
    if re.match(r"^privileged:\s*true$", stripped, re.I):
        raise AssertionError("privileged: true is forbidden")
    if re.match(r"^privileged:\s*false$", stripped, re.I):
        privileged_false = True
    m_sec = re.match(r"^(cap_drop|cap_add):(.*)$", stripped)
    if m_sec:
        section = m_sec.group(1)
        section_indent = indent
        inline = m_sec.group(2).strip()
        if inline.startswith("[") and inline.endswith("]"):
            for item in inline[1:-1].split(","):
                if item.strip():
                    caps[section].append(norm_cap(item))
            section = None
        continue
    if section is not None:
        if indent < section_indent or (indent == section_indent and not stripped.startswith("- ")):
            section = None
        elif stripped.startswith("- "):
            caps[section].append(norm_cap(stripped[2:]))

assert privileged_false, "expected privileged: false"
assert set(caps["cap_drop"]) == {"ALL"}, f"cap_drop={caps['cap_drop']}"
add = set(caps["cap_add"])
assert "DAC_OVERRIDE" not in add, f"unexpected DAC_OVERRIDE in {add}"
assert {"SETUID", "SETGID", "CHOWN", "SETPCAP"} <= add, f"missing required caps in {add}"
assert add <= {"SETUID", "SETGID", "CHOWN", "SETPCAP", "SYS_ADMIN"}, f"unexpected caps in {add}"
EOF
}
