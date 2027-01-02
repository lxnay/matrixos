#!/bin/bash
# vm-init.sh - PID 1 inside the ephemeral skill-eval microVM.
# Unpacks the read-only tracked git archive into tmpfs, runs the performer as
# unprivileged evaluser (unable to traverse root-only 0700 /run/skill-eval),
# captures tracked + untracked diffs as evaluser, runs deterministic checks,
# and powers off cleanly without panicking PID 1.
set -euo pipefail

export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export HOME="/root"

BASE_RUN="/run/skill-eval"
IN_DIR="${BASE_RUN}/in"
OUT_DIR="${BASE_RUN}/out"

finish() {
    trap - EXIT
    sync 2>/dev/null || true
    umount "${OUT_DIR}" "${IN_DIR}" 2>/dev/null || true
    poweroff -f 2>/dev/null || true
    busybox poweroff -f 2>/dev/null || true
    echo o > /proc/sysrq-trigger 2>/dev/null || true
    while true; do
        read -r -t 1 _ < /dev/null || true
    done
}
trap finish EXIT

# Restore device permissions (mdev -s leaves char devices 0600 root:root) and
# create /dev/fd + stdio symlinks + devpts/shm needed by bash and agent CLIs.
for devnode in /dev/null /dev/zero /dev/full /dev/random /dev/urandom /dev/tty /dev/ptmx; do
    if [[ ! -L "${devnode}" ]] && [[ -c "${devnode}" ]]; then
        chmod 0666 "${devnode}" 2>/dev/null || true
    fi
done
ln -snf /proc/self/fd /dev/fd
ln -snf /proc/self/fd/0 /dev/stdin
ln -snf /proc/self/fd/1 /dev/stdout
ln -snf /proc/self/fd/2 /dev/stderr
mkdir -p /dev/pts /dev/shm /run /tmp /work/repo
mount -t devpts devpts /dev/pts 2>/dev/null || true
mount -t tmpfs -o mode=1777 tmpfs /dev/shm 2>/dev/null || true
chmod 1777 /tmp

# Keep jobin/jobout beneath a guest-owned 0700 root:root parent so host UID-1000
# 9p passthrough ownership cannot grant evaluser access to inputs or outputs.
mkdir -p "${IN_DIR}" "${OUT_DIR}"
chown root:root "${BASE_RUN}"
chmod 0700 "${BASE_RUN}"

# Restore evaluser home ownership rewritten to root by mksquashfs -all-root.
mkdir -p /home/evaluser
chown -R evaluser:evaluser /home/evaluser
chmod 0700 /home/evaluser

# Bring up loopback and QEMU user-mode NIC (standard slirp 10.0.2.15/24 -> 10.0.2.2).
ip link set lo up 2>/dev/null || true
if ip link show eth0 >/dev/null 2>&1; then
    ip link set eth0 up 2>/dev/null || true
    ip addr add 10.0.2.15/24 dev eth0 2>/dev/null || true
    ip route add default via 10.0.2.2 dev eth0 2>/dev/null || true
    printf 'nameserver 10.0.2.3\n' > /etc/resolv.conf
fi

mount -t 9p -o trans=virtio,version=9p2000.L,ro jobin "${IN_DIR}"
mount -t 9p -o trans=virtio,version=9p2000.L jobout "${OUT_DIR}"

TRANSCRIPT="${OUT_DIR}/transcript.log"
: > "${TRANSCRIPT}"

# Unpack clean tracked-file archive into ephemeral tmpfs and initialize a fresh
# single-commit git repo (using -f so force-tracked gitignored files match HEAD).
tar -xf "${IN_DIR}/repo.tar" -C /work/repo
cd /work/repo
git init -q
git config user.name "skill-eval"
git config user.email "skill-eval@local"
git add -f -A
git commit -q -m "baseline"
chown -R evaluser:evaluser /work/repo

SKILL_PATH="$(jq -r '.skill' "${IN_DIR}/job.json")"
PERFORMER_CMD="$(jq -r '.performer_cmd' "${IN_DIR}/job.json")"

# Prepare evaluser-readable copies of prompt and env (keeping BASE_RUN root-only).
cp "${IN_DIR}/prompt.txt" /work/prompt.txt
cp "${IN_DIR}/env.sh" /work/env.sh
chown evaluser:evaluser /work/prompt.txt /work/env.sh
chmod 0600 /work/prompt.txt /work/env.sh

