#!/usr/bin/env bats
# Unit tests for dev/cdn_pusher.example.sh

setup() {
    TEST_TMPDIR="$(mktemp -d)"
    export MATRIXOS_DEV_DIR="${TEST_TMPDIR}/matrixos"
    export MATRIXOS_R2_ENV_FILE="${TEST_TMPDIR}/nonexistent-r2.env"
    unset R2_ACCOUNT_ID R2_BUCKET_NAME R2_ACCESS_KEY_ID R2_SECRET_ACCESS_KEY \
          R2_OSTREE_BUCKET_NAME R2_OSTREE_ACCESS_KEY_ID R2_OSTREE_SECRET_ACCESS_KEY \
          R2_IMAGES_BUCKET_NAME R2_IMAGES_ACCESS_KEY_ID R2_IMAGES_SECRET_ACCESS_KEY \
          MATRIXOS_R2_FULL_SYNC MATRIXOS_R2_FULL_SYNC_DAYS XDG_CONFIG_HOME

    LOCAL_IMAGES_DIR="${MATRIXOS_DEV_DIR}/out/images"
    INDEX_FILE="${LOCAL_IMAGES_DIR}/index.html"
    LATEST_FILE="${LOCAL_IMAGES_DIR}/LATEST"
    LOCAL_OSTREE_REPO="${MATRIXOS_DEV_DIR}/ostree/repo"

    mkdir -p "${LOCAL_IMAGES_DIR}"
    mkdir -p "${LOCAL_OSTREE_REPO}"

    STUB_BIN="${TEST_TMPDIR}/bin"
    mkdir -p "${STUB_BIN}"
    export PATH="${STUB_BIN}:${PATH}"

    # Load functions without running main.
    local tmp="${TEST_TMPDIR}/_script.sh"
    sed '/^main "\${@}"$/d' "${BATS_TEST_DIRNAME}/cdn_pusher.example.sh" > "${tmp}"
    source "${tmp}"
}

teardown() {
    rm -rf "${TEST_TMPDIR}"
}

# --- prepare_latest_file ---

@test "prepare_latest_file creates LATEST with latest date files" {
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250101.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-server-20250101.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250108.img.xz"

    prepare_latest_file

    [ -f "${LATEST_FILE}" ]
    grep -q "20250108" "${LATEST_FILE}"
    ! grep -q "20250101" "${LATEST_FILE}"
}

@test "prepare_latest_file creates empty LATEST when no img.xz" {
    prepare_latest_file

    [ -f "${LATEST_FILE}" ]
    [ ! -s "${LATEST_FILE}" ]
}

@test "prepare_latest_file picks up only the latest date" {
    touch "${LOCAL_IMAGES_DIR}/matrixos-server-20250201.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250201.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-cosmic-20250108.img.xz"

    prepare_latest_file

    grep -q "20250201" "${LATEST_FILE}"
    ! grep -q "20250108" "${LATEST_FILE}"
}

@test "prepare_latest_file supports .img.zst, .img.zstd, and .img.xz" {
    touch "${LOCAL_IMAGES_DIR}/matrixos-server-20250201.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.img.zst"
    touch "${LOCAL_IMAGES_DIR}/matrixos-cosmic-20250210.img.zstd"
    touch "${LOCAL_IMAGES_DIR}/matrixos-bedrock-20250210.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.img.zst.sha256"

    prepare_latest_file

    [ "$(wc -l < "${LATEST_FILE}")" -eq 3 ]
    grep -qx "matrixos-bedrock-20250210.img.xz" "${LATEST_FILE}"
    grep -qx "matrixos-cosmic-20250210.img.zstd" "${LATEST_FILE}"
    grep -qx "matrixos-gnome-20250210.img.zst" "${LATEST_FILE}"
}

@test "prepare_latest_file distinguishes subdaily YYYYMMDD.NN from YYYYMMDD" {
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.img.zst"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.09.img.zst"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.10.img.zst"
    touch "${LOCAL_IMAGES_DIR}/matrixos-server-20250210.10.img.xz"
    touch "${LOCAL_IMAGES_DIR}/matrixos_20291231-20250210.01.img.zst"
    touch "${LOCAL_IMAGES_DIR}/matrixos-gnome-20250210.10.img.zst.sha256"

    prepare_latest_file

    [ "$(wc -l < "${LATEST_FILE}")" -eq 2 ]
    grep -qx "matrixos-gnome-20250210.10.img.zst" "${LATEST_FILE}"
    grep -qx "matrixos-server-20250210.10.img.xz" "${LATEST_FILE}"
    ! grep -qx "matrixos-gnome-20250210.img.zst" "${LATEST_FILE}"
    ! grep -qx "matrixos-gnome-20250210.09.img.zst" "${LATEST_FILE}"
    ! grep -qx "matrixos-gnome-20250210.10.img.zst.sha256" "${LATEST_FILE}"
}

