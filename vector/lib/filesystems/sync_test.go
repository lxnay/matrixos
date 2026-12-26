package filesystems

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncFSAndSyncDir(t *testing.T) {
	dir := t.TempDir()
	if err := SyncFS(dir); err != nil {
		t.Fatalf("SyncFS(%q) unexpected error: %v", dir, err)
	}
	if err := SyncDir(dir); err != nil {
		t.Fatalf("SyncDir(%q) unexpected error: %v", dir, err)
	}

	missing := filepath.Join(dir, "does-not-exist")
	if err := SyncFS(missing); err == nil {
		t.Errorf("SyncFS(%q) expected error, got nil", missing)
	}
	if err := SyncDir(missing); err == nil {
		t.Errorf("SyncDir(%q) expected error, got nil", missing)
	}

	regular := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(regular, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SyncFS(regular); err == nil {
		t.Errorf("SyncFS(%q) expected error for regular file, got nil", regular)
	}
	if err := SyncDir(regular); err == nil {
		t.Errorf("SyncDir(%q) expected error for regular file, got nil", regular)
	}
}
