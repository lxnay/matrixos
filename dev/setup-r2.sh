#!/bin/bash
# setup-r2.sh - One-shot idempotent Cloudflare R2 setup for matrixOS OSTree & images.
#
# Creates (or reuses) two R2 buckets, enables public access (r2.dev or custom
# domains), mints scoped per-bucket S3 credentials, writes a 0600 r2.env file
# consumed by dev/cdn_pusher.example.sh, and writes conf/matrixos.conf.d/90-cdn.conf.
set -eu

CF_API_BASE="${CF_API_BASE:-https://api.cloudflare.com/client/v4}"
RCLONE_INSTALL_DIR="${RCLONE_INSTALL_DIR:-${HOME}/.local/bin}"
if [[ -z "${MATRIXOS_DEV_DIR:-}" ]]; then
    MATRIXOS_DEV_DIR="$(realpath "$(dirname "${0}")/..")"
fi

CF_API_TOKEN=""
CF_LAST_BODY=""
CF_LAST_STATUS=""

ACCOUNT_ID=""
PREFIX="matrixos"
OSTREE_BUCKET=""
IMAGES_BUCKET=""
OSTREE_DOMAIN=""
IMAGES_DOMAIN=""
LOCATION_HINT=""
ENV_FILE="${XDG_CONFIG_HOME:-${HOME}/.config}/matrixos/r2.env"
CONF_FILE="${MATRIXOS_DEV_DIR}/conf/matrixos.conf.d/90-cdn.conf"
TOKEN_FILE=""
NO_CONF=0
REUSE_S3_KEYS=0
INSTALL_RCLONE=0
VERIFY_ONLY=0
DRY_RUN=0

_usage() {
    cat << 'EOF'
Usage: dev/setup-r2.sh [options]

Idempotent Cloudflare R2 setup for hosting a matrixOS OSTree repo and images.
Provide a short-lived bootstrap token via CLOUDFLARE_API_TOKEN or --token-file
(never pass secrets as CLI arguments).

Options:
  --account-id <id>          Cloudflare account ID (auto-detected if only 1)
  --prefix <name>            Bucket prefix (default: matrixos -> <p>-ostree, <p>-images)
  --ostree-bucket <name>     Override OSTree R2 bucket name
  --images-bucket <name>     Override images R2 bucket name
  --ostree-domain <fqdn>     Custom domain on a Cloudflare zone for OSTree bucket
  --images-domain <fqdn>     Custom domain on a Cloudflare zone for images bucket
  --location-hint <hint>     R2 location hint (wnam|enam|weur|eeur|apac|oc)
  --env-file <path>          Output 0600 env file (default: ~/.config/matrixos/r2.env)
  --conf-file <path>         Output matrixOS drop-in conf (default: conf/matrixos.conf.d/90-cdn.conf)
  --token-file <path>        Read Cloudflare API token from file instead of env var
  --no-conf                  Do not write conf/matrixos.conf.d/90-cdn.conf
  --reuse-s3-keys            Keep existing S3 credentials from --env-file
  --install-rclone           Download and SHA256-verify rclone into ~/.local/bin
  --verify-only              Verify existing --env-file with rclone and HTTP HEAD
  --dry-run                  Print planned actions without calling mutating APIs
  -h, --help                 Show this help message
EOF
}

_die() {
    echo "ERROR: $*" >&2
    exit 1
}

_require_value() {
    local flag="${1}"
    local count="${2}"
    if [[ "${count}" -lt 2 ]] || [[ -z "${3:-}" ]]; then
        _die "${flag} requires a non-empty value."
    fi
}

_validate_bucket_name() {
    local name="${1}"
    if [[ ! "${name}" =~ ^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$ ]]; then
        _die "invalid R2 bucket name '${name}' (3-63 lowercase letters, digits, hyphens)."
    fi
}

_validate_domain() {
    local domain="${1}"
    if [[ "${domain}" == *..* ]] || [[ ! "${domain}" =~ ^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$ ]]; then
        _die "invalid domain name '${domain}'."
    fi
}

_validate_location_hint() {
    local hint="${1}"
    if [[ ! "${hint}" =~ ^(wnam|enam|weur|eeur|apac|oc)$ ]]; then
        _die "invalid --location-hint '${hint}' (expected: wnam, enam, weur, eeur, apac, oc)."
    fi
}

