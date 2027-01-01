#!/usr/bin/env bats
# Unit tests for dev/setup-r2.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    SCRIPT="${BATS_TEST_DIRNAME}/setup-r2.sh"
    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}" "${TEST_TMPDIR}/repo/conf/matrixos.conf.d"
    export PATH="${STUB_BIN}:${PATH}"
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/repo"
    export RCLONE_INSTALL_DIR="${TEST_TMPDIR}/local-bin"
    export ENV_OUT="${TEST_TMPDIR}/cfg/r2.env"
    export CONF_OUT="${TEST_TMPDIR}/repo/conf/matrixos.conf.d/90-cdn.conf"
    export API_LOG="${TEST_TMPDIR}/api.log"
    export ARGV_LOG="${TEST_TMPDIR}/argv.log"
    export RCLONE_LOG="${TEST_TMPDIR}/rclone.log"
    export MOCK_SCENARIO="default"
    export CLOUDFLARE_API_TOKEN="cf_test_secret_token_value"
    unset CF_API_BASE XDG_CONFIG_HOME \
          R2_ACCOUNT_ID R2_BUCKET_NAME R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY \
          R2_OSTREE_BUCKET_NAME R2_OSTREE_ACCESS_KEY_ID R2_OSTREE_SECRET_ACCESS_KEY \
          R2_IMAGES_BUCKET_NAME R2_IMAGES_ACCESS_KEY_ID R2_IMAGES_SECRET_ACCESS_KEY
}

teardown() {
    rm -rf -- "${TEST_TMPDIR}"
}

_install_curl_stub() {
    cat > "${STUB_BIN}/curl" << 'EOF'
#!/bin/bash
set -eu
echo "$*" >> "${ARGV_LOG}"
method="GET"
url=""
body=""
is_head=0
read_cfg=0
prev=""
for arg in "$@"; do
    case "${prev}" in
        -X) method="${arg}" ;;
        --data-raw) body="${arg}" ;;
    esac
    if [[ "${arg}" == "-K" ]]; then
        read_cfg=1
    elif [[ "${arg}" == "-I" ]]; then
        is_head=1
    fi
    if [[ "${arg}" == http://* || "${arg}" == https://* ]]; then
        url="${arg}"
    fi
    prev="${arg}"
done
if [[ "${is_head}" -eq 1 ]]; then
    echo "HEAD ${url}" >> "${API_LOG}"
    printf '200'
    exit 0
fi
if [[ "${read_cfg}" -eq 1 ]]; then
    cfg="$(cat)"
    if [[ "${cfg}" != *"Authorization: Bearer "* ]]; then
        echo "missing auth header on stdin" >&2
        exit 2
    fi
fi
echo "${method} ${url} ${body}" >> "${API_LOG}"

resp() {
    printf '%s\n%s' "${2}" "${1}"
}

case "${method} ${url}" in
    "GET https://api.cloudflare.com/client/v4/accounts")
        if [[ "${MOCK_SCENARIO}" == "multi-account" ]]; then
            resp 200 '{"success":true,"result":[{"id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","name":"One"},{"id":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","name":"Two"}]}'
        else
            resp 200 '{"success":true,"result":[{"id":"0123456789abcdef0123456789abcdef","name":"Main"}]}'
        fi
        ;;
    "GET https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/myos-ostree")
        if [[ "${MOCK_SCENARIO}" == "existing-ostree" ]]; then
            resp 200 '{"success":true,"result":{"name":"myos-ostree"}}'
        else
            resp 404 '{"success":false,"errors":[{"code":10006,"message":"bucket not found"}]}'
        fi
        ;;
    "GET https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/myos-images")
        resp 404 '{"success":false,"errors":[{"code":10006,"message":"bucket not found"}]}'
        ;;
    "POST https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets")
        resp 200 '{"success":true,"result":{"name":"created"}}'
        ;;
    "PUT https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/myos-ostree/domains/managed")
        resp 200 '{"success":true,"result":{"domain":"pub-ostree123.r2.dev","enabled":true}}'
        ;;
    "PUT https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/myos-images/domains/managed")
        resp 200 '{"success":true,"result":{"domain":"pub-images456.r2.dev","enabled":true}}'
        ;;
    "GET https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/"*"/domains/custom")
        resp 200 '{"success":true,"result":{"domains":[]}}'
        ;;
    "GET https://api.cloudflare.com/client/v4/zones?name=ostree.example.com"*)
        resp 200 '{"success":true,"result":[]}'
        ;;
    "GET https://api.cloudflare.com/client/v4/zones?name=example.com"*)
        resp 200 '{"success":true,"result":[{"id":"zzzz111122223333"}]}'
        ;;
    "POST https://api.cloudflare.com/client/v4/accounts/"*"/r2/buckets/"*"/domains/custom")
        resp 200 '{"success":true,"result":{"domain":"attached"}}'
        ;;
    "GET https://api.cloudflare.com/client/v4/accounts/"*"/tokens/permission_groups")
        resp 200 '{"success":true,"result":[{"id":"perm-r2-item-write","name":"Workers R2 Storage Bucket Item Write"}]}'
        ;;
    "POST https://api.cloudflare.com/client/v4/accounts/"*"/tokens")
        if [[ "${MOCK_SCENARIO}" == "token-403" ]]; then
            resp 403 '{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}'
        elif [[ "${body}" == *"myos-ostree"* ]]; then
            resp 200 '{"success":true,"result":{"id":"ostree-key-id","value":"ostree-raw-secret"}}'
        else
            resp 200 '{"success":true,"result":{"id":"images-key-id","value":"images-raw-secret"}}'
        fi
        ;;
    *)
        echo "unexpected curl request: ${method} ${url}" >&2
        resp 500 '{"success":false,"errors":[{"code":999,"message":"unexpected"}]}'
        ;;
