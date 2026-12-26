#!/usr/bin/env bats
# Unit tests for dev/docker/build.sh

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

@test "docker/seccomp.json is valid OCI denylist referenced by compose.yml" {
    grep -qE '^[[:space:]]*-[[:space:]]*seccomp=\./seccomp\.json[[:space:]]*$' "${BATS_TEST_DIRNAME}/compose.yml"
    python3 - "${BATS_TEST_DIRNAME}/seccomp.json" <<'EOF'
import json, sys
data = json.load(open(sys.argv[1]))
assert data["defaultAction"] == "SCMP_ACT_ALLOW"
arch_map = {a["architecture"]: set(a.get("subArchitectures", [])) for a in data["archMap"]}
assert {"SCMP_ARCH_X86", "SCMP_ARCH_X32"} <= arch_map["SCMP_ARCH_X86_64"]
assert "SCMP_ARCH_ARM" in arch_map["SCMP_ARCH_AARCH64"]
assert len(data["syscalls"]) == 1
rule = data["syscalls"][0]
assert rule["action"] == "SCMP_ACT_ERRNO"
names = rule["names"]
assert len(names) == len(set(names))
assert {"io_uring_setup", "bpf", "init_module", "kexec_load", "userfaultfd"} <= set(names)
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