_validate_account_id() {
    local id="${1}"
    if [[ ! "${id}" =~ ^[a-fA-F0-9]{16,64}$ ]]; then
        _die "invalid --account-id '${id}' (expected hex Cloudflare account ID)."
    fi
}

_require_tools() {
    local tool=""
    for tool in "$@"; do
        if ! command -v "${tool}" >/dev/null 2>&1; then
            _die "missing required tool '${tool}'."
        fi
    done
}

_parse_args() {
    while [[ "${#}" -gt 0 ]]; do
        case "${1}" in
            --account-id)
                _require_value "${1}" "${#}" "${2:-}"
                ACCOUNT_ID="${2}"
                shift 2
                ;;
            --prefix)
                _require_value "${1}" "${#}" "${2:-}"
                PREFIX="${2}"
                shift 2
                ;;
            --ostree-bucket)
                _require_value "${1}" "${#}" "${2:-}"
                OSTREE_BUCKET="${2}"
                shift 2
                ;;
            --images-bucket)
                _require_value "${1}" "${#}" "${2:-}"
                IMAGES_BUCKET="${2}"
                shift 2
                ;;
            --ostree-domain)
                _require_value "${1}" "${#}" "${2:-}"
                OSTREE_DOMAIN="${2}"
                shift 2
                ;;
            --images-domain)
                _require_value "${1}" "${#}" "${2:-}"
                IMAGES_DOMAIN="${2}"
                shift 2
                ;;
            --location-hint)
                _require_value "${1}" "${#}" "${2:-}"
                LOCATION_HINT="${2}"
                shift 2
                ;;
            --env-file)
                _require_value "${1}" "${#}" "${2:-}"
                ENV_FILE="${2}"
                shift 2
                ;;
            --conf-file)
                _require_value "${1}" "${#}" "${2:-}"
                CONF_FILE="${2}"
                shift 2
                ;;
            --token-file)
                _require_value "${1}" "${#}" "${2:-}"
                TOKEN_FILE="${2}"
                shift 2
                ;;
            --no-conf)
                NO_CONF=1
                shift
                ;;
            --reuse-s3-keys)
                REUSE_S3_KEYS=1
                shift
                ;;
            --install-rclone)
                INSTALL_RCLONE=1
                shift
                ;;
            --verify-only)
                VERIFY_ONLY=1
                shift
                ;;
            --dry-run)
                DRY_RUN=1
                shift
                ;;
            -h|--help)
                _usage
                exit 0
                ;;
            *)
                _die "unknown argument: ${1} (use --help for usage)"
                ;;
        esac
    done

    if [[ -n "${PREFIX}" ]] && [[ ! "${PREFIX}" =~ ^[a-z0-9][a-z0-9-]{0,53}[a-z0-9]$ ]]; then
        _die "invalid --prefix '${PREFIX}' (2-55 lowercase letters, digits, hyphens)."
    fi
    if [[ -z "${OSTREE_BUCKET}" ]]; then
        OSTREE_BUCKET="${PREFIX}-ostree"
    fi
    if [[ -z "${IMAGES_BUCKET}" ]]; then
        IMAGES_BUCKET="${PREFIX}-images"
    fi
    _validate_bucket_name "${OSTREE_BUCKET}"
    _validate_bucket_name "${IMAGES_BUCKET}"
    if [[ "${OSTREE_BUCKET}" == "${IMAGES_BUCKET}" ]]; then
        _die "--ostree-bucket and --images-bucket must be different."
    fi
    if [[ -n "${ACCOUNT_ID}" ]]; then
        _validate_account_id "${ACCOUNT_ID}"
    fi
    if [[ -n "${OSTREE_DOMAIN}" ]]; then
        _validate_domain "${OSTREE_DOMAIN}"
    fi
    if [[ -n "${IMAGES_DOMAIN}" ]]; then
        _validate_domain "${IMAGES_DOMAIN}"
    fi
    if [[ -n "${LOCATION_HINT}" ]]; then
        _validate_location_hint "${LOCATION_HINT}"
    fi
}