esac
EOF
    chmod +x "${STUB_BIN}/curl"
}

_install_rclone_stub() {
    cat > "${STUB_BIN}/rclone" << 'EOF'
#!/bin/bash
echo "ENDPOINT=${RCLONE_CONFIG_R2_ENDPOINT:-} KEY=${RCLONE_CONFIG_R2_ACCESS_KEY_ID:-} $*" >> "${RCLONE_LOG}"
EOF
    chmod +x "${STUB_BIN}/rclone"
}

@test "setup-r2.sh --help prints usage" {
    run "${SCRIPT}" --help
    [ "$status" -eq 0 ]
    [[ "$output" == *"Usage: dev/setup-r2.sh"* ]]
}

@test "setup-r2.sh rejects unknown flags and invalid inputs" {
    run "${SCRIPT}" --bogus
    [ "$status" -ne 0 ]
    [[ "$output" == *"unknown argument"* ]]

    run "${SCRIPT}" --prefix
    [ "$status" -ne 0 ]
    [[ "$output" == *"requires a non-empty value"* ]]

    run "${SCRIPT}" --ostree-bucket "INVALID_BUCKET"
    [ "$status" -ne 0 ]
    [[ "$output" == *"invalid R2 bucket name"* ]]

    run "${SCRIPT}" --ostree-domain "not a domain"
    [ "$status" -ne 0 ]
    [[ "$output" == *"invalid domain name"* ]]

    run "${SCRIPT}" --location-hint "mars"
    [ "$status" -ne 0 ]
    [[ "$output" == *"invalid --location-hint"* ]]

    run "${SCRIPT}" --ostree-bucket "same-name" --images-bucket "same-name"
    [ "$status" -ne 0 ]
    [[ "$output" == *"must be different"* ]]
}

@test "setup-r2.sh --dry-run makes no API calls and writes no files" {
    _install_curl_stub
    run "${SCRIPT}" --dry-run --prefix myos --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -eq 0 ]
    [[ "$output" == *"[dry-run] OSTree bucket:  myos-ostree"* ]]
    [[ "$output" == *"[dry-run] Images bucket:  myos-images"* ]]
    [ ! -e "${API_LOG}" ]
    [ ! -e "${ENV_OUT}" ]
    [ ! -e "${CONF_OUT}" ]
}