# --- prepare_index_html ---

@test "prepare_index_html creates index.html with file entries" {
    echo "data" > "${LOCAL_IMAGES_DIR}/somefile.img.xz"

    prepare_index_html

    [ -f "${INDEX_FILE}" ]
    grep -q "MatrixOS Images" "${INDEX_FILE}"
    grep -q "somefile.img.xz" "${INDEX_FILE}"
}

@test "prepare_index_html creates valid HTML structure" {
    echo "data" > "${LOCAL_IMAGES_DIR}/test.img.xz"

    prepare_index_html

    grep -q "<!DOCTYPE html>" "${INDEX_FILE}"
    grep -q "</html>" "${INDEX_FILE}"
    grep -q "<title>MatrixOS Images</title>" "${INDEX_FILE}"
}

@test "prepare_index_html excludes index.html from listing" {
    echo "data" > "${LOCAL_IMAGES_DIR}/test.img.xz"

    prepare_index_html

    # index.html itself should not appear in the file listing
    local count
    count=$(grep -c "index.html" "${INDEX_FILE}" || true)
    # Only the title and not in file links
    ! grep -q 'href="index.html"' "${INDEX_FILE}"
}

@test "prepare_index_html handles empty directory" {
    prepare_index_html

    [ -f "${INDEX_FILE}" ]
    grep -q "MatrixOS Images" "${INDEX_FILE}"
}

# --- main ---

@test "main warns when no releases and no images" {
    export MATRIXOS_BUILT_RELEASES=""
    export MATRIXOS_BUILT_IMAGES="0"

    run main
    [[ "$output" == *"No new releases were built"* ]]
    [[ "$output" == *"No new images were built"* ]]
}

@test "main calls push_cloudflare_ostree when releases exist" {
    push_cloudflare_ostree() { echo "OSTREE_PUSHED"; }
    export MATRIXOS_BUILT_RELEASES="release1 release2"
    export MATRIXOS_BUILT_IMAGES="0"

    run main
    [[ "$output" == *"OSTREE_PUSHED"* ]]
    [[ "$output" == *"No new images were built"* ]]
}

@test "main calls push_cloudflare_images when images built" {
    push_cloudflare_images() { echo "IMAGES_PUSHED"; }
    export MATRIXOS_BUILT_RELEASES=""
    export MATRIXOS_BUILT_IMAGES="1"

    run main
    [[ "$output" == *"IMAGES_PUSHED"* ]]
    [[ "$output" == *"No new releases were built"* ]]
}

@test "main calls all push functions when releases and images" {
    push_cloudflare_ostree() { echo "OSTREE_PUSHED"; }
    push_cloudflare_images() { echo "IMAGES_PUSHED"; }
    export MATRIXOS_BUILT_RELEASES="branch1"
    export MATRIXOS_BUILT_IMAGES="1"

    run main
    [[ "$output" == *"OSTREE_PUSHED"* ]]
    [[ "$output" == *"IMAGES_PUSHED"* ]]
}

# --- incremental / full R2 push ---

_install_rclone_stub() {
    export RCLONE_LOG="${TEST_TMPDIR}/rclone.log"
    export RCLONE_FILES_LOG="${TEST_TMPDIR}/rclone.files"
    export PATH="${STUB_BIN}:${PATH}"
    cat > "${STUB_BIN}/rclone" <<'EOF'
#!/bin/bash
echo "$*" >> "${RCLONE_LOG}"
prev=""
for arg in "$@"; do
    if [ "${prev}" = "--files-from-raw" ]; then
        cat "${arg}" >> "${RCLONE_FILES_LOG}"
    fi
    if [ -n "${RCLONE_FAIL_ON:-}" ] && [[ "$*" == *"${RCLONE_FAIL_ON}"* ]]; then
        exit 1
    fi
    prev="${arg}"
done
EOF
    chmod +x "${STUB_BIN}/rclone"
}

@test "push_cloudflare_ostree runs full sync on first push and writes both stamps" {
    _install_rclone_stub
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/obj1" "${LOCAL_OSTREE_REPO}/summary"

    run push_cloudflare_ostree
    [ "$status" -eq 0 ]
    grep -q "sync ${LOCAL_OSTREE_REPO}/objects " "${RCLONE_LOG}"
    grep -q "sync ${LOCAL_OSTREE_REPO}/deltas " "${RCLONE_LOG}"
    [ -f "${LOCAL_OSTREE_REPO}/.last-r2-push" ]
    [ -f "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}" ]
    ! ls "${LOCAL_OSTREE_REPO}"/.last-r2-push.* >/dev/null 2>&1
}

