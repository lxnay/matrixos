package filesystems

import (
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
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