@test "setup-r2.sh creates buckets, enables r2.dev, mints scoped SHA256 S3 keys, writes 0600 env and conf, keeps token off argv" {
    _install_curl_stub
    _install_rclone_stub
    export MOCK_SCENARIO="existing-ostree"

    run "${SCRIPT}" --prefix myos --location-hint weur --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -eq 0 ]

    # Token must never appear in curl argv or script output.
    ! grep -q "cf_test_secret_token_value" "${ARGV_LOG}"
    [[ "$output" != *"cf_test_secret_token_value"* ]]

    # Idempotent: ostree already existed so only images bucket is POSTed.
    [ "$(grep -c '/r2/buckets {' "${API_LOG}")" -eq 1 ]
    grep -q '"name":"myos-images","locationHint":"weur"' "${API_LOG}"
    grep -q 'PUT https://api.cloudflare.com/client/v4/accounts/0123456789abcdef0123456789abcdef/r2/buckets/myos-ostree/domains/managed' "${API_LOG}"
    grep -q 'com.cloudflare.edge.r2.bucket.0123456789abcdef0123456789abcdef_default_myos-ostree' "${API_LOG}"
    grep -q 'com.cloudflare.edge.r2.bucket.0123456789abcdef0123456789abcdef_default_myos-images' "${API_LOG}"

    # 0600 env file with exact SHA-256 derived secrets.
    [ "$(stat -c '%a' "${ENV_OUT}")" = "600" ]
    local want_ostree_secret="" want_images_secret=""
    want_ostree_secret="$(printf '%s' "ostree-raw-secret" | sha256sum | awk '{print $1}')"
    want_images_secret="$(printf '%s' "images-raw-secret" | sha256sum | awk '{print $1}')"
    grep -qx "R2_OSTREE_ACCESS_KEY_ID=ostree-key-id" "${ENV_OUT}"
    grep -qx "R2_OSTREE_SECRET_ACCESS_KEY=${want_ostree_secret}" "${ENV_OUT}"
    grep -qx "R2_OSTREE_PUBLIC_URL=https://pub-ostree123.r2.dev" "${ENV_OUT}"
    grep -qx "R2_IMAGES_ACCESS_KEY_ID=images-key-id" "${ENV_OUT}"
    grep -qx "R2_IMAGES_SECRET_ACCESS_KEY=${want_images_secret}" "${ENV_OUT}"
    grep -qx "R2_IMAGES_PUBLIC_URL=https://pub-images456.r2.dev" "${ENV_OUT}"

    # Drop-in config points Ostree.RemoteUrl to the new public URL.
    grep -qx '\[Ostree\]' "${CONF_OUT}"
    grep -qx 'RemoteUrl=https://pub-ostree123.r2.dev' "${CONF_OUT}"

    # Integration: dev/cdn_pusher.example.sh consumes the generated r2.env cleanly.
    local tmp_pusher="${TEST_TMPDIR}/_pusher.sh"
    sed '/^main "\${@}"$/d' "${BATS_TEST_DIRNAME}/cdn_pusher.example.sh" > "${tmp_pusher}"
    source "${tmp_pusher}"
    export PATH="${STUB_BIN}:${PATH}"
    export MATRIXOS_R2_ENV_FILE="${ENV_OUT}"
    export LOCAL_OSTREE_REPO="${TEST_TMPDIR}/ostree"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/summary"
    run push_cloudflare_ostree
    [ "$status" -eq 0 ]
    grep -q "ENDPOINT=https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com KEY=ostree-key-id" "${RCLONE_LOG}"
    grep -q "r2:myos-ostree" "${RCLONE_LOG}"
}

