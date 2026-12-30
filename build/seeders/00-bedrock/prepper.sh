#!/bin/bash
# prepper.sh - Execute a prep script outside of the chroot, before the chroot is
#              ready to chroot into.
#
# These are the env variables that are made available to this prepper executable.
#
# CHROOT_DIR=/path/to/chroot
# The directory path to a chroot. Path can even be non-existent. Each prepper is
# tasked to decide what to do with it. The goal is to do whatever is necessary to
# prep CHROOT_DIR for chrooting and executing chroot.sh (the in-chroot seeder script).
#
# DOWNLOAD_DIR=
# The directory path in which files should be downloaded (e.g. stage3 files).
#
# CHROOT_RESUME=<*/1>
# If set to 1, it tells the prepper to prepare the chroot so that chroot.sh can resume
# the execution from the last checkpoint. If there's any difference at all, between resuming
# or not in your workflow.
#
# STAGE3_FILE=/path/to/stage3.tarball.xz.something
# If set, defines the stage3 tarball to use or has been used (if the prepper is not the
# first one).
#
# STAGE3_URL=https://path/to/a/stage3/download/url/of/sorts
# If set, defines the Gentoo stage3 URL that must be used to download a stage3 file.
# It can be also a URL pointing to a file name (in its content) that should be downloaded
# afterwards.
#
# SEEDER_OVERLAY_GIT_REPO
# The Git repository URL for the seeder overlay, which is a repository containing the ebuilds
# and configs for the seeder. This is used by the chroot scripts to setup the
# Portage overlay for the seeder.
#
# DEFAULT_PRIVATE_GIT_REPO_PATH
# The directory path to the private git repository. This directory is expected to
# be already empty at this stage.
#
# SEEDER_BUILD_METADATA_FILE=/usr/share/matrixos/metadata/build
# The file path to the build metadata file. This file is used to store important metadata
# about the build, such as the stage3 file used, the release version of the seed, and more.
#
# SEEDER_GPG_KEYS_DIR=/path/to/seeder/gpg/keys
# The directory path in which the seeder's GPG keys are stored. These keys are
# used for verifying the integrity of downloaded files, such as stage3 tarballs.
#
# SEEDER_LOCK_DIR=/path/to/seeder/locks
# The directory path in which seeder locks are stored. Seeder locks are used to coordinate
# between multiple seeder processes that might be running concurrently, to avoid conflicts.
#
# SEEDER_LOCK_WAIT_SECS=number_of_seconds
# The number of seconds to wait for acquiring a seeder lock before giving up. This is
# used to prevent seeder processes from waiting indefinitely in case of a deadlock or other issues.
#
# SEEDER_DONE_FLAG_FILE_PREFIX
# The prefix for the seeder done flag file, which is used by the chroot.sh scripts
# to determine if a seeder has completed its process and the chroot is in a state
# that can be used as a base for derived seeders.
#
# PREPPERS_PHASES_STATE_DIR=/path/to/preppers/phases/state
# The directory path in which prepper phase state files are stored. These files are used to
# keep track of which prepper phases have been completed, to allow resuming the prepper execution.
# This path is relative to the seed chroot dir.
#
# SEEDER_DATE_CADENCE
# The cadence at which seeder chroots are versioned. This is used to determine the
# name of the chroot directory for the seeder, and to determine when to create a new
# chroot or reuse an existing one.
#
set -eu

_prepper_dir="$(dirname "${0}")"
_seeders_dir="$(dirname "${_prepper_dir}")"
_seeder_name="$(basename "${_prepper_dir}")"

source "${MATRIXOS_DEV_DIR}"/build/seeders/lib/preppers_lib.sh


