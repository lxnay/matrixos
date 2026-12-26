package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitCleanTargets(t *testing.T) {
	s0, host, err := SplitCleanTargets([]string{" logs ", "host-logs", "chroots", "logs", "host-images", "releases", "ostree", "images"})
	if err != nil {
		t.Fatalf("SplitCleanTargets failed: %v", err)
	}
	wantS0 := []string{"chroots", "releases", "ostree", "images", "logs"}
	wantHost := []string{"host-images", "host-logs"}
	if !reflect.DeepEqual(s0, wantS0) {
		t.Fatalf("stage0 targets = %v, want %v", s0, wantS0)
	}
	if !reflect.DeepEqual(host, wantHost) {
		t.Fatalf("host targets = %v, want %v", host, wantHost)
	}

	for _, bad := range [][]string{
		nil,
		{},
		{"unknown"},
		{"chroots", ""},
		{"binpkgs"},
		{"distfiles"},
	} {
		if _, _, err := SplitCleanTargets(bad); err == nil {
			t.Fatalf("expected error for targets %v", bad)
		}
	}
}

func TestIsExportedImageArtifact(t *testing.T) {
	for _, yes := range []string{
		"matrixos_amd64_dev_bedrock-20261221.img",
		"matrixos_amd64_dev_bedrock-20261221.img.xz",
		"matrixos_amd64_dev_bedrock-20261221.img.gz",
		"matrixos_amd64_dev_bedrock-20261221.img.bz2",
		"matrixos_amd64_dev_bedrock-20261221.img.zstd",
		"matrixos_amd64_dev_bedrock-20261221.img.qcow2",
		"matrixos_amd64_dev_bedrock-20261221.img.xz.sha256",
		"matrixos_amd64_dev_bedrock-20261221.img.xz.asc",
		"matrixos_amd64_dev_bedrock-20261221.img.qcow2.sha256",
		"matrixos_amd64_dev_bedrock-20261221.img.qcow2.asc",
		"matrixos_amd64_dev_bedrock-20261221.img.packages.txt",
		"matrixos_amd64_dev_bedrock-20261221.img.pubkey.asc",
	} {
		if !isExportedImageArtifact(yes) {
			t.Errorf("expected %q to match exported image artifact", yes)
		}
	}
	for _, no := range []string{
		"",
		".img",
		".img.xz",
		".qcow2",
		".sha256",
		".asc",
		"keep.txt",
		"keep.asc",
		"keep.sha256",
		"notes.packages.txt",
		"matrixos.pubkey.asc",
		"sub/foo.img",
		"stage0-check-ok.txt",
	} {
		if isExportedImageArtifact(no) {
			t.Errorf("expected %q NOT to match exported image artifact", no)
		}
	}
}

func TestInspectAndCleanHostTargets(t *testing.T) {
	cacheDir := t.TempDir()
	outDir := t.TempDir()
	logsDir := filepath.Join(cacheDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	wsPath := filepath.Join(cacheDir, "workspace.img")
	wsFile, err := os.Create(wsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := wsFile.Truncate(4 * 1024 * 1024); err != nil {
		_ = wsFile.Close()
		t.Fatal(err)
	}
	_ = wsFile.Close()

	writeFile := func(dir, name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	imgFile := writeFile(outDir, "matrixos.img.xz", "image-bytes")
	sigFile := writeFile(outDir, "matrixos.img.xz.asc", "sig")
	pkgFile := writeFile(outDir, "matrixos.img.packages.txt", "pkgs")
	keepTxt := writeFile(outDir, "keep.txt", "keep")
	keepAsc := writeFile(outDir, "keep.asc", "keep")
	subDir := filepath.Join(outDir, "dir.img")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	extImg := writeFile(outside, "ext.img", "external")
	symImg := filepath.Join(outDir, "link.img")
	if err := os.Symlink(extImg, symImg); err != nil {
		t.Fatal(err)
	}

	oldLog := writeFile(logsDir, "build-old.log", "old-log")
	activeLog := writeFile(logsDir, "clean-active.log", "active")
	keepLogNote := writeFile(logsDir, "notes.txt", "keep")

	u := InspectCleanupUsage(cacheDir, outDir)
	if !u.WorkspaceExists || u.WorkspaceVirtual != 4*1024*1024 {
		t.Fatalf("unexpected workspace usage: %+v", u)
	}
	if u.WorkspaceFreeExact || u.WorkspaceTotal != u.WorkspaceVirtual || u.WorkspaceFree != u.WorkspaceVirtual-u.WorkspaceAllocated {
		t.Fatalf("expected fallback estimated free space, got %+v", u)
	}
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{TotalBytes: 3 * 1024 * 1024, FreeBytes: 2 * 1024 * 1024}); err != nil {
		t.Fatal(err)
	}
	uExact := InspectCleanupUsage(cacheDir, outDir)
	if !uExact.WorkspaceFreeExact || uExact.WorkspaceTotal != 3*1024*1024 || uExact.WorkspaceFree != 2*1024*1024 {
		t.Fatalf("expected exact cached workspace space, got %+v", uExact)
	}
	// Stale cache reporting total > virtual must fall back to estimate.
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{TotalBytes: 8 * 1024 * 1024, FreeBytes: 4 * 1024 * 1024}); err != nil {
		t.Fatal(err)
	}
	uStale := InspectCleanupUsage(cacheDir, outDir)
	if uStale.WorkspaceFreeExact || uStale.WorkspaceTotal != uStale.WorkspaceVirtual {
		t.Fatalf("expected fallback on stale workspace-space.json, got %+v", uStale)
	}
	if u.HostImagesCount != 3 {
		t.Fatalf("HostImagesCount = %d, want 3", u.HostImagesCount)
	}
	if u.HostLogsCount != 2 {
		t.Fatalf("HostLogsCount = %d, want 2", u.HostLogsCount)
	}

	removed, freed, err := CleanHostTargets(cacheDir, outDir, []string{"host-images", "host-logs"}, activeLog, nil)
	if err != nil {
		t.Fatalf("CleanHostTargets failed: %v", err)
	}
	if removed != 4 || freed <= 0 {
		t.Fatalf("removed=%d freed=%d, want removed=4 freed>0", removed, freed)
	}

	for _, gone := range []string{imgFile, sigFile, pkgFile, oldLog} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s to be deleted", gone)
		}
	}
	for _, kept := range []string{keepTxt, keepAsc, subDir, symImg, extImg, activeLog, keepLogNote} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("expected %s to remain: %v", kept, err)
		}
	}
}

