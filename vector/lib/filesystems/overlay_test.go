package filesystems

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureRealDirAndModes(t *testing.T) {
	tmp := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(tmp, "link")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRealDir(filepath.Join(tmp, "link"), 0o755); err == nil || !strings.Contains(err.Error(), "refusing symlink") {
		t.Fatalf("expected refusing symlink error, got %v", err)
	}
	filePath := filepath.Join(tmp, "file")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRealDir(filePath, 0o755); err == nil || !strings.Contains(err.Error(), "non-directory") {
		t.Fatalf("expected non-directory error, got %v", err)
	}
	if err := EnsureRealDirsWithMode(tmp, []string{"usr", "usr/lib"}, 0o755); err != nil {
		t.Fatalf("EnsureRealDirsWithMode failed: %v", err)
	}
	for _, rel := range []string{"usr", "usr/lib"} {
		fi, err := os.Stat(filepath.Join(tmp, rel))
		if err != nil || fi.Mode().Perm() != 0o755 {
			t.Fatalf("expected 0755 on %s, got %v (%v)", rel, fi, err)
		}
	}
}

func TestWriteConfinedFile(t *testing.T) {
	tmp := t.TempDir()
	outside := t.TempDir()

	// Reject escaping relative paths.
	for _, bad := range []string{"/abs", "../escape", ".", ".."} {
		if err := WriteConfinedFile(tmp, bad, []byte("x"), 0o644); err == nil {
			t.Errorf("expected error for invalid relPath %q", bad)
		}
	}

	// Atomic replace of read-only file and symlink without following target.
	outsideTarget := filepath.Join(outside, "target")
	if err := os.WriteFile(outsideTarget, []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideTarget, filepath.Join(tmp, "sym")); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfinedFile(tmp, "sym", []byte("replaced"), 0o644); err != nil {
		t.Fatalf("WriteConfinedFile(sym) failed: %v", err)
	}
	if got, _ := os.ReadFile(outsideTarget); string(got) != "untouched" {
		t.Fatalf("outside target modified: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(tmp, "sym")); string(got) != "replaced" {
		t.Fatalf("sym content mismatch: %q", got)
	}

	roPath := filepath.Join(tmp, "ro")
	if err := os.WriteFile(roPath, []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfinedFile(tmp, "ro", []byte("new"), 0o444); err != nil {
		t.Fatalf("WriteConfinedFile(ro) failed: %v", err)
	}
	if got, _ := os.ReadFile(roPath); string(got) != "new" {
		t.Fatalf("ro content mismatch: %q", got)
	}

	// Reject symlink parent and directory target.
	if err := os.Symlink(outside, filepath.Join(tmp, "etc")); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfinedFile(tmp, "etc/pwned", []byte("x"), 0o644); err == nil || !strings.Contains(err.Error(), "refusing symlink") {
		t.Fatalf("expected refusing symlink parent error, got %v", err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfinedFile(tmp, "adir", []byte("x"), 0o644); err == nil || !strings.Contains(err.Error(), "cannot overwrite directory") {
		t.Fatalf("expected directory error, got %v", err)
	}
}

func TestMergeDirIntoRoot(t *testing.T) {
	tmp := t.TempDir()
	rootfs := filepath.Join(tmp, "rootfs")
	dst := filepath.Join(rootfs, "etc")
	src := filepath.Join(tmp, "src")

	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "ro"), []byte("old"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "secret.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(src, "secret.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "secret.d", "key"), []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "ro"), []byte("new"), 0o444); err != nil {
		t.Fatal(err)
	}

	if err := MergeDirIntoRoot(src, dst, rootfs); err != nil {
		t.Fatalf("MergeDirIntoRoot failed: %v", err)
	}
	if fi, _ := os.Stat(dst); fi.Mode().Perm() != 0o755 {
		t.Fatalf("dst mode clobbered: %o", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Join(dst, "secret.d")); fi.Mode().Perm() != 0o700 {
		t.Fatalf("secret.d mode widened: %o", fi.Mode().Perm())
	}
	if got, _ := os.ReadFile(filepath.Join(dst, "ro")); string(got) != "new" {
		t.Fatalf("ro file not updated: %q", got)
	}

	// Reject escaping dstDir symlink.
	outside := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(outside, 0o755)
	esc := filepath.Join(rootfs, "escape")
	_ = os.Symlink(outside, esc)
	if err := MergeDirIntoRoot(src, esc, rootfs); err == nil || !strings.Contains(err.Error(), "escaping rootfs") {
		t.Fatalf("expected escaping rootfs error, got %v", err)
	}
}