_warn_if_permissive() {
    local path="${1}"
    local mode=""
    mode="$(stat -c '%a' "${path}" 2>/dev/null || true)"
    if [[ -n "${mode}" ]] && (( (8#${mode} & 0077) != 0 )); then
        echo "WARNING: ${path} has permissive mode ${mode}; recommended: chmod 600" >&2
    fi
}

_load_cf_token() {
    local tok="${CLOUDFLARE_API_TOKEN:-}"
    if [[ -n "${TOKEN_FILE}" ]]; then
        if [[ ! -f "${TOKEN_FILE}" ]] || [[ -L "${TOKEN_FILE}" ]]; then
            _die "--token-file '${TOKEN_FILE}' must be an existing regular file."
        fi
        _warn_if_permissive "${TOKEN_FILE}"
        tok=""
        IFS= read -r tok < "${TOKEN_FILE}" || true
        tok="${tok%$'\r'}"
    fi
    if [[ -z "${tok}" ]]; then
        _die "Cloudflare API token missing. Set CLOUDFLARE_API_TOKEN or pass --token-file <path>."
    fi
    if [[ ! "${tok}" =~ ^[A-Za-z0-9._-]+$ ]]; then
        _die "Cloudflare API token contains invalid characters or whitespace."
    fi
    CF_API_TOKEN="${tok}"
}

# Read allowlisted values from an existing r2.env without executing shell code.
_read_env_value() {
    local file="${1}"
    local want="${2}"
    if [[ ! -f "${file}" ]] || [[ -L "${file}" ]]; then
        return 0
    fi
    local line="" key="" val=""
    while IFS= read -r line || [[ -n "${line}" ]]; do
        line="${line%$'\r'}"
        case "${line}" in
            ""|\#*) continue ;;
        esac
        if [[ "${line}" =~ ^([A-Z0-9_]+)=(.*)$ ]]; then
            key="${BASH_REMATCH[1]}"
            val="${BASH_REMATCH[2]}"
            if [[ "${key}" == "${want}" ]]; then
                if [[ "${val}" =~ ^\"(.*)\"$ ]]; then
                    val="${BASH_REMATCH[1]}"
                elif [[ "${val}" =~ ^\'(.*)\'$ ]]; then
                    val="${BASH_REMATCH[1]}"
                fi
                printf '%s' "${val}"
                return 0
            fi
        fi
    done < "${file}"
}

# Send a Cloudflare API request keeping the bearer token off argv via curl -K -.
_cf_api() {
    local method="${1}"
    local path="${2}"
    local body="${3:-}"
    local raw=""
    local url="${CF_API_BASE}${path}"
    local -a args=(-sS -K - -X "${method}" -H "Content-Type: application/json" -w $'\n%{http_code}')
    if [[ -n "${body}" ]]; then
        args+=(--data-raw "${body}")
    fi
    args+=("${url}")

    local curl_cfg="header = \"Authorization: Bearer ${CF_API_TOKEN}\""
    if ! raw="$(printf '%s\n' "${curl_cfg}" | curl "${args[@]}")"; then
        _die "curl failed calling ${method} ${path}"
    fi
    CF_LAST_STATUS="${raw##*$'\n'}"
    CF_LAST_BODY="${raw%$'\n'*}"
}

_cf_error_summary() {
    local errs=""
    errs="$(printf '%s' "${CF_LAST_BODY}" | jq -r '[.errors[]? | "\(.code // ""): \(.message // "")"] | join("; ")' 2>/dev/null || true)"
    if [[ -n "${errs}" ]]; then
        printf '%s' "${errs}"
    else
        printf 'HTTP %s' "${CF_LAST_STATUS}"
    fi
}

_cf_is_success() {
    if [[ ! "${CF_LAST_STATUS}" =~ ^2[0-9][0-9]$ ]]; then
        return 1
    fi
    local ok=""
    ok="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.success // false' 2>/dev/null || true)"
    [[ "${ok}" == "true" ]]
}

_discover_account_id() {
    if [[ -n "${ACCOUNT_ID}" ]]; then
        return 0
    fi
    _cf_api GET "/accounts"
    if ! _cf_is_success; then
        _die "failed to list Cloudflare accounts: $(_cf_error_summary). Pass --account-id explicitly."
    fi
    local count=""
    count="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result | length')"
    if [[ "${count}" -eq 1 ]]; then
        ACCOUNT_ID="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result[0].id')"
        _validate_account_id "${ACCOUNT_ID}"
        echo "Detected Cloudflare account ID: ${ACCOUNT_ID}"
        return 0
    fi
    if [[ "${count}" -eq 0 ]]; then
        _die "no Cloudflare accounts visible to this token. Add Account Settings: Read or pass --account-id."
    fi
    echo "Multiple Cloudflare accounts found; pass --account-id <id>:" >&2
    printf '%s' "${CF_LAST_BODY}" | jq -r '.result[] | "  \(.id)  \(.name)"' >&2
    exit 1
}

_discover_zone_id() {
    local domain="${1}"
    local candidate="${domain}"
    local zone_id=""
    while [[ "${candidate}" == *.* ]]; do
        _cf_api GET "/zones?name=${candidate}&account.id=${ACCOUNT_ID}"
        if _cf_is_success; then
            zone_id="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result[0].id // empty')"
            if [[ -n "${zone_id}" ]]; then
                printf '%s' "${zone_id}"
                return 0
            fi
        elif [[ "${CF_LAST_STATUS}" == "401" || "${CF_LAST_STATUS}" == "403" ]]; then
            _die "failed to query Cloudflare zones for '${candidate}': $(_cf_error_summary) (ensure token has Zone: Read)."
        fi
        candidate="${candidate#*.}"
    done
    _die "could not find a Cloudflare zone matching '${domain}' in account ${ACCOUNT_ID}."
}

_ensure_bucket() {
    local bucket="${1}"
    _cf_api GET "/accounts/${ACCOUNT_ID}/r2/buckets/${bucket}"
    if _cf_is_success; then
        echo "R2 bucket '${bucket}' already exists."
        return 0
    fi
    if [[ "${CF_LAST_STATUS}" != "404" ]]; then
        _die "failed to inspect bucket '${bucket}': $(_cf_error_summary)"
    fi
    local payload=""
    if [[ -n "${LOCATION_HINT}" ]]; then
        payload="$(jq -nc --arg name "${bucket}" --arg loc "${LOCATION_HINT}" '{name: $name, locationHint: $loc}')"
    else
        payload="$(jq -nc --arg name "${bucket}" '{name: $name}')"
    fi
    _cf_api POST "/accounts/${ACCOUNT_ID}/r2/buckets" "${payload}"
    if ! _cf_is_success; then
        _die "failed to create bucket '${bucket}': $(_cf_error_summary)"
    fi
    echo "Created R2 bucket '${bucket}'."
}

_ensure_public_access() {
    local bucket="${1}"
    local domain="${2:-}"
    if [[ -n "${domain}" ]]; then
        _cf_api GET "/accounts/${ACCOUNT_ID}/r2/buckets/${bucket}/domains/custom"
        if _cf_is_success; then
            local existing=""
            existing="$(printf '%s' "${CF_LAST_BODY}" | jq -r --arg d "${domain}" '[.result.domains[]? | select(.domain == $d and .enabled == true)] | length')"
            if [[ "${existing}" -gt 0 ]]; then
                echo "Custom domain '${domain}' already attached to '${bucket}'." >&2
                printf 'https://%s' "${domain}"
                return 0
            fi
        fi
        local zone_id=""
        zone_id="$(_discover_zone_id "${domain}")"
        local payload=""
        payload="$(jq -nc --arg d "${domain}" --arg z "${zone_id}" '{domain: $d, zoneId: $z, enabled: true}')"
        _cf_api POST "/accounts/${ACCOUNT_ID}/r2/buckets/${bucket}/domains/custom" "${payload}"
        if ! _cf_is_success; then
            _die "failed to attach custom domain '${domain}' to '${bucket}': $(_cf_error_summary)"
        fi
        echo "Attached custom domain '${domain}' to '${bucket}'." >&2
        printf 'https://%s' "${domain}"
        return 0
    fi

    _cf_api PUT "/accounts/${ACCOUNT_ID}/r2/buckets/${bucket}/domains/managed" '{"enabled":true}'
    if ! _cf_is_success; then
        _die "failed to enable r2.dev on '${bucket}': $(_cf_error_summary)"
    fi
    local managed_domain=""
    managed_domain="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result.domain // empty')"
    if [[ -z "${managed_domain}" ]]; then
        _die "Cloudflare did not return a managed r2.dev domain for '${bucket}'."
    fi
    echo "Enabled managed public access for '${bucket}': https://${managed_domain}" >&2
    printf 'https://%s' "${managed_domain}"
}

_find_r2_write_perm_id() {
    local perm_id=""
    local endpoint=""
    for endpoint in "/accounts/${ACCOUNT_ID}/tokens/permission_groups" "/user/tokens/permission_groups"; do
        _cf_api GET "${endpoint}"
        if ! _cf_is_success; then
            continue
        fi
        perm_id="$(printf '%s' "${CF_LAST_BODY}" | jq -r '
            (.result | map(select(.name == "Workers R2 Storage Bucket Item Write"))[0].id)
            // empty
        ')"
        if [[ -n "${perm_id}" ]]; then
            printf '%s\t%s' "${endpoint%/permission_groups}" "${perm_id}"
            return 0
        fi
    done
    _die "could not locate R2 write permission group via Cloudflare API (check Account API Tokens permissions, or create R2 API keys in the dashboard and re-run with --reuse-s3-keys)."
}

# Creates a bucket-scoped token and derives S3 credentials:
#   Access Key ID     = token .result.id
#   Secret Access Key = SHA-256 hex digest of token .result.value
_create_bucket_s3_token() {
    local bucket="${1}"
    local token_endpoint="${2}"
    local perm_id="${3}"
    local token_name="matrixos-r2-${bucket}-$(date -u +%Y%m%d%H%M%S)"
    local resource_key="com.cloudflare.edge.r2.bucket.${ACCOUNT_ID}_default_${bucket}"
    local payload=""
    payload="$(jq -nc \
        --arg name "${token_name}" \
        --arg res "${resource_key}" \
        --arg pid "${perm_id}" \
        '{name: $name, policies: [{effect: "allow", resources: {($res): "*"}, permission_groups: [{id: $pid}]}]}')"

    _cf_api POST "${token_endpoint}" "${payload}"
    if ! _cf_is_success; then
        echo "ERROR: failed to create scoped R2 token for '${bucket}': $(_cf_error_summary)" >&2
        echo "Hint: grant 'Account API Tokens: Edit' to the bootstrap token, OR create an R2 API token" >&2
        echo "manually (Dashboard -> R2 -> Manage R2 API Tokens -> Object Read & Write), populate" >&2
        echo "${ENV_FILE}, and re-run with --reuse-s3-keys." >&2
        exit 1
    fi

    local key_id="" raw_val="" secret_key=""
    key_id="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result.id // empty')"
    raw_val="$(printf '%s' "${CF_LAST_BODY}" | jq -r '.result.value // empty')"
    if [[ -z "${key_id}" ]] || [[ -z "${raw_val}" ]]; then
        _die "Cloudflare token response for '${bucket}' omitted id or value."
    fi
    secret_key="$(printf '%s' "${raw_val}" | sha256sum | awk '{print $1}')"
    if [[ ! "${secret_key}" =~ ^[a-f0-9]{64}$ ]]; then
        _die "failed to derive valid SHA-256 secret access key for '${bucket}'."
    fi
    printf '%s\t%s' "${key_id}" "${secret_key}"
}

_write_atomic() {
    local target="${1}"
    local mode="${2}"
    local content="${3}"
    if [[ -L "${target}" ]]; then
        _die "refusing to overwrite symlink: ${target}"
    fi
    local dir=""
    dir="$(dirname "${target}")"
    mkdir -p "${dir}"
    local tmp=""
    if [[ "${mode}" == "600" ]]; then
        tmp="$(umask 077 && mktemp "${dir}/.tmp.XXXXXX")"
    else
        tmp="$(mktemp "${dir}/.tmp.XXXXXX")"
    fi
    if ! printf '%s' "${content}" > "${tmp}" || ! chmod "${mode}" "${tmp}" || ! mv -f -- "${tmp}" "${target}"; then
        rm -f -- "${tmp}"
        _die "failed writing ${target}"
    fi
}

_write_env_file() {
    local ostree_key="${1}"
    local ostree_secret="${2}"
    local ostree_url="${3}"
    local images_key="${4}"
    local images_secret="${5}"
    local images_url="${6}"
    local body=""
    body="$(cat <<EOF
# Generated by dev/setup-r2.sh — keep mode 0600 and never commit.
R2_ACCOUNT_ID=${ACCOUNT_ID}
R2_OSTREE_BUCKET_NAME=${OSTREE_BUCKET}
R2_OSTREE_ACCESS_KEY_ID=${ostree_key}
R2_OSTREE_SECRET_ACCESS_KEY=${ostree_secret}
R2_OSTREE_PUBLIC_URL=${ostree_url}
R2_IMAGES_BUCKET_NAME=${IMAGES_BUCKET}
R2_IMAGES_ACCESS_KEY_ID=${images_key}
R2_IMAGES_SECRET_ACCESS_KEY=${images_secret}
R2_IMAGES_PUBLIC_URL=${images_url}
EOF
)"$'\n'
    _write_atomic "${ENV_FILE}" "600" "${body}"
    echo "Wrote ${ENV_FILE} (mode 0600)."
}

_write_cdn_conf() {
    local ostree_url="${1}"
    local body=""
    body="$(cat <<EOF
# Generated by dev/setup-r2.sh — gitignored local override.
[Ostree]
RemoteUrl=${ostree_url}
EOF
)"$'\n'
    _write_atomic "${CONF_FILE}" "644" "${body}"
    echo "Wrote ${CONF_FILE}."
}

_ensure_rclone() {
    if command -v rclone >/dev/null 2>&1; then
        echo "rclone found: $(command -v rclone)"
        return 0
    fi
    if [[ -x "${RCLONE_INSTALL_DIR}/rclone" ]]; then
        export PATH="${RCLONE_INSTALL_DIR}:${PATH}"
        echo "rclone found: ${RCLONE_INSTALL_DIR}/rclone"
        return 0
    fi
    if [[ "${INSTALL_RCLONE}" -ne 1 ]]; then
        echo "NOTE: rclone not installed. Re-run with --install-rclone or install via your package manager." >&2
        return 1
    fi
    _require_tools curl sha256sum unzip
    local arch=""
    case "$(uname -m)" in
        x86_64) arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
        *) _die "unsupported architecture for automatic rclone install: $(uname -m)" ;;
    esac
    local zip_name="rclone-current-linux-${arch}.zip"
    (
        local workdir=""
        workdir="$(mktemp -d)"
        trap 'rm -rf -- "${workdir}"' EXIT
        echo "Downloading ${zip_name} and SHA256SUMS ..."
        curl -fsSL "https://downloads.rclone.org/${zip_name}" -o "${workdir}/${zip_name}" || exit 1
        curl -fsSL "https://downloads.rclone.org/SHA256SUMS" -o "${workdir}/SHA256SUMS" || exit 1
        local expected="" actual=""
        expected="$(awk -v f="${zip_name}" '$2 == f || $2 == "*" f {print $1; exit}' "${workdir}/SHA256SUMS")"
        if [[ -z "${expected}" ]]; then
            _die "could not find checksum for ${zip_name} in SHA256SUMS."
        fi
        actual="$(sha256sum "${workdir}/${zip_name}" | awk '{print $1}')"
        if [[ "${expected}" != "${actual}" ]]; then
            _die "SHA256 mismatch for ${zip_name}."
        fi
        unzip -q "${workdir}/${zip_name}" -d "${workdir}/extract" || exit 1
        local bin=""
        bin="$(find "${workdir}/extract" -maxdepth 2 -type f -name rclone | head -n 1)"
        if [[ -z "${bin}" ]]; then
            _die "rclone binary not found in downloaded archive."
        fi
        mkdir -p "${RCLONE_INSTALL_DIR}" || exit 1
        install -m 0755 "${bin}" "${RCLONE_INSTALL_DIR}/rclone" || exit 1
    ) || return 1
    export PATH="${RCLONE_INSTALL_DIR}:${PATH}"
    echo "Installed rclone to ${RCLONE_INSTALL_DIR}/rclone"
}

_verify_bucket_rclone() {
    local acct="${1}"
    local bucket="${2}"
    local key="${3}"
    local secret="${4}"
    if [[ -z "${acct}" ]] || [[ -z "${bucket}" ]] || [[ -z "${key}" ]] || [[ -z "${secret}" ]]; then
        _die "incomplete R2 credentials in ${ENV_FILE} for bucket '${bucket}'."
    fi
    _validate_account_id "${acct}"
    _validate_bucket_name "${bucket}"
    RCLONE_CONFIG_R2_TYPE="s3" \
    RCLONE_CONFIG_R2_PROVIDER="Cloudflare" \
    RCLONE_CONFIG_R2_ACCESS_KEY_ID="${key}" \
    RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="${secret}" \
    RCLONE_CONFIG_R2_ENDPOINT="https://${acct}.r2.cloudflarestorage.com" \
    RCLONE_CONFIG_R2_ACL="private" \
        rclone lsd "r2:${bucket}" >/dev/null
    echo "Verified rclone access to bucket '${bucket}'."
}

_verify_public_url() {
    local label="${1}"
    local url="${2}"
    if [[ -z "${url}" ]]; then
        return 0
    fi
    if [[ ! "${url}" =~ ^https?://[^[:space:]]+$ ]]; then
        _die "invalid ${label} public URL in ${ENV_FILE}: ${url}"
    fi
    local code=""
    code="$(curl -sS -o /dev/null -w '%{http_code}' -I --max-time 15 -- "${url}/" || true)"
    if [[ "${code}" =~ ^(200|204|301|302|403|404)$ ]]; then
        echo "Verified ${label} public URL reachable: ${url} (HTTP ${code})"
    else
        echo "WARNING: ${label} public URL ${url} returned HTTP '${code:-error}' (custom domains can take a minute for DNS/TLS)." >&2
    fi
}

_verify_r2() {
    _require_tools curl
    if [[ ! -f "${ENV_FILE}" ]] || [[ -L "${ENV_FILE}" ]]; then
        _die "env file not found or is a symlink: ${ENV_FILE}"
    fi
    _warn_if_permissive "${ENV_FILE}"
    _ensure_rclone || _die "rclone is required for verification."
    local acct="" ob="" ok="" os="" ou="" ib="" ik="" is="" iu=""
    acct="$(_read_env_value "${ENV_FILE}" R2_ACCOUNT_ID)"
    ob="$(_read_env_value "${ENV_FILE}" R2_OSTREE_BUCKET_NAME)"
    ok="$(_read_env_value "${ENV_FILE}" R2_OSTREE_ACCESS_KEY_ID)"
    os="$(_read_env_value "${ENV_FILE}" R2_OSTREE_SECRET_ACCESS_KEY)"
    ou="$(_read_env_value "${ENV_FILE}" R2_OSTREE_PUBLIC_URL)"
    ib="$(_read_env_value "${ENV_FILE}" R2_IMAGES_BUCKET_NAME)"
    ik="$(_read_env_value "${ENV_FILE}" R2_IMAGES_ACCESS_KEY_ID)"
    is="$(_read_env_value "${ENV_FILE}" R2_IMAGES_SECRET_ACCESS_KEY)"
    iu="$(_read_env_value "${ENV_FILE}" R2_IMAGES_PUBLIC_URL)"

    _verify_bucket_rclone "${acct}" "${ob}" "${ok}" "${os}"
    _verify_bucket_rclone "${acct}" "${ib}" "${ik}" "${is}"
    _verify_public_url "OSTree" "${ou}"
    _verify_public_url "images" "${iu}"
}

_print_dry_run() {
    echo "[dry-run] Account ID:     ${ACCOUNT_ID:-<auto-detect via GET /accounts>}"
    echo "[dry-run] OSTree bucket:  ${OSTREE_BUCKET} (${OSTREE_DOMAIN:+custom domain ${OSTREE_DOMAIN}}${OSTREE_DOMAIN:-managed r2.dev})"
    echo "[dry-run] Images bucket:  ${IMAGES_BUCKET} (${IMAGES_DOMAIN:+custom domain ${IMAGES_DOMAIN}}${IMAGES_DOMAIN:-managed r2.dev})"
    if [[ -n "${LOCATION_HINT}" ]]; then
        echo "[dry-run] Location hint:  ${LOCATION_HINT}"
    fi
    echo "[dry-run] Reuse S3 keys:  ${REUSE_S3_KEYS}"
    echo "[dry-run] Install rclone: ${INSTALL_RCLONE} -> ${RCLONE_INSTALL_DIR}/rclone"
    echo "[dry-run] Env file:       ${ENV_FILE} (mode 0600)"
    if [[ "${NO_CONF}" -eq 0 ]]; then
        echo "[dry-run] Drop-in conf:   ${CONF_FILE}"
    else
        echo "[dry-run] Drop-in conf:   <skipped via --no-conf>"
    fi
}

main() {
    _parse_args "${@}"

    if [[ "${VERIFY_ONLY}" -eq 1 ]]; then
        _verify_r2
        return 0
    fi
    if [[ "${DRY_RUN}" -eq 1 ]]; then
        _print_dry_run
        return 0
    fi

    _require_tools curl jq sha256sum
    _load_cf_token
    _discover_account_id

    _ensure_bucket "${OSTREE_BUCKET}"
    _ensure_bucket "${IMAGES_BUCKET}"

    local ostree_url="" images_url=""
    ostree_url="$(_ensure_public_access "${OSTREE_BUCKET}" "${OSTREE_DOMAIN}")"
    images_url="$(_ensure_public_access "${IMAGES_BUCKET}" "${IMAGES_DOMAIN}")"

    local ostree_key="" ostree_secret="" images_key="" images_secret=""
    if [[ "${REUSE_S3_KEYS}" -eq 1 ]]; then
        if [[ -L "${ENV_FILE}" ]]; then
            _die "refusing symlink env file: ${ENV_FILE}"
        fi
        if [[ -f "${ENV_FILE}" ]]; then
            _warn_if_permissive "${ENV_FILE}"
        fi
        ostree_key="$(_read_env_value "${ENV_FILE}" R2_OSTREE_ACCESS_KEY_ID)"
        ostree_secret="$(_read_env_value "${ENV_FILE}" R2_OSTREE_SECRET_ACCESS_KEY)"
        images_key="$(_read_env_value "${ENV_FILE}" R2_IMAGES_ACCESS_KEY_ID)"
        images_secret="$(_read_env_value "${ENV_FILE}" R2_IMAGES_SECRET_ACCESS_KEY)"
        if [[ -z "${ostree_key}" ]] || [[ -z "${ostree_secret}" ]] || [[ -z "${images_key}" ]] || [[ -z "${images_secret}" ]]; then
            _die "--reuse-s3-keys set, but ${ENV_FILE} is missing one or more R2_*_ACCESS_KEY_ID / SECRET_ACCESS_KEY values."
        fi
        echo "Reusing existing S3 credentials from ${ENV_FILE}."
    else
        local perm_info="" token_ep="" perm_id="" ostree_pair="" images_pair=""
        perm_info="$(_find_r2_write_perm_id)"
        token_ep="${perm_info%%$'\t'*}"
        perm_id="${perm_info#*$'\t'}"
        ostree_pair="$(_create_bucket_s3_token "${OSTREE_BUCKET}" "${token_ep}" "${perm_id}")"
        ostree_key="${ostree_pair%%$'\t'*}"
        ostree_secret="${ostree_pair#*$'\t'}"
        if ! images_pair="$(_create_bucket_s3_token "${IMAGES_BUCKET}" "${token_ep}" "${perm_id}")"; then
            echo "WARNING: OSTree token '${ostree_key}' was already created on Cloudflare; revoke it if you do not plan to reuse it." >&2
            exit 1
        fi
        images_key="${images_pair%%$'\t'*}"
        images_secret="${images_pair#*$'\t'}"
        echo "Created scoped S3 tokens for '${OSTREE_BUCKET}' and '${IMAGES_BUCKET}'."
    fi

    _write_env_file "${ostree_key}" "${ostree_secret}" "${ostree_url}" \
                    "${images_key}" "${images_secret}" "${images_url}"
    if [[ "${NO_CONF}" -eq 0 ]]; then
        _write_cdn_conf "${ostree_url}"
    fi
    _ensure_rclone || true

    echo
    echo "Done! Next steps:"
    echo "  1. Revoke the temporary bootstrap Cloudflare API token."
    echo "  2. Verify: ./dev/setup-r2.sh --verify-only --env-file ${ENV_FILE}"
    echo "  3. Push:   ./dev/build.sh all --cdn-pusher ./dev/cdn_pusher.example.sh"
    echo "  OSTree URL: ${ostree_url}"
    echo "  Images URL: ${images_url}"
}

main "${@}"