func TestCleanHostTargetsRefusesSymlinkAndRoot(t *testing.T) {
	realDir := t.TempDir()
	realLogs := filepath.Join(realDir, "logs")
	if err := os.MkdirAll(realLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	targetLog := filepath.Join(realLogs, "keep.log")
	if err := os.WriteFile(targetLog, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(t.TempDir(), "dangling")
	if err := os.Symlink(filepath.Join(t.TempDir(), "nonexistent"), danglingLink); err != nil {
		t.Fatal(err)
	}

	if _, _, err := CleanHostTargets(t.TempDir(), linkDir, []string{"host-images"}, "", nil); err == nil {
		t.Fatal("expected error for symlink outputDir")
	}
	if _, _, err := CleanHostTargets(linkDir, t.TempDir(), []string{"host-logs"}, "", nil); err == nil {
		t.Fatal("expected error for symlink cacheDir with real logs/ subdir")
	}
	if _, err := os.Stat(targetLog); err != nil {
		t.Fatalf("symlink cacheDir cleanup deleted %s: %v", targetLog, err)
	}
	if _, _, err := CleanHostTargets(danglingLink, t.TempDir(), []string{"host-logs"}, "", nil); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error for dangling cacheDir, got %v", err)
	}
	if _, _, err := CleanHostTargets(t.TempDir(), "/", []string{"host-images"}, "", nil); err == nil {
		t.Fatal("expected error for root outputDir")
	}
	if _, _, err := CleanHostTargets("/", t.TempDir(), []string{"host-logs"}, "", nil); err == nil {
		t.Fatal("expected error for root cacheDir")
	}
	if _, _, err := CleanHostTargets(t.TempDir(), t.TempDir(), []string{"chroots"}, "", nil); err == nil {
		t.Fatal("expected error for Stage 0 target in CleanHostTargets")
	}

	// Non-existent directories return cleanly with zero removals.
	missingCache := filepath.Join(t.TempDir(), "no-cache")
	missingOut := filepath.Join(t.TempDir(), "no-out")
	if removed, freed, err := CleanHostTargets(missingCache, missingOut, []string{"host-images", "host-logs"}, "", nil); err != nil || removed != 0 || freed != 0 {
		t.Fatalf("expected clean no-op for missing dirs, got removed=%d freed=%d err=%v", removed, freed, err)
	}

	// workspace.img must be spared if OutputDir == CacheDir.
	sharedDir := t.TempDir()
	wsPath := filepath.Join(sharedDir, "workspace.img")
	if err := os.WriteFile(wsPath, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	if u := InspectCleanupUsage(sharedDir, sharedDir); u.HostImagesCount != 0 {
		t.Fatalf("expected workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(sharedDir, sharedDir, []string{"host-images"}, "", nil); err != nil || removed != 0 {
		t.Fatalf("expected workspace.img spared when OutputDir==CacheDir, got removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(wsPath); err != nil {
		t.Fatalf("workspace.img was unexpectedly deleted: %v", err)
	}

	// workspace.img must also be spared when cacheDir is a symlink alias to outputDir.
	aliasCache := filepath.Join(t.TempDir(), "cache-alias")
	if err := os.Symlink(sharedDir, aliasCache); err != nil {
		t.Fatal(err)
	}
	if u := InspectCleanupUsage(aliasCache, sharedDir); u.HostImagesCount != 0 {
		t.Fatalf("expected aliased workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(aliasCache, sharedDir, []string{"host-images"}, "", nil); err != nil || removed != 0 {
		t.Fatalf("expected aliased workspace.img spared, got removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(wsPath); err != nil {
		t.Fatalf("aliased workspace.img was unexpectedly deleted: %v", err)
	}

	// workspace.img must also be spared when cacheDir has surrounding whitespace.
	paddedCache := "  " + sharedDir + "  "
	if u := InspectCleanupUsage(paddedCache, sharedDir); u.HostImagesCount != 0 {
		t.Fatalf("expected whitespace-padded workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(paddedCache, sharedDir, []string{"host-images"}, "", nil); err != nil || removed != 0 {
		t.Fatalf("expected whitespace-padded workspace.img spared, got removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(wsPath); err != nil {
		t.Fatalf("whitespace-padded workspace.img was unexpectedly deleted: %v", err)
	}
}

func TestValidateCleanChroots(t *testing.T) {
	got, err := normalizeAndValidateCleanChroots([]string{"chroots"}, []string{" bedrock-20261221 ", "server-20261221", "bedrock-20261221"})
	if err != nil {
		t.Fatalf("normalizeAndValidateCleanChroots failed: %v", err)
	}
	want := []string{"bedrock-20261221", "server-20261221"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalizeAndValidateCleanChroots = %v, want %v", got, want)
	}
	for _, bad := range [][]string{
		{""},
		{"   "},
		{"../evil"},
		{"a/b"},
		{"bedrock..20261221"},
		{"-bad"},
		{"bedrock-20261221", "bad;id"},
		{"bedrock-20261221.ostree_rootfs"},
		{"bedrock-20261221\n"},
	} {
		if _, err := normalizeAndValidateCleanChroots([]string{"chroots"}, bad); err == nil {
			t.Fatalf("expected error for invalid cleanChroots %v", bad)
		}
	}
	if _, err := normalizeAndValidateCleanChroots([]string{"logs"}, []string{"bedrock-20261221"}); err == nil {
		t.Fatal("expected error for cleanChroots without chroots target")
	}
	if _, err := normalizeAndValidateCleanChroots(nil, []string{"bedrock-20261221"}); err == nil {
		t.Fatal("expected error for cleanChroots on host-only targets")
	}

	gotImgs, err := normalizeAndValidateCleanImages([]string{"images"}, []string{" a-20261221.img.xz ", "b.qcow2", "a-20261221.img.xz"})
	if err != nil {
		t.Fatalf("normalizeAndValidateCleanImages failed: %v", err)
	}
	wantImgs := []string{"a-20261221.img.xz", "b.qcow2"}
	if !reflect.DeepEqual(gotImgs, wantImgs) {
		t.Fatalf("normalizeAndValidateCleanImages = %v, want %v", gotImgs, wantImgs)
	}
	if _, err := normalizeAndValidateCleanImages([]string{"chroots"}, []string{"a.img.xz"}); err == nil {
		t.Fatal("expected error for cleanImages without images target")
	}
	if _, err := normalizeAndValidateCleanImages(nil, []string{"a.img.xz"}); err == nil {
		t.Fatal("expected error for cleanImages on host-only targets")
	}
	if _, err := normalizeAndValidateCleanImages([]string{"images"}, []string{"../evil.img"}); err == nil {
		t.Fatal("expected error for traversal in cleanImages")
	}
}

func TestInspectAndCleanBootCache(t *testing.T) {
	cacheDir := t.TempDir()
	outDir := t.TempDir()
	bcDir := filepath.Join(cacheDir, bootCacheDirName)
	if err := os.MkdirAll(bcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	img := filepath.Join(bcDir, "0123456789abcdef.img")
	meta := filepath.Join(bcDir, "0123456789abcdef.meta.json")
	keep := filepath.Join(bcDir, "keep.txt")
	ext := filepath.Join(t.TempDir(), "fedcba9876543210.img")
	sym := filepath.Join(bcDir, "fedcba9876543210.img")
	for p, body := range map[string]string{img: strings.Repeat("s", 8192), meta: strings.Repeat("m", 4096), keep: "keep", ext: "ext"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(ext, sym); err != nil {
		t.Fatal(err)
	}

	u := InspectCleanupUsage(cacheDir, outDir)
	if u.BootCacheCount != 1 || u.BootCacheBytes <= 0 {
		t.Fatalf("unexpected boot cache usage: count=%d bytes=%d", u.BootCacheCount, u.BootCacheBytes)
	}

	removed, freed, err := CleanHostTargets(cacheDir, outDir, []string{"boot-cache"}, "", nil)
	if err != nil {
		t.Fatalf("CleanHostTargets(boot-cache) failed: %v", err)
	}
	if removed != 2 || freed <= 0 {
		t.Fatalf("removed=%d freed=%d, want removed=2 freed>0", removed, freed)
	}
	for _, gone := range []string{img, meta} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s deleted", gone)
		}
	}
	for _, kept := range []string{keep, sym, ext} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("expected %s preserved: %v", kept, err)
		}
	}
}
