package filesystems

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// lstatTimes returns atime and mtime for path without following symlinks.
func lstatTimes(t *testing.T, path string) (atime, mtime time.Time) {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}
	return time.Unix(stat.Atim.Sec, stat.Atim.Nsec), time.Unix(stat.Mtim.Sec, stat.Mtim.Nsec)
}

func TestNormalizeTimestamps_RegularFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(f, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}

	target := time.Unix(1, 0)
	if err := NormalizeTimestamps(dir, target); err != nil {
		t.Fatal(err)
	}

	_, mtime := lstatTimes(t, f)
	if !mtime.Equal(target) {
		t.Errorf("file mtime = %v, want %v", mtime, target)
	}
	_, dirMtime := lstatTimes(t, dir)
	if !dirMtime.Equal(target) {
		t.Errorf("dir mtime = %v, want %v", dirMtime, target)
	}
}

func TestNormalizeTimestamps_Symlink(t *testing.T) {
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real")
	if err := os.WriteFile(realFile, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink("real", link); err != nil {
		t.Fatal(err)
	}

	target := time.Unix(1, 0)
	if err := NormalizeTimestamps(dir, target); err != nil {
		t.Fatal(err)
	}

	// The symlink itself should have the normalised timestamp.
	_, linkMtime := lstatTimes(t, link)
	if !linkMtime.Equal(target) {
		t.Errorf("symlink mtime = %v, want %v", linkMtime, target)
	}
	// The real file behind the symlink should also be normalised.
	_, realMtime := lstatTimes(t, realFile)
	if !realMtime.Equal(target) {
		t.Errorf("real file mtime = %v, want %v", realMtime, target)
	}
}

func TestNormalizeTimestamps_NestedDirs(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(sub, "deep.txt")
	if err := os.WriteFile(f, []byte("deep"), 0644); err != nil {
		t.Fatal(err)
	}

	target := time.Unix(1, 0)
	if err := NormalizeTimestamps(root, target); err != nil {
		t.Fatal(err)
	}

	// Check every directory in the chain plus the file.
	for _, p := range []string{
		root,
		filepath.Join(root, "a"),
		filepath.Join(root, "a", "b"),
		sub,
		f,
	} {
		_, mtime := lstatTimes(t, p)
		if !mtime.Equal(target) {
			t.Errorf("%s mtime = %v, want %v", p, mtime, target)
		}
	}
}

func TestNormalizeTimestamps_EmptyDir(t *testing.T) {
	dir := t.TempDir()
	target := time.Unix(42, 0)
	if err := NormalizeTimestamps(dir, target); err != nil {
		t.Fatal(err)
	}

	_, mtime := lstatTimes(t, dir)
	if !mtime.Equal(target) {
		t.Errorf("empty dir mtime = %v, want %v", mtime, target)
	}
}

func TestNormalizeTimestamps_BrokenSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "broken")
	if err := os.Symlink("nonexistent", link); err != nil {
		t.Fatal(err)
	}

	target := time.Unix(1, 0)
	if err := NormalizeTimestamps(dir, target); err != nil {
		t.Fatal(err)
	}

	// Even a broken symlink should have its own timestamp set.
	_, linkMtime := lstatTimes(t, link)
	if !linkMtime.Equal(target) {
		t.Errorf("broken symlink mtime = %v, want %v", linkMtime, target)
	}
}

func TestNormalizeTimestamps_NonexistentRoot(t *testing.T) {
	err := NormalizeTimestamps("/tmp/does-not-exist-normalize-test", time.Unix(1, 0))
	if err == nil {
		t.Fatal("expected error for nonexistent root")
	}
}

func TestNormalizeTimestamps_CustomTime(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "file")
	if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}

	target := time.Date(2020, 6, 15, 12, 0, 0, 0, time.UTC)
	if err := NormalizeTimestamps(dir, target); err != nil {
		t.Fatal(err)
	}

	_, mtime := lstatTimes(t, f)
	if !mtime.Equal(target) {
		t.Errorf("file mtime = %v, want %v", mtime, target)
	}
}

func TestIsUsableTmpfsAndRamTmpDir(t *testing.T) {
	// Requiring an impossibly large amount of free RAM must return "".
	if got := RamTmpDir(1 << 60); got != "" {
		t.Fatalf("expected empty string for impossible minBytes, got %q", got)
	}

	// Empty or missing paths are never usable tmpfs dirs.
	if isUsableTmpfs("", 1) {
		t.Fatal("empty dir should not be usable tmpfs")
	}
	if isUsableTmpfs("/nonexistent-matrixos-tmpfs-dir", 1) {
		t.Fatal("nonexistent dir should not be usable tmpfs")
	}

	// When a host tmpfs exists at os.TempDir() or /dev/shm with >=1 MiB free,
	// RamTmpDir(1<<20) must return a writable tmpfs directory.
	if dir := RamTmpDir(1 << 20); dir != "" {
		var sfs unix.Statfs_t
		if err := unix.Statfs(dir, &sfs); err != nil {
			t.Fatalf("statfs %s: %v", dir, err)
		}
		if uint64(sfs.Type) != uint64(unix.TMPFS_MAGIC) {
			t.Fatalf("RamTmpDir(%q) is not tmpfs (type=%#x)", dir, sfs.Type)
		}
	}
}

func TestQemuSnapshotTmpDir(t *testing.T) {
	// Impossible size returns "" and non-nil noop cleanup.
	dir, cleanup := QemuSnapshotTmpDir(1<<60, "")
	if dir != "" {
		cleanup()
		t.Fatalf("expected empty dir for impossible minBytes, got %q", dir)
	}
	cleanup()

	// Valid fallbackSubdir is accepted if RamTmpDir returns /tmp, never literal /tmp.
	dir, cleanup = QemuSnapshotTmpDir(1<<20, "/tmp/matrixos-test-snap")
	defer cleanup()
	if dir == "/tmp" {
		t.Fatalf("QemuSnapshotTmpDir returned literal /tmp (QEMU rewrites it to /var/tmp)")
	}

	// Non-/tmp fallbackSubdir (and traversal/prefix tricks) must never be returned.
	for _, bad := range []string{"/var/tmp/disk-sub", "/tmp/../etc", "/tmp", "/tmp/", "/tmp2/foo"} {
		dir2, cleanup2 := QemuSnapshotTmpDir(1<<20, bad)
		if dir2 == bad || dir2 == "/tmp" || dir2 == "/etc" {
			cleanup2()
			t.Fatalf("QemuSnapshotTmpDir accepted unsafe fallback %q -> %q", bad, dir2)
		}
		cleanup2()
	}

	// Empty fallbackSubdir returns either a non-/tmp tmpfs dir or a freshly created /tmp/matrixos-snap-* subdir.
	dir3, cleanup3 := QemuSnapshotTmpDir(1<<20, "")
	if dir3 == "/tmp" {
		cleanup3()
		t.Fatalf("QemuSnapshotTmpDir returned literal /tmp when fallbackSubdir is empty")
	}
	cleanup3()
}
