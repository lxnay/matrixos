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
    python3 - "${BATS_TEST_DIRNAME}/seccomp.json" <<'EOF'
import json, sys
data = json.load(open(sys.argv[1]))
assert data["defaultAction"] == "SCMP_ACT_ERRNO"
assert data["defaultErrnoRet"] == 38
arch_map = {a["architecture"]: set(a.get("subArchitectures", [])) for a in data["archMap"]}
assert arch_map == {
    "SCMP_ARCH_X86_64": {"SCMP_ARCH_X86", "SCMP_ARCH_X32"},
    "SCMP_ARCH_AARCH64": {"SCMP_ARCH_ARM"},
}

rules = data["syscalls"]
assert len(rules) >= 2
assert all(r["action"] == "SCMP_ACT_ALLOW" for r in rules)

main = rules[0]
assert set(main.keys()) == {"names", "action"}
names = main["names"]
assert names == sorted(set(names)), "allowlist names must be sorted and unique"
assert "personality" not in names

required = {
    "arch_prctl", "clone", "clone3", "unshare",
    "mount", "umount2", "fsopen", "fsconfig", "fsmount", "fspick",
    "move_mount", "open_tree", "mount_setattr", "statmount", "listmount",
    "chroot", "prctl", "ioctl", "capget", "capset",
    "rseq", "sync", "sysinfo", "mknodat",
}
assert required <= set(names), f"missing required syscalls: {required - set(names)}"

pers_vals = set()
for r in rules[1:]:
    assert set(r.keys()) == {"names", "action", "args"}
    assert r["names"] == ["personality"], f"unexpected filtered rule: {r}"
    assert len(r["args"]) == 1
    arg = r["args"][0]
    assert set(arg.keys()) == {"index", "value", "op"}
    assert arg["index"] == 0 and arg["op"] == "SCMP_CMP_EQ"
    pers_vals.add(arg["value"])
assert len(pers_vals) == len(rules[1:])
assert pers_vals == {0, 8, 131072, 131080, 4294967295}, f"unexpected personality values: {pers_vals}"

all_unfiltered = set(names)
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
assert not (forbidden & all_unfiltered), f"forbidden syscalls allowed: {sorted(forbidden & all_unfiltered)}"
EOF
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