run_as_evaluser() {
    local cmd="${1}"
    setpriv --reuid=evaluser --regid=evaluser --init-groups --no-new-privs \
        env HOME=/home/evaluser USER=evaluser \
        SKILL_EVAL_REPO=/work/repo \
        SKILL_EVAL_SKILL_PATH="${SKILL_PATH}" \
        SKILL_EVAL_PROMPT_FILE=/work/prompt.txt \
        bash -c 'source /work/env.sh && cd /work/repo && eval -- "$1"' -- "${cmd}"
}

# Run optional case setup commands as evaluser.
setup_count="$(jq -r '(.setup_cmds // []) | length' "${IN_DIR}/job.json")"
for ((i = 0; i < setup_count; i++)); do
    setup_cmd="$(jq -r ".setup_cmds[${i}]" "${IN_DIR}/job.json")"
    if ! run_as_evaluser "${setup_cmd}" >> "${TRANSCRIPT}" 2>&1; then
        echo "setup_cmds[${i}] failed" >> "${TRANSCRIPT}"
        rm -f /work/env.sh
        echo "1" > "${OUT_DIR}/exit_code"
        exit 0
    fi
done

# Run performer agent with prompt on stdin as unprivileged evaluser.
set +e
run_as_evaluser "${PERFORMER_CMD}" < /work/prompt.txt >> "${TRANSCRIPT}" 2>&1
performer_rc=$?
set -e
# Wipe forwarded API keys immediately once the performer exits.
rm -f /work/env.sh
echo "${performer_rc}" > "${OUT_DIR}/exit_code"

# Capture tracked + staged + untracked diffs strictly as evaluser (never running
# git as root on evaluser-owned .git/config) with hooks/fsmonitor/ext-diff disabled.
setpriv --reuid=evaluser --regid=evaluser --init-groups --no-new-privs \
    env HOME=/home/evaluser USER=evaluser \
    git -C /work/repo -c core.fsmonitor=false status --short \
    > "${OUT_DIR}/git_status.txt" 2>/dev/null || true

setpriv --reuid=evaluser --regid=evaluser --init-groups --no-new-privs \
    env HOME=/home/evaluser USER=evaluser \
    bash -c '
        cd /work/repo
        git -c core.fsmonitor=false -c diff.external= diff --no-ext-diff HEAD 2>/dev/null || true
        while IFS= read -r -d "" untracked; do
            git -c core.fsmonitor=false -c diff.external= diff --no-ext-diff --no-index -- /dev/null "${untracked}" 2>/dev/null || true
        done < <(git -c core.fsmonitor=false ls-files --others --exclude-standard -z 2>/dev/null || true)
    ' | head -c 262144 > "${OUT_DIR}/diff.patch" || true

# Execute deterministic checks as evaluser, appending one JSON object per line
# to a root-only JSONL file (never passing accumulated check output on argv).
check_count="$(jq -r '(.checks // []) | length' "${IN_DIR}/job.json")"
tmp_chk="$(mktemp "${BASE_RUN}/chk-out.XXXXXX")"
tmp_chk_raw="$(mktemp "${BASE_RUN}/chk-raw.XXXXXX")"
tmp_chk_jsonl="$(mktemp "${BASE_RUN}/chk-jsonl.XXXXXX")"
for ((i = 0; i < check_count; i++)); do
    chk_name="$(jq -r ".checks[${i}].name" "${IN_DIR}/job.json")"
    chk_cmd="$(jq -r ".checks[${i}].cmd" "${IN_DIR}/job.json")"
    set +e
    setpriv --reuid=evaluser --regid=evaluser --init-groups --no-new-privs \
        env HOME=/home/evaluser USER=evaluser \
        bash -euo pipefail -c 'cd /work/repo && eval -- "$1"' -- "${chk_cmd}" \
        > "${tmp_chk_raw}" 2>&1
    chk_rc=$?
    set -e
    head -c 65536 "${tmp_chk_raw}" > "${tmp_chk}"
    chk_pass=false
    if [[ "${chk_rc}" -eq 0 ]]; then
        chk_pass=true
    fi
    jq -n \
        --arg name "${chk_name}" \
        --argjson passed "${chk_pass}" \
        --argjson exit_code "${chk_rc}" \
        --rawfile output "${tmp_chk}" \
        '{name: $name, passed: $passed, exit_code: $exit_code, output: $output}' \
        >> "${tmp_chk_jsonl}"
done
jq -s '.' "${tmp_chk_jsonl}" > "${OUT_DIR}/checks.json"
rm -f "${tmp_chk}" "${tmp_chk_raw}" "${tmp_chk_jsonl}"