@test "setup-r2.sh attaches custom domain after parent zone discovery" {
    _install_curl_stub
    _install_rclone_stub
    run "${SCRIPT}" --prefix myos --ostree-domain ostree.example.com --no-conf \
        --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -eq 0 ]
    grep -q 'GET https://api.cloudflare.com/client/v4/zones?name=ostree.example.com' "${API_LOG}"
    grep -q 'GET https://api.cloudflare.com/client/v4/zones?name=example.com' "${API_LOG}"
    grep -q '"domain":"ostree.example.com","zoneId":"zzzz111122223333","enabled":true' "${API_LOG}"
    grep -qx "R2_OSTREE_PUBLIC_URL=https://ostree.example.com" "${ENV_OUT}"
    [ ! -e "${CONF_OUT}" ]
}

@test "setup-r2.sh fails clearly when multiple accounts exist without --account-id" {
    _install_curl_stub
    export MOCK_SCENARIO="multi-account"
    run "${SCRIPT}" --prefix myos --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -ne 0 ]
    [[ "$output" == *"Multiple Cloudflare accounts found"* ]]
    [[ "$output" == *"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"* ]]
}

@test "setup-r2.sh reports actionable hint on token creation 403" {
    _install_curl_stub
    export MOCK_SCENARIO="token-403"
    run "${SCRIPT}" --prefix myos --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -ne 0 ]
    [[ "$output" == *"--reuse-s3-keys"* ]]
    [ ! -e "${ENV_OUT}" ]
}

@test "setup-r2.sh --reuse-s3-keys preserves existing keys and skips token POST" {
    _install_curl_stub
    _install_rclone_stub
    mkdir -p "$(dirname "${ENV_OUT}")"
    cat > "${ENV_OUT}" << 'EOF'
R2_OSTREE_ACCESS_KEY_ID=keep-ok
R2_OSTREE_SECRET_ACCESS_KEY=keep-os
R2_IMAGES_ACCESS_KEY_ID=keep-ik
R2_IMAGES_SECRET_ACCESS_KEY=keep-is
EOF
    chmod 600 "${ENV_OUT}"
    run "${SCRIPT}" --prefix myos --reuse-s3-keys --env-file "${ENV_OUT}" --conf-file "${CONF_OUT}"
    [ "$status" -eq 0 ]
    ! grep -q '/tokens' "${API_LOG}"
    grep -qx "R2_OSTREE_ACCESS_KEY_ID=keep-ok" "${ENV_OUT}"
    grep -qx "R2_IMAGES_ACCESS_KEY_ID=keep-ik" "${ENV_OUT}"
}

@test "setup-r2.sh --verify-only checks rclone access and public URLs" {
    _install_curl_stub
    _install_rclone_stub
    mkdir -p "$(dirname "${ENV_OUT}")"
    cat > "${ENV_OUT}" << 'EOF'
R2_ACCOUNT_ID=0123456789abcdef0123456789abcdef
R2_OSTREE_BUCKET_NAME=myos-ostree
R2_OSTREE_ACCESS_KEY_ID=ok1
R2_OSTREE_SECRET_ACCESS_KEY=os1
R2_OSTREE_PUBLIC_URL=https://pub-ostree123.r2.dev
R2_IMAGES_BUCKET_NAME=myos-images
R2_IMAGES_ACCESS_KEY_ID=ik1
R2_IMAGES_SECRET_ACCESS_KEY=is1
R2_IMAGES_PUBLIC_URL=https://pub-images456.r2.dev
EOF
    chmod 600 "${ENV_OUT}"
    unset CLOUDFLARE_API_TOKEN
    run "${SCRIPT}" --verify-only --env-file "${ENV_OUT}"
    [ "$status" -eq 0 ]
    grep -q "KEY=ok1 lsd r2:myos-ostree" "${RCLONE_LOG}"
    grep -q "KEY=ik1 lsd r2:myos-images" "${RCLONE_LOG}"
    grep -q "HEAD https://pub-ostree123.r2.dev/" "${API_LOG}"
    grep -q "HEAD https://pub-images456.r2.dev/" "${API_LOG}"
}

