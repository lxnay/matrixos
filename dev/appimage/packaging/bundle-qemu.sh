#!/bin/bash
# bundle-qemu.sh - Bundle headless qemu-system-x86_64, qemu-img, zstd, firmware, and non-glibc libs.
set -eu

if [[ "${#}" -lt 1 ]]; then
    echo "Usage: ${0} <destdir>" >&2
    exit 1
fi

DESTDIR="${1}"
QEMU_BIN="$(command -v qemu-system-x86_64 || true)"
if [[ -z "${QEMU_BIN}" ]]; then
    echo "ERROR: qemu-system-x86_64 not found." >&2
    exit 1
fi
QEMU_IMG_BIN="$(command -v qemu-img || true)"
if [[ -z "${QEMU_IMG_BIN}" ]]; then
    echo "ERROR: qemu-img not found." >&2
    exit 1
fi
ZSTD_BIN="$(command -v zstd || true)"
if [[ -z "${ZSTD_BIN}" ]]; then
    echo "ERROR: zstd not found." >&2
    exit 1
fi

mkdir -p -- "${DESTDIR}/usr/bin" "${DESTDIR}/usr/lib/qemu-libs" "${DESTDIR}/usr/share/qemu"
cp -L -- "${QEMU_BIN}" "${DESTDIR}/usr/bin/qemu-system-x86_64.real"
chmod 0755 -- "${DESTDIR}/usr/bin/qemu-system-x86_64.real"
cp -L -- "${QEMU_IMG_BIN}" "${DESTDIR}/usr/bin/qemu-img.real"
chmod 0755 -- "${DESTDIR}/usr/bin/qemu-img.real"
cp -L -- "${ZSTD_BIN}" "${DESTDIR}/usr/bin/zstd.real"
chmod 0755 -- "${DESTDIR}/usr/bin/zstd.real"

# Copy BIOS/option ROM firmware, dereferencing Debian's ../seabios and ../ipxe symlinks.
if [[ -d /usr/share/qemu ]]; then
    cp -rL -- /usr/share/qemu/. "${DESTDIR}/usr/share/qemu/"
fi
dangling="$(find "${DESTDIR}/usr/share/qemu" -xtype l || true)"
if [[ -n "${dangling}" ]]; then
    echo "ERROR: dangling firmware symlinks in bundled qemu dir:" >&2
    echo "${dangling}" >&2
    exit 1
fi

# Copy non-base shared libraries so host glibc/ld-linux stay native.
_is_base_lib() {
    local base="${1}"
    case "${base}" in
        linux-vdso.so*|ld-linux-*.so*|libc.so*|libm.so*|libdl.so*|libpthread.so*|librt.so*|libresolv.so*)
            return 0
            ;;
        *)
            return 1
            ;;
    esac
}

for bin in "${QEMU_BIN}" "${QEMU_IMG_BIN}" "${ZSTD_BIN}"; do
    while read -r lib; do
        if [[ -z "${lib}" ]] || [[ ! -f "${lib}" ]]; then
            continue
        fi
        base="$(basename -- "${lib}")"
        if _is_base_lib "${base}"; then
            continue
        fi
        if [[ ! -e "${DESTDIR}/usr/lib/qemu-libs/${base}" ]]; then
            cp -L -- "${lib}" "${DESTDIR}/usr/lib/qemu-libs/${base}"
        fi
    done < <(ldd "${bin}" | awk '/=> \// {print $3}')
done

_write_wrapper() {
    local wrapper_name="${1}"
    local real_name="${2}"
    local host_name="${3}"
    local override_env="${4}"
    local extra_args="${5:-}"
    local dst="${DESTDIR}/usr/bin/${wrapper_name}"
    cat > "${dst}" <<EOF
#!/bin/bash
set -eu
SELF_DIR="\$(dirname -- "\$(realpath -- "\${0}")")"
BUNDLE_ROOT="\$(dirname -- "\${SELF_DIR}")"
BUNDLED_BIN="\${SELF_DIR}/${real_name}"
LIB_DIR="\${BUNDLE_ROOT}/lib/qemu-libs"
EOF
    if [[ -n "${extra_args}" ]]; then
        cat >> "${dst}" <<EOF
FW_DIR="\${BUNDLE_ROOT}/share/qemu"
EOF
    fi
    cat >> "${dst}" <<EOF

if [[ "\${${override_env}:-0}" != "1" ]] && [[ -x "\${BUNDLED_BIN}" ]]; then
    if LD_LIBRARY_PATH="\${LIB_DIR}\${LD_LIBRARY_PATH:+:\${LD_LIBRARY_PATH}}" \\
        "\${BUNDLED_BIN}" --version >/dev/null 2>&1; then
        export LD_LIBRARY_PATH="\${LIB_DIR}\${LD_LIBRARY_PATH:+:\${LD_LIBRARY_PATH}}"
        exec "\${BUNDLED_BIN}"${extra_args:+ ${extra_args}} "\${@}"
    fi
fi

if command -v "${host_name}" >/dev/null 2>&1; then
    exec "${host_name}" "\${@}"
fi

echo "ERROR: neither bundled ${host_name} nor host ${host_name} is usable." >&2
exit 1
EOF
    chmod 0755 -- "${dst}"
}

_write_wrapper "matrixos-qemu" "qemu-system-x86_64.real" "qemu-system-x86_64" "MATRIXOS_USE_HOST_QEMU" '-L "${FW_DIR}"'
_write_wrapper "matrixos-qemu-img" "qemu-img.real" "qemu-img" "MATRIXOS_USE_HOST_QEMU"
_write_wrapper "matrixos-zstd" "zstd.real" "zstd" "MATRIXOS_USE_HOST_ZSTD"

echo "Bundled QEMU + qemu-img + zstd into ${DESTDIR} (libs: $(find "${DESTDIR}/usr/lib/qemu-libs" -type f | wc -l))"
