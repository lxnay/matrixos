#!/bin/bash
set -eu

# The dating scheme is determined by SEEDER_DATE_CADENCE (daily, subdaily, weekly, monthly).
# - daily:    YYYYMMDD of today.
# - subdaily: YYYYMMDD.NN incrementing from existing *-YYYYMMDD.NN chroots (01..99).
# - weekly:   YYYYMMDD anchored to the most recent Monday (default).
# - monthly:  YYYYMM01 anchored to the first day of the current month.
# When SEEDER_CHROOT_DATE is set, it is validated and returned verbatim so all
# seeders in a single run share the exact same subdaily version.
params_lib.get_chroot_date() {
    if [ -n "${SEEDER_CHROOT_DATE:-}" ]; then
        if [[ ! "${SEEDER_CHROOT_DATE}" =~ ^[0-9]{8}(\.[0-9]{2})?$ ]]; then
            echo "params_lib.get_chroot_date: invalid SEEDER_CHROOT_DATE '${SEEDER_CHROOT_DATE}'" >&2
            return 1
        fi
        echo "${SEEDER_CHROOT_DATE}"
        return 0
    fi

    local cadence="${SEEDER_DATE_CADENCE:-weekly}"
    case "${cadence}" in
        daily)
            date +%Y%m%d
            ;;
        subdaily)
            local today chroots_dir d name suffix num max=0 next
            today="$(date +%Y%m%d)"
            if [ -n "${SEEDER_CHROOTS_DIR:-}" ]; then
                chroots_dir="${SEEDER_CHROOTS_DIR}"
            elif [ -n "${MATRIXOS_DEV_DIR:-}" ]; then
                chroots_dir="${MATRIXOS_DEV_DIR%/}/out/seeder/chroots"
            else
                echo "params_lib.get_chroot_date: SEEDER_CHROOTS_DIR or MATRIXOS_DEV_DIR must be set for subdaily cadence" >&2
                return 1
            fi
            if [ -d "${chroots_dir}" ]; then
                for d in "${chroots_dir%/}"/*-"${today}".[0-9][0-9]; do
                    [ -d "${d}" ] && [ ! -L "${d}" ] || continue
                    name="$(basename "${d}")"
                    [[ "${name}" =~ ^.+-${today}\.([0-9]{2})$ ]] || continue
                    suffix="${BASH_REMATCH[1]}"
                    num=$((10#${suffix}))
                    if [ "${num}" -gt "${max}" ]; then
                        max="${num}"
                    fi
                done
            fi
            next=$((max + 1))
            if [ "${next}" -gt 99 ]; then
                echo "params_lib.get_chroot_date: subdaily sequence overflow (>99) for ${today}" >&2
                return 1
            fi
            printf '%s.%02d\n' "${today}" "${next}"
            ;;
        weekly)
            date -d "$(( $(date +%u) - 1 )) days ago" +%Y%m%d
            ;;
        monthly)
            date +%Y%m01
            ;;
        *)
            echo "params_lib.get_chroot_date: invalid SEEDER_DATE_CADENCE '${cadence}'" >&2
            return 1
            ;;
    esac
}

params_lib.get_chroot_seeder_done_flag_file() {
    local seeder_name="${1}"
    if [ -z "${seeder_name}" ]; then
        echo "get_chroot_seeder_done_flag_file: missing seeder name parameter" >&2
        return 1
    fi
    local chroot_dir="${2}"
    if [ -z "${chroot_dir}" ]; then
        echo "get_chroot_seeder_done_flag_file: missing chroot dir parameter" >&2
        return 1
    fi

    local prefix="${SEEDER_DONE_FLAG_FILE_PREFIX}"
    if [ -z "${prefix}" ]; then
        echo "get_chroot_seeder_done_flag_file: missing SEEDER_DONE_FLAG_FILE_PREFIX env var" >&2
        return 1
    fi
    local state_dir="${SEEDERS_PHASES_STATE_DIR}"
    if [ -z "${state_dir}" ]; then
        echo "get_chroot_seeder_done_flag_file: missing SEEDERS_PHASES_STATE_DIR env var" >&2
        return 1
    fi
    local seeder_done_flag_file="${state_dir}/${prefix}"

    local flag_path="${chroot_dir%/}${seeder_done_flag_file}_${seeder_name}"
    echo "${flag_path}"
}