download_latest_stage3() {
    local url="${1}"
    local filename=
    filename=$(basename "${url}")
    local download_dir=
    download_dir="$(preppers_lib.get_download_dir)"
    local download_path="${download_dir}/${filename}"

    echo "Downloading from ${url} ..."
    wget --quiet "${url}" -O "${download_path}"
    preppers_lib.gpg_verify_embedded_signature_file "${download_path}"

    # If filename ends with .txt it's probably containing the real file name to
    # download.
    if [[ "${filename}" == *.txt ]]; then
        echo "The filename ends with .txt, reading contents ..."
        local contents_path="${download_path}.contents"
        preppers_lib.gpg_decrypt_file "${download_path}" "${contents_path}"
        local stage3_rel_path=
        stage3_rel_path=$(awk '/^[^#]/ {print $1; exit}' "${contents_path}")
        if [ -z "${stage3_rel_path}" ]; then
            echo "Unable to find stage3 filename in ${contents_path}" >&2
            return 1
        fi

        local base_url=
        base_url=$(dirname "${url}")
        url="${base_url}/${stage3_rel_path}"
        filename=$(basename "${url}")
        download_path="${download_dir}/${filename}"

        local tmp_file=
        tmp_file=$(preppers_lib.create_temp_file "${download_dir}" "${filename}")
        local tmp_asc_file=
        tmp_asc_file=$(preppers_lib.create_temp_file "${download_dir}" "${filename}.asc")

        if [ ! -f "${download_path}" ] || [ ! -f "${download_path}.asc" ]; then
            echo "Downloading real stage3 from ${url} ..."

            wget --quiet "${url}" -O "${tmp_file}"
            mv "${tmp_file}" "${download_path}"

            wget --quiet "${url}.asc" -O "${tmp_asc_file}"
            mv "${tmp_asc_file}" "${download_path}.asc"
        else
            echo "${download_path}* already existing." >&2
        fi
    fi

    # Communicate through side effects to the caller.
    STAGE3_FILE="${download_path}"
}

unpack_stage3_file() {
    local stage3_file="${1}"
    local unpack_dir="${2}"
    echo "Unpacking stage3 file ${stage3_file} to ${unpack_dir} ..."
    # Preserve modes (setuid/setgid/sticky), extended attributes including
    # security.capability, and numeric UIDs/GIDs. Exclude device nodes inside
    # /dev because mknod fails with EPERM in unprivileged user namespaces;
    # build/init/init.sh populates /dev at runtime.
    tar -xpf "${stage3_file}" \
        --xattrs-include='*.*' \
        --numeric-owner \
        --exclude='./dev/?*' \
        --exclude='dev/?*' \
        -C "${unpack_dir}"
}

bedrock_prepper.prepare_rootfs() {
    if [ -z "${STAGE3_FILE}" ]; then
        download_latest_stage3 "${STAGE3_URL}"
    fi
    if [ -z "${STAGE3_FILE}" ]; then
        echo "[${_seeder_name}] Unable to determine the stage3 file to work with." >&2
        return 1
    fi

    echo "[${_seeder_name}] Verifying stage3 file ${STAGE3_FILE} ..."
    preppers_lib.gpg_verify_file "${STAGE3_FILE}"
    unpack_stage3_file "${STAGE3_FILE}" "${CHROOT_DIR}"
}

bedrock_prepper.create_build_metadata() {
    preppers_lib.create_build_metadata_file "${CHROOT_DIR}" "${CHROOT_DIR}"
}

main() {
    preppers_lib.sanity_check_chroot_dir "${CHROOT_DIR}" "${CHROOT_RESUME}" "${_seeder_name}"

    local prep_phases=(
        bedrock_prepper.prepare_rootfs
        bedrock_prepper.create_build_metadata
    )
    local phase_f=
    for phase_f in "${prep_phases[@]}"; do
        local phase_name="${_seeder_name}/${phase_f}"

        if ! preppers_lib.is_prep_phase_done "${CHROOT_DIR}" "${phase_name}"; then
            echo "[${_seeder_name}] Executing prep phase: ${phase_f} ..."
            "${phase_f}"
            preppers_lib.touch_done_prep_phase "${CHROOT_DIR}" "${phase_name}"
        else
            echo "[${_seeder_name}] ${phase_f} already finished."
        fi
    done
}

main "${@}"