@test "setup-r2.sh refuses symlink --env-file and --token-file" {
    _install_curl_stub
    local real="${TEST_TMPDIR}/real.txt"
    echo "tok123" > "${real}"
    local link="${TEST_TMPDIR}/link.txt"
    ln -s "${real}" "${link}"

    run "${SCRIPT}" --token-file "${link}" --prefix myos --env-file "${ENV_OUT}"
    [ "$status" -ne 0 ]
    [[ "$output" == *"regular file"* ]]

    mkdir -p "$(dirname "${ENV_OUT}")"
    ln -s "${real}" "${ENV_OUT}"
    run "${SCRIPT}" --prefix myos --reuse-s3-keys --env-file "${ENV_OUT}"
    [ "$status" -ne 0 ]
    [[ "$output" == *"symlink"* ]]

    run "${SCRIPT}" --verify-only --env-file "${ENV_OUT}"
    [ "$status" -ne 0 ]
    [[ "$output" == *"symlink"* ]]
}

@test "setup-r2.sh _ensure_rclone verifies SHA256 on install and rejects mismatch" {
    local rclone_src="${TEST_TMPDIR}/fake-rclone"
    printf '#!/bin/bash\necho fake-rclone\n' > "${rclone_src}"
    chmod 755 "${rclone_src}"
    local good_sha=""
    good_sha="$(sha256sum "${rclone_src}" | awk '{print $1}')"

    cat > "${STUB_BIN}/curl" << EOF
#!/bin/bash
set -eu
out=""
url=""
prev=""
for arg in "\$@"; do
    if [[ "\${prev}" == "-o" ]]; then out="\${arg}"; fi
    if [[ "\${arg}" == https://* ]]; then url="\${arg}"; fi
    prev="\${arg}"
done
if [[ "\${url}" == *SHA256SUMS ]]; then
    if [[ "\${MOCK_BAD_SHA:-0}" == "1" ]]; then
        printf '0000000000000000000000000000000000000000000000000000000000000000  rclone-current-linux-amd64.zip\n' > "\${out}"
    else
        printf '%s  rclone-current-linux-amd64.zip\n' "${good_sha}" > "\${out}"
    fi
else
    cp "${rclone_src}" "\${out}"
fi
EOF
    cat > "${STUB_BIN}/unzip" << 'EOF'
#!/bin/bash
set -eu
dest=""
zipfile=""
prev=""
for arg in "$@"; do
    if [[ "${prev}" == "-d" ]]; then dest="${arg}"; fi
    if [[ "${arg}" == *.zip ]]; then zipfile="${arg}"; fi
    prev="${arg}"
done
mkdir -p "${dest}/rclone-v1"
cp "${zipfile}" "${dest}/rclone-v1/rclone"
EOF
    cat > "${STUB_BIN}/uname" << 'EOF'
#!/bin/bash
echo x86_64
EOF
    chmod +x "${STUB_BIN}/curl" "${STUB_BIN}/unzip" "${STUB_BIN}/uname"

    local tmp_s="${TEST_TMPDIR}/_setup.sh"
    sed '/^main "\${@}"$/d' "${SCRIPT}" > "${tmp_s}"
    source "${tmp_s}"
    export PATH="${STUB_BIN}:/usr/bin:/bin"
    INSTALL_RCLONE=1
    RCLONE_INSTALL_DIR="${TEST_TMPDIR}/rclone-dest"

    # Hide any host rclone so _ensure_rclone always exercises download + SHA256 verify.
    command() {
        if [[ "${1:-}" == "-v" && "${2:-}" == "rclone" ]]; then
            return 1
        fi
        builtin command "$@"
    }
    MOCK_BAD_SHA=1 run _ensure_rclone
    [ "$status" -ne 0 ]
    [[ "$output" == *"SHA256 mismatch"* ]]
    [ ! -e "${RCLONE_INSTALL_DIR}/rclone" ]

    MOCK_BAD_SHA=0 run _ensure_rclone
    [ "$status" -eq 0 ]
    [ -x "${RCLONE_INSTALL_DIR}/rclone" ]
}
