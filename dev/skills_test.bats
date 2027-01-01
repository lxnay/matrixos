#!/usr/bin/env bats
# Static lint for .agents/skills/*/SKILL.md: catches skills drifting away from
# the code they describe (renamed files, removed vector commands/flags, stale
# script options, broken links, README skills table out of sync).

setup_file() {
    REPO_ROOT="$(cd "${BATS_TEST_DIRNAME}/.." && pwd)"
    export REPO_ROOT
    VECTOR_HELP="${BATS_FILE_TMPDIR}/vector-help.txt"
    export VECTOR_HELP
    if command -v go &>/dev/null; then
        (cd "${REPO_ROOT}" && go build -o "${BATS_FILE_TMPDIR}/vector" ./vector)
        "${BATS_FILE_TMPDIR}/vector" --help >"${VECTOR_HELP}" 2>&1 || true
    fi
}

setup() {
    mapfile -t SKILLS < <(find "${REPO_ROOT}/.agents/skills" -mindepth 2 -maxdepth 2 \
        -name SKILL.md | sort)
    [ "${#SKILLS[@]}" -gt 0 ]
}

# _code_text <file>: print fenced code block lines (joining `\` continuations)
# and inline `code` spans.
_code_text() {
    awk '
        /^[[:space:]]*```/ { if (fence && buf != "") { print buf; buf = "" }; fence = !fence; next }
        fence && /\\$/ { sub(/\\$/, ""); gsub(/^[[:space:]]+/, ""); buf = buf $0 " "; next }
        fence { gsub(/^[[:space:]]+/, ""); print buf $0; buf = ""; next }
        {
            line = $0
            while (match(line, /`[^`]+`/)) {
                print substr(line, RSTART + 1, RLENGTH - 2)
                line = substr(line, RSTART + RLENGTH)
            }
        }
    ' "${1}"
}

# _vector_has_flag <name>: true if a non-test vector command defines --<name>.
# Flags are checked against the global set: per-command `vector <cmd> --help`
# is unsafe (some subcommands run host ostree before parsing flags).
_vector_has_flag() {
    grep -lE "&[^,]+, \"${1}\"," "${REPO_ROOT}"/vector/commands/*.go | grep -qv '_test\.go$'
}

# _strip_tail: drop shell comments and trailing command chains (&&, ||, ;)
# while preserving single `|` alternations inside [--a | --b] or sdl|gtk.
_strip_tail() {
    sed -E 's/#.*//; s/(\|\||&&|;).*//'
}

# _flags: extract --option names (allowing underscores and [--opt] brackets).
_flags() {
    grep -oE '(^|[[:space:][])--[a-z][a-z0-9_-]*' | sed -E 's/^[[:space:][]?--//'
}

# _vector_subcommands <cmd>: subcommands listed under <cmd> in vector --help.
_vector_subcommands() {
    awk -v cmd="${1}" '
        $0 ~ "^  [^ ]" { in_cmd = ($1 == cmd); next }
        in_cmd && $0 ~ "^    [a-zA-Z]" { print $1 }
    ' "${VECTOR_HELP}"
}

@test "skills: frontmatter has name matching directory and a description" {
    local f dir name
    for f in "${SKILLS[@]}"; do
        dir="$(basename "$(dirname "${f}")")"
        [ "$(head -n 1 "${f}")" = "---" ] || { echo "${f}: missing frontmatter"; return 1; }
        name="$(awk '/^---$/{n++; next} n==1 && /^name:/{print $2; exit}' "${f}")"
        [ "${name}" = "${dir}" ] || { echo "${f}: name '${name}' != dir '${dir}'"; return 1; }
        awk '/^---$/{n++; next} n==1 && /^description:/{found=1} END{exit !found}' "${f}" \
            || { echo "${f}: missing description"; return 1; }
    done
}

@test "skills: README Built-in Agent Skills table lists exactly the shipped skills" {
    local want got
    want="$(for f in "${SKILLS[@]}"; do basename "$(dirname "${f}")"; done | sort)"
    got="$(grep -oE '\]\(\.agents/skills/[^/]+/SKILL\.md\)' "${REPO_ROOT}/README.md" \
        | sed -E 's#.*skills/([^/]+)/.*#\1#' | sort -u)"
    [ "${want}" = "${got}" ] || { diff <(echo "${want}") <(echo "${got}"); return 1; }
}

