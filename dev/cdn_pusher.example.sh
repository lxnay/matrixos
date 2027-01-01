#!/bin/bash
set -e

if [ -f /etc/profile ]; then
    source /etc/profile
fi
set -eu

# Local directory paths.
if [ -z "${MATRIXOS_DEV_DIR:-}" ]; then
    _script_parent="$(realpath "$(dirname "${0}")/..")"
    if [ -e "${_script_parent}/.matrixos" ]; then
        MATRIXOS_DEV_DIR="${_script_parent}"
    else
        MATRIXOS_DEV_DIR="/matrixos"
    fi
    unset _script_parent
fi

LOCAL_OSTREE_REPO="${MATRIXOS_DEV_DIR}/ostree/repo"
OSTREE_PUSH_STAMP_NAME=".last-r2-push"
OSTREE_FULL_SYNC_STAMP_NAME=".last-r2-full-sync"
LOCAL_IMAGES_DIR="${MATRIXOS_DEV_DIR}/out/images"
INDEX_FILE="${LOCAL_IMAGES_DIR}/index.html"
LATEST_FILE="${LOCAL_IMAGES_DIR}/LATEST"

# Safely load allowlisted R2_* key=value pairs without executing shell code.
# Explicit environment variables take precedence over values from the env file.
# Kept self-contained so this example script can be copied anywhere standalone.
_load_r2_env() {
    local env_file="${MATRIXOS_R2_ENV_FILE:-${XDG_CONFIG_HOME:-${HOME}/.config}/matrixos/r2.env}"
    if [ -z "${env_file}" ]; then
        return 0
    fi
    if [ -L "${env_file}" ]; then
        echo "ERROR: refusing symlink R2 env file: ${env_file}" >&2
        return 1
    fi
    if [ ! -f "${env_file}" ]; then
        return 0
    fi
    local mode=""
    mode="$(stat -c '%a' "${env_file}" 2>/dev/null || true)"
    if [ -n "${mode}" ] && [ $((8#${mode} & 0077)) -ne 0 ]; then
        echo "WARNING: ${env_file} has permissive mode ${mode}; recommended: chmod 600" >&2
    fi

    local line="" key="" val=""
    while IFS= read -r line || [ -n "${line}" ]; do
        line="${line%$'\r'}"
        case "${line}" in
            ""|\#*) continue ;;
        esac
        if [[ ! "${line}" =~ ^(R2_ACCOUNT_ID|R2_BUCKET_NAME|R2_ACCESS_KEY_ID|R2_SECRET_ACCESS_KEY|R2_OSTREE_BUCKET_NAME|R2_OSTREE_ACCESS_KEY_ID|R2_OSTREE_SECRET_ACCESS_KEY|R2_IMAGES_BUCKET_NAME|R2_IMAGES_ACCESS_KEY_ID|R2_IMAGES_SECRET_ACCESS_KEY)=(.*)$ ]]; then
            continue
        fi
        key="${BASH_REMATCH[1]}"
        val="${BASH_REMATCH[2]}"
        if [[ "${val}" =~ ^\"(.*)\"$ ]]; then
            val="${BASH_REMATCH[1]}"
        elif [[ "${val}" =~ ^\'(.*)\'$ ]]; then
            val="${BASH_REMATCH[1]}"
        fi
        if [ -z "${!key:-}" ]; then
            export "${key}=${val}"
        fi
    done < "${env_file}"
}

prepare_latest_file() {
    echo "generating LATEST file..."
    # Find the latest version (YYYYMMDD or YYYYMMDD.NN) from compressed raw image files
    local latest_date
    latest_date=$(find "${LOCAL_IMAGES_DIR}" -maxdepth 1 -type f \
        \( -name "*.img.zst" -o -name "*.img.zstd" -o -name "*.img.xz" \) \
        -printf "%f\n" | sed -nE 's/.*-([0-9]{8}(\.[0-9]{2})?)\.img\.(zst|zstd|xz)$/\1/p' | LC_ALL=C sort -r | head -n 1 || true)

    if [ -n "${latest_date}" ]; then
        find "${LOCAL_IMAGES_DIR}" -maxdepth 1 -type f \
            \( -name "*-${latest_date}.img.zst" -o -name "*-${latest_date}.img.zstd" -o -name "*-${latest_date}.img.xz" \) \
            -printf "%f\n" | sort > "${LATEST_FILE}"
    else
        : > "${LATEST_FILE}"
    fi
    echo "LATEST file generated."
}

prepare_index_html() {
    echo "generating index.html..."
    # Start HTML Header (Dark Mode style)
    cat > "${INDEX_FILE}" <<EOF
<!DOCTYPE html>
<html>
<head>
    <title>MatrixOS Images</title>
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <style>
        body { font-family: monospace; background: #1a1a1a; color: #ddd; padding: 20px; }
        h1 { color: #00ff00; border-bottom: 1px solid #444; padding-bottom: 10px; }
        a { text-decoration: none; color: #4da6ff; display: block; padding: 5px 0; }
        a:hover { color: #fff; text-decoration: underline; }
        .size { color: #888; float: right; }
        .item { border-bottom: 1px solid #333; padding: 8px 0; }
    </style>
</head>
<body>
    <h1>Index of /</h1>
    <div class="list">
EOF

    # Loop through files and add them to the list
    # We use 'stat' to get file size in human readable format
    find "${LOCAL_IMAGES_DIR}" -maxdepth 1 -type f ! -name "index.html" | sort | while read -r filepath; do
        local filename=$(basename "${filepath}")
        local filesize=$(ls -lh "${filepath}" | awk '{print $5}')

        echo "        <div class='item'>" >> "${INDEX_FILE}"
        echo "            <a href=\"${filename}\">${filename} <span class='size'>${filesize}</span></a>" >> "${INDEX_FILE}"
        echo "        </div>" >> "${INDEX_FILE}"
    done

    # Close HTML
    cat >> "${INDEX_FILE}" <<EOF
    </div>
    <p style="color: #666; margin-top: 20px;">Generated at $(date)</p>
</body>
</html>
EOF

    echo "index.html generated."
}

push_cloudflare_images() {
    (
        echo "Pushing images at ${LOCAL_IMAGES_DIR} to Cloudflare R2 ..."
        _load_r2_env || exit 1
        R2_ACCOUNT_ID="${R2_ACCOUNT_ID:-__INSERT_R2_ACCOUNT_ID__}"
        R2_ACCESS_KEY_ID="${R2_IMAGES_ACCESS_KEY_ID:-${R2_ACCESS_KEY_ID:-__INSERT_R2_ACCESS_KEY_ID__}}"
        R2_SECRET_ACCESS_KEY="${R2_IMAGES_SECRET_ACCESS_KEY:-${R2_SECRET_ACCESS_KEY:-__INSERT_R2_SECRET_ACCESS_KEY__}}"
        R2_BUCKET_NAME="${R2_IMAGES_BUCKET_NAME:-${R2_BUCKET_NAME:-__INSERT_R2_BUCKET_NAME__}}"
        export RCLONE_CONFIG_R2_TYPE="s3"
        export RCLONE_CONFIG_R2_PROVIDER="Cloudflare"
        export RCLONE_CONFIG_R2_ACCESS_KEY_ID="${R2_ACCESS_KEY_ID}"
        export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="${R2_SECRET_ACCESS_KEY}"
        export RCLONE_CONFIG_R2_ENDPOINT="https://${R2_ACCOUNT_ID}.r2.cloudflarestorage.com"
        export RCLONE_CONFIG_R2_ACL="private"
        rclone sync "${LOCAL_IMAGES_DIR}" "r2:${R2_BUCKET_NAME}" \
            --transfers 8 \
            --check-first \
            --fast-list \
            --quiet
        echo "Push from ${LOCAL_IMAGES_DIR} to Cloudflare R2 ${R2_BUCKET_NAME} DONE!"
    )
}

_should_full_sync_ostree() {
    local full_sync="${MATRIXOS_R2_FULL_SYNC:-auto}"
    local full_sync_days="${MATRIXOS_R2_FULL_SYNC_DAYS:-30}"
    if ! [[ "${full_sync_days}" =~ ^[1-9][0-9]*$ ]]; then
        full_sync_days=30
    fi

    if [ "${full_sync}" = "1" ]; then
        return 0
    fi
    if [ ! -f "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}" ]; then
        return 0
    fi
    if [ "${full_sync}" = "0" ]; then
        return 1
    fi
    if [ ! -f "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}" ]; then
        return 0
    fi
    find "${LOCAL_OSTREE_REPO}" -maxdepth 1 -name "${OSTREE_FULL_SYNC_STAMP_NAME}" \
        -mtime "+$((full_sync_days - 1))" | grep -q .
}

_push_cloudflare_ostree_objects() {
    local mode="${1:-}"
    if [ -z "${mode}" ]; then
        if _should_full_sync_ostree; then
            mode="full"
        else
            mode="incremental"
        fi
    fi

    mkdir -p "${LOCAL_OSTREE_REPO}/objects" "${LOCAL_OSTREE_REPO}/deltas" || return 1

    # Incremental mode (default): zero R2 bucket LIST calls — upload only files
    # whose ctime advanced since the last successful push (catches atomic ostree
    # renames from tmp/ and mtime-preserving pull-local/cp -a imports).
    if [ "${mode}" = "incremental" ]; then
        local new_files=""
        new_files="$(mktemp)" || return 1
        local rc=0
        if (cd "${LOCAL_OSTREE_REPO}" && find objects deltas -type f -cnewer "${OSTREE_PUSH_STAMP_NAME}" -print) > "${new_files}"; then
            if [ -s "${new_files}" ]; then
                rclone copy "${LOCAL_OSTREE_REPO}" "r2:${R2_BUCKET_NAME}" \
                    --files-from-raw "${new_files}" \
                    --no-traverse \
                    --transfers 64 \
                    --quiet || rc=$?
            else
                echo "No new objects or deltas since last push; skipping upload."
            fi
        else
            rc=$?
        fi
        rm -f -- "${new_files}"
        return "${rc}"
    fi

    # Full sync (first push or MATRIXOS_R2_FULL_SYNC=1 for periodic GC):
    # removes objects/deltas pruned locally past KeepObjectsYoungerThan.
    local obj=
    for obj in objects deltas; do
        rclone sync "${LOCAL_OSTREE_REPO}/${obj}" "r2:${R2_BUCKET_NAME}/${obj}" \
            --delete-during \
            --size-only \
            --transfers 128 \
            --checkers 128 \
            --immutable \
            --fast-list \
            --quiet || return 1
    done
}

_push_cloudflare_ostree_metadata() {
    rclone sync "${LOCAL_OSTREE_REPO}" "r2:${R2_BUCKET_NAME}" \
        --exclude "objects/**" \
        --exclude "deltas/**" \
        --exclude "summary" \
        --exclude "summary.sig" \
        --exclude ".lock" \
        --exclude "${OSTREE_PUSH_STAMP_NAME}" \
        --exclude "${OSTREE_PUSH_STAMP_NAME}.*" \
        --exclude "${OSTREE_FULL_SYNC_STAMP_NAME}" \
        --exclude "tmp/**" \
        --fast-list \
        --delete-during \
        --quiet
}

push_cloudflare_ostree() {
    (
        echo "Pushing ostree repo at ${LOCAL_OSTREE_REPO} to Cloudflare R2 ..."
        _load_r2_env || exit 1
        R2_ACCOUNT_ID="${R2_ACCOUNT_ID:-__INSERT_R2_ACCOUNT_ID__}"
        R2_ACCESS_KEY_ID="${R2_OSTREE_ACCESS_KEY_ID:-${R2_ACCESS_KEY_ID:-__INSERT_R2_ACCESS_KEY_ID__}}"
        R2_SECRET_ACCESS_KEY="${R2_OSTREE_SECRET_ACCESS_KEY:-${R2_SECRET_ACCESS_KEY:-__INSERT_R2_SECRET_ACCESS_KEY__}}"
        R2_BUCKET_NAME="${R2_OSTREE_BUCKET_NAME:-${R2_BUCKET_NAME:-__INSERT_R2_BUCKET_NAME__}}"
        export RCLONE_CONFIG_R2_TYPE="s3"
        export RCLONE_CONFIG_R2_PROVIDER="Cloudflare"
        export RCLONE_CONFIG_R2_ACCESS_KEY_ID="${R2_ACCESS_KEY_ID}"
        export RCLONE_CONFIG_R2_SECRET_ACCESS_KEY="${R2_SECRET_ACCESS_KEY}"
        export RCLONE_CONFIG_R2_ENDPOINT="https://${R2_ACCOUNT_ID}.r2.cloudflarestorage.com"
        export RCLONE_CONFIG_R2_ACL="private"

        # Capture start timestamp before scanning/uploading so files created
        # mid-push are never skipped, and promote it only after summary{,.sig}.
        local stamp="${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}"
        local start_stamp=""
        start_stamp="$(mktemp "${LOCAL_OSTREE_REPO}/${OSTREE_PUSH_STAMP_NAME}.XXXXXX")" || exit 1
        trap 'rm -f -- "${start_stamp}"' EXIT
        trap 'exit 130' INT
        trap 'exit 143' TERM

        # Sync is ok because this repo persists history of objects for 2 months.
        # See matrixos.git config to confirm.
        local sync_mode="incremental"
        if _should_full_sync_ostree; then
            sync_mode="full"
        fi
        _push_cloudflare_ostree_objects "${sync_mode}" || exit 1
        echo "Push from ${LOCAL_OSTREE_REPO}/objects to Cloudflare R2 ${R2_BUCKET_NAME}/objects DONE!"

        echo "Pushing the refs, config, other metadata, excluding summary to ${R2_BUCKET_NAME} Cloudflare R2 ..."
        _push_cloudflare_ostree_metadata || exit 1
        echo "Push from ${LOCAL_OSTREE_REPO} (refs, config, other metadata) to Cloudflare R2 ${R2_BUCKET_NAME} DONE!"

        echo "Atomic switch, uploading the summary{,.sig} file to ${R2_BUCKET_NAME} Cloudflare R2 ..."
        rclone copy "${LOCAL_OSTREE_REPO}/summary" "r2:${R2_BUCKET_NAME}" \
            --quiet \
            --s3-no-check-bucket || exit 1
        if [[ -f "${LOCAL_OSTREE_REPO}/summary.sig" ]]; then
            rclone copy "${LOCAL_OSTREE_REPO}/summary.sig" "r2:${R2_BUCKET_NAME}" \
            --quiet \
            --s3-no-check-bucket || exit 1
        fi
        if [ "${sync_mode}" = "full" ]; then
            cp -p -- "${start_stamp}" "${LOCAL_OSTREE_REPO}/${OSTREE_FULL_SYNC_STAMP_NAME}" || exit 1
        fi
        mv -f -- "${start_stamp}" "${stamp}" || exit 1
        echo "Push from ${LOCAL_OSTREE_REPO} summary files to Cloudflare R2 ${R2_BUCKET_NAME} DONE!"
    )
}


main() {
    local built_releases="${MATRIXOS_BUILT_RELEASES:-}"
    if [ -n "${built_releases}" ]; then
        echo "Pushing built releases: ${built_releases} ..."
        push_cloudflare_ostree
    else
        echo "WARNING: No new releases were built. Not pushing!" >&2
    fi

    local built_images="${MATRIXOS_BUILT_IMAGES:-0}"
    if [ "${built_images}" = "1" ]; then
        echo "Pushing built images: ${built_images} ..."
        prepare_latest_file
        prepare_index_html
        push_cloudflare_images
    else
        echo "WARNING: No new images were built. Not pushing!" >&2
    fi
}

main "${@}"
