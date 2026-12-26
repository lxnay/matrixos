#!/bin/bash
# bundle-qemu.sh - Bundle headless qemu-system-x86_64, qemu-img, firmware, and non-glibc libs.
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

mkdir -p "${DESTDIR}/usr/bin" "${DESTDIR}/usr/lib/qemu-libs" "${DESTDIR}/usr/share/qemu"
cp -L -- "${QEMU_BIN}" "${DESTDIR}/usr/bin/qemu-system-x86_64.real"
chmod 0755 "${DESTDIR}/usr/bin/qemu-system-x86_64.real"
cp -L -- "${QEMU_IMG_BIN}" "${DESTDIR}/usr/bin/qemu-img.real"
chmod 0755 "${DESTDIR}/usr/bin/qemu-img.real"

# Copy BIOS/option ROM firmware, dereferencing Debian's ../seabios and ../ipxe symlinks.
if [[ -d /usr/share/qemu ]]; then
    cp -rL /usr/share/qemu/. "${DESTDIR}/usr/share/qemu/"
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

for bin in "${QEMU_BIN}" "${QEMU_IMG_BIN}"; do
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

cat > "${DESTDIR}/usr/bin/matrixos-qemu" <<'EOF'
#!/bin/bash
set -eu
SELF_DIR="$(dirname -- "$(realpath -- "${0}")")"
BUNDLE_ROOT="$(dirname "${SELF_DIR}")"
BUNDLED_QEMU="${SELF_DIR}/qemu-system-x86_64.real"
LIB_DIR="${BUNDLE_ROOT}/lib/qemu-libs"
FW_DIR="${BUNDLE_ROOT}/share/qemu"

if [[ "${MATRIXOS_USE_HOST_QEMU:-0}" != "1" ]] && [[ -x "${BUNDLED_QEMU}" ]]; then
    if LD_LIBRARY_PATH="${LIB_DIR}${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}" \
        "${BUNDLED_QEMU}" --version >/dev/null 2>&1; then
        export LD_LIBRARY_PATH="${LIB_DIR}${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}"
        exec "${BUNDLED_QEMU}" -L "${FW_DIR}" "${@}"
    fi
fi

if command -v qemu-system-x86_64 >/dev/null 2>&1; then
    exec qemu-system-x86_64 "${@}"
fi

echo "ERROR: neither bundled QEMU nor host qemu-system-x86_64 is usable." >&2
exit 1
EOF
chmod 0755 "${DESTDIR}/usr/bin/matrixos-qemu"

cat > "${DESTDIR}/usr/bin/matrixos-qemu-img" <<'EOF'
#!/bin/bash
set -eu
SELF_DIR="$(dirname -- "$(realpath -- "${0}")")"
BUNDLE_ROOT="$(dirname -- "${SELF_DIR}")"
BUNDLED_QEMU_IMG="${SELF_DIR}/qemu-img.real"
LIB_DIR="${BUNDLE_ROOT}/lib/qemu-libs"

if [[ "${MATRIXOS_USE_HOST_QEMU:-0}" != "1" ]] && [[ -x "${BUNDLED_QEMU_IMG}" ]]; then
    if LD_LIBRARY_PATH="${LIB_DIR}${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}" \
        "${BUNDLED_QEMU_IMG}" --version >/dev/null 2>&1; then
        export LD_LIBRARY_PATH="${LIB_DIR}${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}"
        exec "${BUNDLED_QEMU_IMG}" "${@}"
    fi
fi

if command -v qemu-img >/dev/null 2>&1; then
    exec qemu-img "${@}"
fi

echo "ERROR: neither bundled qemu-img nor host qemu-img is usable." >&2
exit 1
EOF
chmod 0755 "${DESTDIR}/usr/bin/matrixos-qemu-img"
echo "Bundled QEMU + qemu-img into ${DESTDIR} (libs: $(find "${DESTDIR}/usr/lib/qemu-libs" -type f | wc -l))"