package filesystems

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	pycHeaderSize     = 16
	pycMinPEP552Magic = uint16(3392) // Python 3.7a4 (PEP 552, first 16-byte header)
	pycMtimeOffset    = 8
	pycTimestampFlag  = uint32(0)
)

// NormalizeTimestamps recursively sets the access and modification times of
// every file, symlink, and directory under root (including root itself) to t.
//
// Symlinks are updated without following them (equivalent to touch -h).
// Directories are updated in depth-first (deepest first) order so that
// touching children does not alter already-normalised parent timestamps.
func NormalizeTimestamps(root string, t time.Time) error {
	ts := []unix.Timespec{
		unix.NsecToTimespec(t.UnixNano()), // atime
		unix.NsecToTimespec(t.UnixNano()), // mtime
	}

	var dirs []string
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		// AT_SYMLINK_NOFOLLOW: set the timestamp on the symlink itself,
		// not its target. For regular files this flag is harmless.
		return unix.UtimesNanoAt(unix.AT_FDCWD, path, ts, unix.AT_SYMLINK_NOFOLLOW)
	}); err != nil {
		return fmt.Errorf("timestamp normalization failed: %w", err)
	}

	// Walk in reverse so deeper directories are touched first.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, dirs[i], ts, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fmt.Errorf("timestamp normalization of %s failed: %w", dirs[i], err)
		}
	}
	return nil
}

// NormalizePycTimestamps rewrites the source-mtime header field (bytes 8..11)
// of PEP 552 timestamp-based .pyc files under root to mtime (keeping the magic,
// flags, source size, and bytecode untouched). This prevents Python from
// treating every deployed .pyc as stale when OSTree sets /usr mtimes to 0.
func NormalizePycTimestamps(root string, mtime uint32) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() || filepath.Ext(d.Name()) != ".pyc" {
			return nil
		}
		return normalizePycFile(path, mtime)
	})
}

func normalizePycFile(path string, mtime uint32) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open pyc %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()

	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fmt.Errorf("fstat pyc %s: %w", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil
	}

	var hdr [pycHeaderSize]byte
	_, err = io.ReadFull(f, hdr[:])
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pyc header %s: %w", path, err)
	}
	if hdr[2] != '\r' || hdr[3] != '\n' ||
		binary.LittleEndian.Uint16(hdr[0:2]) < pycMinPEP552Magic ||
		binary.LittleEndian.Uint32(hdr[4:8]) != pycTimestampFlag ||
		binary.LittleEndian.Uint32(hdr[pycMtimeOffset:pycMtimeOffset+4]) == mtime {
		return nil
	}
	return writePycMtime(path, f, &st, mtime)
}

func writePycMtime(path string, rf *os.File, origStat *unix.Stat_t, mtime uint32) (retErr error) {
	const openFlags = unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	fd, err := unix.Open(path, openFlags, 0)
	if errors.Is(err, unix.EACCES) {
		origMode := origStat.Mode & 0o7777
		if chmodErr := unix.Fchmod(int(rf.Fd()), origMode|0o200); chmodErr != nil {
			return fmt.Errorf("fchmod pyc %s: %w", path, chmodErr)
		}
		defer func() {
			if restoreErr := unix.Fchmod(int(rf.Fd()), origMode); restoreErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("restore mode %s: %w", path, restoreErr))
			}
		}()
		fd, err = unix.Open(path, openFlags, 0)
	}
	if err != nil {
		return fmt.Errorf("open pyc %s for write: %w", path, err)
	}
	wf := os.NewFile(uintptr(fd), path)
	var st unix.Stat_t
	if err := unix.Fstat(int(wf.Fd()), &st); err != nil {
		_ = wf.Close()
		return fmt.Errorf("fstat pyc %s for write: %w", path, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Dev != origStat.Dev || st.Ino != origStat.Ino {
		_ = wf.Close()
		return fmt.Errorf("pyc %s changed concurrently while updating", path)
	}
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], mtime)
	_, writeErr := wf.WriteAt(buf[:], pycMtimeOffset)
	closeErr := wf.Close()
	if writeErr != nil {
		return fmt.Errorf("write pyc mtime %s: %w", path, writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close pyc %s: %w", path, closeErr)
	}
	return nil
}

func isUsableTmpfs(dir string, minBytes uint64) bool {
	if dir == "" {
		return false
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return false
	}
	var sfs unix.Statfs_t
	if err := unix.Statfs(dir, &sfs); err != nil {
		return false
	}
	if uint64(sfs.Type) != uint64(unix.TMPFS_MAGIC) || sfs.Bsize <= 0 {
		return false
	}
	hi, avail := bits.Mul64(sfs.Bavail, uint64(sfs.Bsize))
	if hi == 0 && avail < minBytes {
		return false
	}
	probe, err := os.CreateTemp(dir, ".matrixos-tmpfs-probe-*")
	if err != nil {
		return false
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true
}

// AvailableBytes returns the bytes available to unprivileged users on the
// filesystem containing path (saturating at math.MaxUint64).
func AvailableBytes(path string) (uint64, error) {
	var sfs unix.Statfs_t
	if err := unix.Statfs(path, &sfs); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", path, err)
	}
	if sfs.Bsize <= 0 {
		return 0, fmt.Errorf("statfs %s: invalid block size %d", path, sfs.Bsize)
	}
	hi, avail := bits.Mul64(sfs.Bavail, uint64(sfs.Bsize))
	if hi != 0 {
		return math.MaxUint64, nil
	}
	return avail, nil
}

// RamTmpDir returns a writable tmpfs directory with at least minBytes available,
// or "" if none is suitable. /dev/shm and /tmp are checked before os.TempDir()
// because QEMU rewrites literal TMPDIR=/tmp to disk-backed /var/tmp.
func RamTmpDir(minBytes uint64) string {
	seen := make(map[string]bool, 3)
	for _, raw := range []string{"/dev/shm", "/tmp", os.TempDir()} {
		dir := filepath.Clean(raw)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		if isUsableTmpfs(dir, minBytes) {
			return dir
		}
	}
	return ""
}

// QemuSnapshotTmpDir returns a RAM-backed tmpfs directory suitable for QEMU's
// TMPDIR (-snapshot overlay) and a cleanup callback (always non-nil).
// Because QEMU rewrites literal TMPDIR=/tmp to disk-backed /var/tmp, when
// RamTmpDir returns /tmp it uses fallbackSubdir (if strictly under /tmp/) or,
// when fallbackSubdir is empty, creates a temporary subdir under /tmp removed
// by cleanup.
func QemuSnapshotTmpDir(minBytes uint64, fallbackSubdir string) (string, func()) {
	noop := func() {}
	ramDir := RamTmpDir(minBytes)
	if ramDir != "/tmp" {
		return ramDir, noop
	}
	if fallbackSubdir != "" {
		clean := filepath.Clean(fallbackSubdir)
		if strings.HasPrefix(clean, "/tmp/") {
			return clean, noop
		}
		return "", noop
	}
	snapDir, err := os.MkdirTemp("/tmp", "matrixos-snap-*")
	if err != nil {
		return "", noop
	}
	return snapDir, func() { _ = os.RemoveAll(snapDir) }
}