@test "incremental push uploads only files cnewer than .last-r2-push with --no-traverse" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas/bb"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/oldobj"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/objects/aa/newobj"
    # Backdate mtime to prove -cnewer still catches mtime-preserving imports/renames.
    touch -d '2 hours ago' "${LOCAL_OSTREE_REPO}/deltas/bb/superblock"

    run _push_cloudflare_ostree_objects
    [ "$status" -eq 0 ]
    grep -q "copy ${LOCAL_OSTREE_REPO} r2:test-bucket --files-from-raw " "${RCLONE_LOG}"
    grep -q -- "--no-traverse" "${RCLONE_LOG}"
    ! grep -q "sync " "${RCLONE_LOG}"
    grep -qx "objects/aa/newobj" "${RCLONE_FILES_LOG}"
    grep -qx "deltas/bb/superblock" "${RCLONE_FILES_LOG}"
    ! grep -q "oldobj" "${RCLONE_FILES_LOG}"
}

@test "incremental push works when LOCAL_OSTREE_REPO is a relative path" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"
    cd "${TEST_TMPDIR}"
    LOCAL_OSTREE_REPO="matrixos/ostree/repo"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/oldobj"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/objects/aa/newobj"

    run _push_cloudflare_ostree_objects
    [ "$status" -eq 0 ]
    grep -qx "objects/aa/newobj" "${RCLONE_FILES_LOG}"
    ! grep -q "oldobj" "${RCLONE_FILES_LOG}"
}

@test "incremental push skips rclone copy when no files are newer than stamp" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/oldobj"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"

    run _push_cloudflare_ostree_objects
    [ "$status" -eq 0 ]
    [[ "$output" == *"No new objects or deltas since last push"* ]]
    [ ! -e "${RCLONE_LOG}" ]
}

@test "auto mode triggers full sync when .last-r2-full-sync is missing or older than 30 days" {
    _install_rclone_stub
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/summary"

    run push_cloudflare_ostree
    [ "$status" -eq 0 ]
    grep -q "sync ${LOCAL_OSTREE_REPO}/objects " "${RCLONE_LOG}"
    [ -f "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}" ]

    : > "${RCLONE_LOG}"
    touch -d '31 days ago' "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"
    run push_cloudflare_ostree
    [ "$status" -eq 0 ]
    grep -q "sync ${LOCAL_OSTREE_REPO}/objects " "${RCLONE_LOG}"
    # Refreshed stamp should be recent (within last 1 day).
    ! find "${LOCAL_OSTREE_REPO}" -maxdepth 1 -name "${OSTREE_FULL_SYNC_STAMP_NAME}" -mtime +0 | grep -q .
}

@test "MATRIXOS_R2_FULL_SYNC=0 forces incremental even when full-sync stamp is stale" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"
    export MATRIXOS_R2_FULL_SYNC="0"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/oldobj"
    sleep 0.05
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}"
    touch -d '60 days ago' "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"

    run _push_cloudflare_ostree_objects
    [ "$status" -eq 0 ]
    [[ "$output" == *"No new objects or deltas since last push"* ]]
    [ ! -e "${RCLONE_LOG}" ]
}

@test "MATRIXOS_R2_FULL_SYNC=1 forces rclone sync even with stamp present" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"
    export MATRIXOS_R2_FULL_SYNC="1"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"

    run _push_cloudflare_ostree_objects
    [ "$status" -eq 0 ]
    grep -q "sync ${LOCAL_OSTREE_REPO}/objects r2:test-bucket/objects --delete-during" "${RCLONE_LOG}"
    grep -q "sync ${LOCAL_OSTREE_REPO}/deltas r2:test-bucket/deltas --delete-during" "${RCLONE_LOG}"
}

@test "_push_cloudflare_ostree_metadata excludes .last-r2-push stamp files" {
    _install_rclone_stub
    export R2_BUCKET_NAME="test-bucket"

    run _push_cloudflare_ostree_metadata
    [ "$status" -eq 0 ]
    grep -q -- "--exclude ${OSTREE_PUSH_STAMP_NAME} " "${RCLONE_LOG}"
    grep -q -- "--exclude ${OSTREE_PUSH_STAMP_NAME}.\*" "${RCLONE_LOG}"
    grep -q -- "--exclude ${OSTREE_FULL_SYNC_STAMP_NAME} " "${RCLONE_LOG}"
}