@test "skills: repo-relative paths referenced in code are tracked (or gitignored)" {
    local f p bad=0
    for f in "${SKILLS[@]}"; do
        while IFS= read -r p; do
            p="${p%%[,.:;)]}"
            case "${p}" in *'<'*|*'*'*|*'$'*|*'{'*|*'...'*|*'…'*) continue ;; esac
            # Deterministic across hosts: ignore local untracked state.
            if git -C "${REPO_ROOT}" ls-files --error-unmatch -- "${p}" &>/dev/null \
                || git -C "${REPO_ROOT}" check-ignore -q -- "${p}"; then
                continue
            fi
            echo "${f}: missing path ${p}"
            bad=1
        done < <(_code_text "${f}" | grep -oE \
            '(^|[[:space:]"'"'"'=(])(\./)?(vector|dev|build|release|image|conf|docs|pubkeys|\.agents)/[^[:space:]`"'"'"')]+' \
            | sed -E 's#^[[:space:]"'"'"'=(]*(\./)?##' | sort -u)
    done
    [ "${bad}" -eq 0 ]
}

@test "skills: relative markdown links resolve" {
    local f link bad=0
    for f in "${SKILLS[@]}"; do
        while IFS= read -r link; do
            link="${link%%#*}"
            [[ -z "${link}" ]] && continue
            [[ -e "$(dirname "${f}")/${link}" ]] || { echo "${f}: broken link ${link}"; bad=1; }
        done < <(grep -oE '\]\([^)]+\)' "${f}" | sed -E 's/^\]\((.*)\)$/\1/' \
            | grep -vE '^(https?:|mailto:|#)')
    done
    [ "${bad}" -eq 0 ]
}

@test "skills: vector commands and subcommands exist in vector --help" {
    [[ -s "${VECTOR_HELP}" ]] || skip "go not available to build vector"
    local f cmd sub subs bad=0
    for f in "${SKILLS[@]}"; do
        while read -r cmd sub; do
            if ! grep -qE "^  ${cmd}[[:space:]]" "${VECTOR_HELP}"; then
                echo "${f}: unknown command 'vector ${cmd}'"
                bad=1
                continue
            fi
            subs="$(_vector_subcommands "${cmd}")"
            if [[ -n "${subs}" && -n "${sub}" ]] && ! grep -qxF -- "${sub}" <<<"${subs}"; then
                echo "${f}: unknown subcommand 'vector ${cmd} ${sub}'"
                bad=1
            fi
        done < <(_code_text "${f}" \
            | grep -oE '(^|[[:space:]/;&|(])vector [a-zA-Z]+( [a-z][a-zA-Z-]*)?' \
            | sed -E 's#^.*vector ##' | sort -u)
    done
    [ "${bad}" -eq 0 ]
}

@test "skills: vector --flags are defined in vector/commands" {
    local f flag bad=0
    for f in "${SKILLS[@]}"; do
        while IFS= read -r flag; do
            _vector_has_flag "${flag}" || { echo "${f}: unknown vector flag --${flag}"; bad=1; }
        done < <(_code_text "${f}" | grep -E '(^|[[:space:]/])vector [a-zA-Z]' \
            | sed -E 's/&&|;/\n/g; s/\|\|/\n/g' | grep -E '(^|[[:space:]/])vector [a-zA-Z]' \
            | sed -E 's#^(.*[[:space:]/])?vector ##' | _strip_tail | _flags | sort -u)
    done
    [ "${bad}" -eq 0 ]
}

# Wrappers such as dev/build.sh and dev/docker/build.sh forward unknown flags to
# vector, so a flag is valid if the script or vector/commands defines it.
@test "skills: --flags passed to repo shell scripts exist in the script or vector" {
    local f line script esc_script flag bad=0
    for f in "${SKILLS[@]}"; do
        while IFS= read -r line; do
            script="$(grep -oE '(dev|build|image|release)/[A-Za-z0-9_./-]+\.sh' <<<"${line}" | head -n 1)"
            [[ -f "${REPO_ROOT}/${script}" ]] || continue
            esc_script="${script//./\\.}"
            while IFS= read -r flag; do
                grep -qE -- "--${flag}([^a-z0-9_-]|$)" "${REPO_ROOT}/${script}" \
                    || _vector_has_flag "${flag}" \
                    || { echo "${f}: ${script} has no option --${flag}"; bad=1; }
            done < <(sed -E "s#.*${esc_script}##" <<<"${line}" | _strip_tail | _flags)
        done < <(_code_text "${f}" | grep -E '(dev|build|image|release)/[A-Za-z0-9_./-]+\.sh')
    done
    [ "${bad}" -eq 0 ]
}
