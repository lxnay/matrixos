package filesystems

import (
	"bytes"
	"encoding/binary"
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

func makePycBytes(magic uint16, flags, mtime, size uint32, body []byte) []byte {
	buf := make([]byte, pycHeaderSize+len(body))
	binary.LittleEndian.PutUint16(buf[0:2], magic)
	buf[2] = '\r'
	buf[3] = '\n'
	binary.LittleEndian.PutUint32(buf[4:8], flags)
	binary.LittleEndian.PutUint32(buf[8:12], mtime)
	binary.LittleEndian.PutUint32(buf[12:16], size)
	copy(buf[pycHeaderSize:], body)
	return buf
}

func TestNormalizePycTimestamps_PatchesPEP552AndPreservesOthers(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	body := []byte("bytecode-payload")

	tsPath := filepath.Join(dir, "usr", "lib", "python3.14", "__pycache__", "mod.cpython-314.pyc")
	if err := os.MkdirAll(filepath.Dir(tsPath), 0755); err != nil {
		t.Fatal(err)
	}
	origTS := makePycBytes(3627, 0, 0x6af1026f, 87190, body)
	if err := os.WriteFile(tsPath, origTS, 0644); err != nil {
		t.Fatal(err)
	}

	uncheckedHash := makePycBytes(3627, 1, 0x11223344, 0x55667788, body)
	uncheckedPath := filepath.Join(dir, "unchecked.pyc")
	if err := os.WriteFile(uncheckedPath, uncheckedHash, 0644); err != nil {
		t.Fatal(err)
	}

	checkedHash := makePycBytes(3627, 3, 0x11223344, 0x55667788, body)
	checkedPath := filepath.Join(dir, "checked.pyc")
	if err := os.WriteFile(checkedPath, checkedHash, 0644); err != nil {
		t.Fatal(err)
	}

	legacy := makePycBytes(3391, 0, 0x11223344, 87190, body)
	legacyPath := filepath.Join(dir, "legacy-3391.pyc")
	if err := os.WriteFile(legacyPath, legacy, 0644); err != nil {
		t.Fatal(err)
	}

	minPEP552 := makePycBytes(3392, 0, 0x11223344, 87190, body)
	minPEP552Path := filepath.Join(dir, "pep552-3392.pyc")
	if err := os.WriteFile(minPEP552Path, minPEP552, 0644); err != nil {
		t.Fatal(err)
	}

	shortPath := filepath.Join(dir, "short-15.pyc")
	shortData := makePycBytes(3627, 0, 0x11223344, 87190, nil)[:15]
	if err := os.WriteFile(shortPath, shortData, 0644); err != nil {
		t.Fatal(err)
	}

	exact16Path := filepath.Join(dir, "exact-16.pyc")
	exact16Data := makePycBytes(3627, 0, 0x11223344, 87190, nil)
	if err := os.WriteFile(exact16Path, exact16Data, 0644); err != nil {
		t.Fatal(err)
	}

	if err := unix.Mkfifo(filepath.Join(dir, "pipe.pyc"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dir.pyc"), 0755); err != nil {
		t.Fatal(err)
	}

	badMagicPath := filepath.Join(dir, "badmagic.pyc")
	badMagic := []byte("0123456789abcdefXYZ")
	if err := os.WriteFile(badMagicPath, badMagic, 0644); err != nil {
		t.Fatal(err)
	}

	nonPycPath := filepath.Join(dir, "notapyc.bin")
	if err := os.WriteFile(nonPycPath, origTS, 0644); err != nil {
		t.Fatal(err)
	}

	outsidePath := filepath.Join(outside, "ext.pyc")
	if err := os.WriteFile(outsidePath, origTS, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsidePath, filepath.Join(dir, "link.pyc")); err != nil {
		t.Fatal(err)
	}

	if err := NormalizePycTimestamps(dir, 0); err != nil {
		t.Fatalf("NormalizePycTimestamps: %v", err)
	}

	wantTS := makePycBytes(3627, 0, 0, 87190, body)
	if got, err := os.ReadFile(tsPath); err != nil || !bytes.Equal(got, wantTS) {
		t.Fatalf("timestamp pyc = %x (err=%v), want %x", got, err, wantTS)
	}
	wantMinPEP552 := makePycBytes(3392, 0, 0, 87190, body)
	if got, err := os.ReadFile(minPEP552Path); err != nil || !bytes.Equal(got, wantMinPEP552) {
		t.Fatalf("pep552-3392 pyc = %x (err=%v), want %x", got, err, wantMinPEP552)
	}
	wantExact16 := makePycBytes(3627, 0, 0, 87190, nil)
	if got, err := os.ReadFile(exact16Path); err != nil || !bytes.Equal(got, wantExact16) {
		t.Fatalf("exact-16 pyc = %x (err=%v), want %x", got, err, wantExact16)
	}
	for name, want := range map[string][]byte{
		uncheckedPath: uncheckedHash,
		checkedPath:   checkedHash,
		legacyPath:    legacy,
		shortPath:     shortData,
		badMagicPath:  badMagic,
		nonPycPath:    origTS,
		outsidePath:   origTS,
	} {
		if got, err := os.ReadFile(name); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s modified unexpectedly: got=%x want=%x err=%v", name, got, want, err)
		}
	}

	// Non-zero target verifies little-endian encoding.
	if err := NormalizePycTimestamps(dir, 0x01020304); err != nil {
		t.Fatalf("NormalizePycTimestamps(non-zero): %v", err)
	}
	wantNonZero := makePycBytes(3627, 0, 0x01020304, 87190, body)
	if got, err := os.ReadFile(tsPath); err != nil || !bytes.Equal(got, wantNonZero) {
		t.Fatalf("non-zero pyc = %x (err=%v), want %x", got, err, wantNonZero)
	}
}

func TestNormalizePycTimestamps_HardlinkAndReadOnly(t *testing.T) {
	dir := t.TempDir()
	body := []byte("opt-body")
	orig := makePycBytes(3627, 0, 0x6af1026f, 1234, body)
	want := makePycBytes(3627, 0, 0, 1234, body)

	a := filepath.Join(dir, "a.cpython-314.pyc")
	b := filepath.Join(dir, "a.cpython-314.opt-1.pyc")
	if err := os.WriteFile(a, orig, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, b); err != nil {
		t.Fatal(err)
	}

	ro := filepath.Join(dir, "readonly.pyc")
	if err := os.WriteFile(ro, orig, 0444); err != nil {
		t.Fatal(err)
	}

	// Run twice to verify idempotency.
	for range 2 {
		if err := NormalizePycTimestamps(dir, 0); err != nil {
			t.Fatalf("NormalizePycTimestamps: %v", err)
		}
	}

	var stA, stB unix.Stat_t
	if err := unix.Lstat(a, &stA); err != nil {
		t.Fatal(err)
	}
	if err := unix.Lstat(b, &stB); err != nil {
		t.Fatal(err)
	}
	if stA.Ino != stB.Ino || stA.Nlink != 2 {
		t.Errorf("hardlink broken: inoA=%d inoB=%d nlink=%d", stA.Ino, stB.Ino, stA.Nlink)
	}
	for _, p := range []string{a, b, ro} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s = %x (err=%v), want %x", p, got, err, want)
		}
	}
	fi, err := os.Lstat(ro)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0444 {
		t.Errorf("readonly.pyc mode = %#o, want 0444", fi.Mode().Perm())
	}
}

func TestNormalizePycTimestamps_NonexistentRoot(t *testing.T) {
	if err := NormalizePycTimestamps("/tmp/does-not-exist-pyc-normalize-test", 0); err == nil {
		t.Fatal("expected error for nonexistent root")
	}
}

func TestAvailableBytes(t *testing.T) {
	avail, err := AvailableBytes(t.TempDir())
	if err != nil {
		t.Fatalf("AvailableBytes(TempDir): %v", err)
	}
	if avail == 0 {
		t.Error("expected positive available bytes on TempDir")
	}
	if _, err := AvailableBytes("/nonexistent-matrixos-statfs-dir"); err == nil {
		t.Error("expected error for nonexistent path")
	}
}