@test "push_cloudflare_ostree does not advance stamp or leave temp file on incremental copy failure" {
    _install_rclone_stub
    export RCLONE_FAIL_ON="--files-from-raw"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects/aa" "${LOCAL_OSTREE_REPO}/deltas"
    touch -d '1 hour ago' "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}"
    local before_mtime
    before_mtime="$(stat -c %Y "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}")"
    touch "${LOCAL_OSTREE_REPO}/objects/aa/newobj" "${LOCAL_OSTREE_REPO}/summary"

    run push_cloudflare_ostree
    [ "$status" -ne 0 ]
    [ "$(stat -c %Y "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}")" = "${before_mtime}" ]
    ! ls "${LOCAL_OSTREE_REPO}"/${OSTREE_PUSH_STAMP_NAME}.* >/dev/null 2>&1
}

@test "push_cloudflare_ostree does not advance stamp or leave temp file on summary failure" {
    _install_rclone_stub
    export RCLONE_FAIL_ON="/summary"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/summary"

    run push_cloudflare_ostree
    [ "$status" -ne 0 ]
    [ ! -f "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" ]
    ! ls "${LOCAL_OSTREE_REPO}"/${OSTREE_PUSH_STAMP_NAME}.* >/dev/null 2>&1
}

@test "push_cloudflare_ostree does not advance stamp or leave temp file on summary.sig failure" {
    _install_rclone_stub
    export RCLONE_FAIL_ON="/summary.sig"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/summary" "${LOCAL_OSTREE_REPO}/summary.sig"

    run push_cloudflare_ostree
    [ "$status" -ne 0 ]
    [ ! -f "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" ]
    ! ls "${LOCAL_OSTREE_REPO}"/${OSTREE_PUSH_STAMP_NAME}.* >/dev/null 2>&1
}

# --- _load_r2_env ---

@test "_load_r2_env loads per-bucket creds into ostree and images pushes" {
    _install_rclone_stub
    export MATRIXOS_R2_ENV_FILE="${TEST_TMPDIR}/r2.env"
    cat > "${MATRIXOS_R2_ENV_FILE}" <<'EOF'
# comment
R2_ACCOUNT_ID="acct123"
R2_OSTREE_BUCKET_NAME=my-ostree
R2_OSTREE_ACCESS_KEY_ID='ok1'
R2_OSTREE_SECRET_ACCESS_KEY=os1
R2_IMAGES_BUCKET_NAME=my-images
R2_IMAGES_ACCESS_KEY_ID=ik1
R2_IMAGES_SECRET_ACCESS_KEY=is1
UNRELATED_CMD=$(touch "${TEST_TMPDIR}/pwned")
EOF
    chmod 600 "${MATRIXOS_R2_ENV_FILE}"
    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas"
    touch "${LOCAL_OSTREE_REPO}/summary"

    run push_cloudflare_ostree
    [ "$status" -eq 0 ]
    grep -q "r2:my-ostree" "${RCLONE_LOG}"
    [ ! -e "${TEST_TMPDIR}/pwned" ]

    : > "${RCLONE_LOG}"
    run push_cloudflare_images
    [ "$status" -eq 0 ]
    grep -q "r2:my-images" "${RCLONE_LOG}"
}

@test "_load_r2_env respects explicit env overrides over env file" {
    export MATRIXOS_R2_ENV_FILE="${TEST_TMPDIR}/r2.env"
    cat > "${MATRIXOS_R2_ENV_FILE}" <<'EOF'
R2_ACCOUNT_ID=from-file
R2_OSTREE_BUCKET_NAME=bucket-from-file
EOF
    chmod 600 "${MATRIXOS_R2_ENV_FILE}"
    export R2_ACCOUNT_ID="from-env"
    export R2_OSTREE_BUCKET_NAME="bucket-from-env"

    _load_r2_env
    [ "${R2_ACCOUNT_ID}" = "from-env" ]
    [ "${R2_OSTREE_BUCKET_NAME}" = "bucket-from-env" ]
}

@test "_load_r2_env refuses symlink env file" {
    local real="${TEST_TMPDIR}/real.env"
    touch "${real}"
    export MATRIXOS_R2_ENV_FILE="${TEST_TMPDIR}/link.env"
    ln -s "${real}" "${MATRIXOS_R2_ENV_FILE}"

    run _load_r2_env
    [ "$status" -ne 0 ]
    [[ "$output" == *"symlink"* ]]

    # Dangling symlink must also be refused.
    rm -f "${real}"
    run _load_r2_env
    [ "$status" -ne 0 ]
    [[ "$output" == *"symlink"* ]]
}
