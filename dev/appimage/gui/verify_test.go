package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"matrixos/vector/lib/filesystems"
)

func TestCheckBuildDiskSpace_WorkspaceWarning(t *testing.T) {
	cacheDir := t.TempDir()
	outDir := t.TempDir()
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{
		TotalBytes: 100 * bytesPerGiB,
		FreeBytes:  2 * bytesPerGiB,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := BuilderConfig{
		Subcommand: "all",
		CacheDir:   cacheDir,
		OutputDir:  outDir,
	}
	warnings := CheckBuildDiskSpace(cfg)
	foundWS := false
	for _, w := range warnings {
		if strings.Contains(w, "workspace.img") {
			foundWS = true
		}
	}
	if !foundWS {
		t.Errorf("expected low workspace.img warning, got %v", warnings)
	}

	// Images-only stage does not warn on workspace.img free space.
	cfg.Subcommand = "images"
	warnings = CheckBuildDiskSpace(cfg)
	for _, w := range warnings {
		if strings.Contains(w, "workspace.img") {
			t.Errorf("images stage should not warn on workspace.img, got %q", w)
		}
	}
}

func TestVerifyImage_Sha256(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "matrixos.img")
	if err := os.WriteFile(img, []byte("hello-matrixos"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing sidecar fails cleanly.
	res := VerifyImage(img, "")
	if res.OK || res.Sha256OK || !strings.Contains(res.Sha256Msg, "missing sidecar") {
		t.Fatalf("expected missing sidecar failure, got %+v", res)
	}

	// Valid sidecar passes.
	if err := filesystems.Sha256(img, img+".sha256"); err != nil {
		t.Fatal(err)
	}
	res = VerifyImage(img, "")
	if !res.OK || !res.Sha256OK || res.GpgChecked {
		t.Fatalf("expected SHA-256 pass without GPG, got %+v", res)
	}

	// Corrupted image fails.
	if err := os.WriteFile(img, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = VerifyImage(img, "")
	if res.OK || res.Sha256OK || !strings.Contains(res.Sha256Msg, "mismatch") {
		t.Fatalf("expected mismatch failure, got %+v", res)
	}
}

func TestVerifyImage_InvalidPathAndSigDetection(t *testing.T) {
	for _, bad := range []string{"bad\npath.img", "-rf.img", "  --flag.img"} {
		res := VerifyImage(bad, "")
		if res.OK || res.Sha256OK {
			t.Fatalf("expected invalid path failure for %q, got %+v", bad, res)
		}
	}

	dir := t.TempDir()
	img := filepath.Join(dir, "disk.img")
	if err := os.WriteFile(img, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := filesystems.Sha256(img, img+".sha256"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(img+".sig", []byte("not-a-valid-sig"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := VerifyImage(img, "")
	if !res.Sha256OK || !res.GpgChecked || res.GpgOK || res.OK {
		t.Fatalf("expected SHA-256 OK + GPG checked fail, got %+v", res)
	}
}
