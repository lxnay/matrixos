package main

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"matrixos/vector/lib/runner"
)

func TestSplitCleanTargets(t *testing.T) {
	s0, host, err := SplitCleanTargets([]string{
		" logs ", "host-downloads", "host-logs", "chroots", "logs",
		"host-binpkgs", "host-images", "releases", "host-distfiles", "ostree", "images",
	})
	if err != nil {
		t.Fatalf("SplitCleanTargets failed: %v", err)
	}
	wantS0 := []string{"chroots", "releases", "ostree", "images", "logs"}
	wantHost := []string{"host-images", "host-logs", "host-binpkgs", "host-distfiles", "host-downloads"}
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
		{"downloads"},
	} {
		if _, _, err := SplitCleanTargets(bad); err == nil {
			t.Fatalf("expected error for targets %v", bad)
		}
	}
}

func TestIsExportedImageArtifact(t *testing.T) {
	for _, yes := range []string{
		"matrixos_amd64_dev_bedrock-20261221.img",
		"matrixos_amd64_dev_bedrock-20261221.img.zst",
		"matrixos_amd64_dev_bedrock-20261221.img.zstd",
		"matrixos_amd64_dev_bedrock-20261221.img.xz",
		"matrixos_amd64_dev_bedrock-20261221.img.gz",
		"matrixos_amd64_dev_bedrock-20261221.img.bz2",
		"matrixos_amd64_dev_bedrock-20261221.img.qcow2",
		"matrixos_amd64_dev_bedrock-20261221.img.zst.sha256",
		"matrixos_amd64_dev_bedrock-20261221.img.zst.asc",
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
		".img.zst",
		".img.zstd",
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

	u := InspectCleanupUsage(cacheDir, outDir, "")
	if !u.WorkspaceExists || u.WorkspaceVirtual != 4*1024*1024 {
		t.Fatalf("unexpected workspace usage: %+v", u)
	}
	if u.WorkspaceFreeExact || u.WorkspaceTotal != u.WorkspaceVirtual || u.WorkspaceFree != u.WorkspaceVirtual-u.WorkspaceAllocated {
		t.Fatalf("expected fallback estimated free space, got %+v", u)
	}
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{TotalBytes: 3 * 1024 * 1024, FreeBytes: 2 * 1024 * 1024}); err != nil {
		t.Fatal(err)
	}
	uExact := InspectCleanupUsage(cacheDir, outDir, "")
	if !uExact.WorkspaceFreeExact || uExact.WorkspaceTotal != 3*1024*1024 || uExact.WorkspaceFree != 2*1024*1024 {
		t.Fatalf("expected exact cached workspace space, got %+v", uExact)
	}
	// Stale cache reporting total > virtual must fall back to estimate.
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{TotalBytes: 8 * 1024 * 1024, FreeBytes: 4 * 1024 * 1024}); err != nil {
		t.Fatal(err)
	}
	uStale := InspectCleanupUsage(cacheDir, outDir, "")
	if uStale.WorkspaceFreeExact || uStale.WorkspaceTotal != uStale.WorkspaceVirtual {
		t.Fatalf("expected fallback on stale workspace-space.json, got %+v", uStale)
	}

	// Snapshot with matching host allocation stays exact.
	if err := saveWorkspaceSpaceSnapshot(cacheDir, WorkspaceSpace{TotalBytes: 3 * 1024 * 1024, FreeBytes: 2 * 1024 * 1024}); err != nil {
		t.Fatal(err)
	}
	uMatch := InspectCleanupUsage(cacheDir, outDir, "")
	if !uMatch.WorkspaceFreeExact || uMatch.WorkspaceTotal != 3*1024*1024 || uMatch.WorkspaceFree != 2*1024*1024 {
		t.Fatalf("expected exact snapshot when host allocation unchanged, got %+v", uMatch)
	}

	// Growing host allocation decreases estimated free space (live build delta).
	fGrow, err := os.OpenFile(wsPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fGrow.WriteAt(make([]byte, 256*1024), 0); err != nil {
		_ = fGrow.Close()
		t.Fatal(err)
	}
	_ = fGrow.Close()
	uGrown := InspectCleanupUsage(cacheDir, outDir, "")
	if uGrown.WorkspaceFreeExact || uGrown.WorkspaceTotal != 3*1024*1024 || uGrown.WorkspaceAllocated <= 0 {
		t.Fatalf("expected live delta estimate after allocation growth, got %+v", uGrown)
	}
	wantGrownFree := int64(2*1024*1024) - uGrown.WorkspaceAllocated
	if uGrown.WorkspaceFree != wantGrownFree {
		t.Fatalf("WorkspaceFree after growth = %d, want %d", uGrown.WorkspaceFree, wantGrownFree)
	}

	// Growth exceeding cached free bytes clamps at 0.
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{
		TotalBytes:         3 * 1024 * 1024,
		FreeBytes:          1024,
		HostAllocatedBytes: 0,
		HasHostAllocated:   true,
	}); err != nil {
		t.Fatal(err)
	}
	uClampedZero := InspectCleanupUsage(cacheDir, outDir, "")
	if uClampedZero.WorkspaceFreeExact || uClampedZero.WorkspaceFree != 0 {
		t.Fatalf("expected free clamped to 0, got %+v", uClampedZero)
	}

	// Decreased host allocation (e.g. discard/fstrim) increases estimated free space, clamped at TotalBytes.
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{
		TotalBytes:         3 * 1024 * 1024,
		FreeBytes:          1 * 1024 * 1024,
		HostAllocatedBytes: uGrown.WorkspaceAllocated + 512*1024,
		HasHostAllocated:   true,
	}); err != nil {
		t.Fatal(err)
	}
	uFreed := InspectCleanupUsage(cacheDir, outDir, "")
	if uFreed.WorkspaceFreeExact || uFreed.WorkspaceFree != 1*1024*1024+512*1024 {
		t.Fatalf("expected increased estimated free space after discard, got %+v", uFreed)
	}

	// Large discard clamps estimated free space at TotalBytes via InspectCleanupUsage.
	if err := SaveWorkspaceSpaceCache(cacheDir, WorkspaceSpace{
		TotalBytes:         3 * 1024 * 1024,
		FreeBytes:          2 * 1024 * 1024,
		HostAllocatedBytes: uGrown.WorkspaceAllocated + 2*1024*1024,
		HasHostAllocated:   true,
	}); err != nil {
		t.Fatal(err)
	}
	uClampedMax := InspectCleanupUsage(cacheDir, outDir, "")
	if uClampedMax.WorkspaceFreeExact || uClampedMax.WorkspaceFree != 3*1024*1024 {
		t.Fatalf("expected free clamped to TotalBytes, got %+v", uClampedMax)
	}

	// Extreme HostAllocatedBytes clamps cleanly to [0, TotalBytes] without overflow.
	extreme := WorkspaceSpace{
		TotalBytes:         3 * 1024 * 1024,
		FreeBytes:          1 * 1024 * 1024,
		HostAllocatedBytes: math.MaxInt64,
		HasHostAllocated:   true,
	}
	if got := estimateWorkspaceFree(extreme, 0); got != extreme.TotalBytes {
		t.Fatalf("estimateWorkspaceFree(MaxInt64, 0) = %d, want %d", got, extreme.TotalBytes)
	}
	if got := estimateWorkspaceFree(WorkspaceSpace{
		TotalBytes:         3 * 1024 * 1024,
		FreeBytes:          1 * 1024 * 1024,
		HostAllocatedBytes: 0,
		HasHostAllocated:   true,
	}, math.MaxInt64); got != 0 {
		t.Fatalf("estimateWorkspaceFree(0, MaxInt64) = %d, want 0", got)
	}

	// Symlinked workspace.img is ignored by InspectCleanupUsage.
	symCache := t.TempDir()
	if err := os.Symlink(wsPath, filepath.Join(symCache, "workspace.img")); err != nil {
		t.Fatal(err)
	}
	if uSym := InspectCleanupUsage(symCache, outDir, ""); uSym.WorkspaceExists {
		t.Fatalf("expected symlinked workspace.img ignored, got %+v", uSym)
	}
	if u.HostImagesCount != 3 {
		t.Fatalf("HostImagesCount = %d, want 3", u.HostImagesCount)
	}
	if u.HostLogsCount != 2 {
		t.Fatalf("HostLogsCount = %d, want 2", u.HostLogsCount)
	}

	removed, freed, err := CleanHostTargets(cacheDir, outDir, "", []string{"host-images", "host-logs"}, activeLog, nil)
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

	if _, _, err := CleanHostTargets(t.TempDir(), linkDir, "", []string{"host-images"}, "", nil); err == nil {
		t.Fatal("expected error for symlink outputDir")
	}
	if _, _, err := CleanHostTargets(linkDir, t.TempDir(), "", []string{"host-logs"}, "", nil); err == nil {
		t.Fatal("expected error for symlink cacheDir with real logs/ subdir")
	}
	if _, err := os.Stat(targetLog); err != nil {
		t.Fatalf("symlink cacheDir cleanup deleted %s: %v", targetLog, err)
	}
	if _, _, err := CleanHostTargets(danglingLink, t.TempDir(), "", []string{"host-logs"}, "", nil); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected symlink error for dangling cacheDir, got %v", err)
	}
	if _, _, err := CleanHostTargets(t.TempDir(), "/", "", []string{"host-images"}, "", nil); err == nil {
		t.Fatal("expected error for root outputDir")
	}
	if _, _, err := CleanHostTargets("/", t.TempDir(), "", []string{"host-logs"}, "", nil); err == nil {
		t.Fatal("expected error for root cacheDir")
	}
	if _, _, err := CleanHostTargets(t.TempDir(), t.TempDir(), "", []string{"chroots"}, "", nil); err == nil {
		t.Fatal("expected error for Stage 0 target in CleanHostTargets")
	}

	// Non-existent directories return cleanly with zero removals.
	missingCache := filepath.Join(t.TempDir(), "no-cache")
	missingOut := filepath.Join(t.TempDir(), "no-out")
	if removed, freed, err := CleanHostTargets(missingCache, missingOut, "", []string{"host-images", "host-logs"}, "", nil); err != nil || removed != 0 || freed != 0 {
		t.Fatalf("expected clean no-op for missing dirs, got removed=%d freed=%d err=%v", removed, freed, err)
	}

	// workspace.img must be spared if OutputDir == CacheDir.
	sharedDir := t.TempDir()
	wsPath := filepath.Join(sharedDir, "workspace.img")
	if err := os.WriteFile(wsPath, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	if u := InspectCleanupUsage(sharedDir, sharedDir, ""); u.HostImagesCount != 0 {
		t.Fatalf("expected workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(sharedDir, sharedDir, "", []string{"host-images"}, "", nil); err != nil || removed != 0 {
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
	if u := InspectCleanupUsage(aliasCache, sharedDir, ""); u.HostImagesCount != 0 {
		t.Fatalf("expected aliased workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(aliasCache, sharedDir, "", []string{"host-images"}, "", nil); err != nil || removed != 0 {
		t.Fatalf("expected aliased workspace.img spared, got removed=%d err=%v", removed, err)
	}
	if _, err := os.Stat(wsPath); err != nil {
		t.Fatalf("aliased workspace.img was unexpectedly deleted: %v", err)
	}

	// workspace.img must also be spared when cacheDir has surrounding whitespace.
	paddedCache := "  " + sharedDir + "  "
	if u := InspectCleanupUsage(paddedCache, sharedDir, ""); u.HostImagesCount != 0 {
		t.Fatalf("expected whitespace-padded workspace.img excluded from HostImagesCount, got %d", u.HostImagesCount)
	}
	if removed, _, err := CleanHostTargets(paddedCache, sharedDir, "", []string{"host-images"}, "", nil); err != nil || removed != 0 {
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

	u := InspectCleanupUsage(cacheDir, outDir, "")
	if u.BootCacheCount != 1 || u.BootCacheBytes <= 0 {
		t.Fatalf("unexpected boot cache usage: count=%d bytes=%d", u.BootCacheCount, u.BootCacheBytes)
	}

	removed, freed, err := CleanHostTargets(cacheDir, outDir, "", []string{"boot-cache"}, "", nil)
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

func TestInspectAndCleanHostPortageCaches(t *testing.T) {
	// Standalone <cacheDir>/seeder/{binpkgs,distfiles,downloads}
	cacheDir := t.TempDir()
	outDir := t.TempDir()
	seederBase := filepath.Join(cacheDir, "seeder")
	binpkgsDir := filepath.Join(seederBase, "binpkgs")
	distDir := filepath.Join(seederBase, "distfiles")
	dlDir := filepath.Join(seederBase, "downloads")
	pkgDir := filepath.Join(binpkgsDir, "dev-perl", "Error")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gpkg := filepath.Join(pkgDir, "Error-0.17.gpkg.tar")
	distFile := filepath.Join(distDir, "foo.tar.xz")
	dlFile := filepath.Join(dlDir, "stage3.tar.xz")
	extDir := t.TempDir()
	extFile := filepath.Join(extDir, "keep-ext.tar")
	symFile := filepath.Join(distDir, "link.tar")
	symSub := filepath.Join(distDir, "link-dir")
	for p, body := range map[string]string{gpkg: "pkg-data", distFile: "dist-data-1234", dlFile: "stage3", extFile: "external"} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(extFile, symFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extDir, symSub); err != nil {
		t.Fatal(err)
	}

	u := InspectCleanupUsage(cacheDir, outDir, "")
	if u.BinpkgsPath != binpkgsDir || u.BinpkgsCount != 1 || u.BinpkgsBytes != int64(len("pkg-data")) {
		t.Fatalf("unexpected binpkgs usage: %+v", u)
	}
	if u.DistfilesPath != distDir || u.DistfilesCount != 1 || u.DistfilesBytes != int64(len("dist-data-1234")) {
		t.Fatalf("unexpected distfiles usage: %+v", u)
	}
	if u.DownloadsPath != dlDir || u.DownloadsCount != 1 || u.DownloadsBytes != int64(len("stage3")) {
		t.Fatalf("unexpected downloads usage: %+v", u)
	}

	var lines []string
	removed, freed, err := CleanHostTargets(cacheDir, outDir, "", []string{"host-binpkgs", "host-distfiles"}, "", func(l string) {
		lines = append(lines, l)
	})
	if err != nil {
		t.Fatalf("CleanHostTargets failed: %v", err)
	}
	if removed != 4 || freed != int64(len("pkg-data")+len("dist-data-1234")) {
		t.Fatalf("removed=%d freed=%d, want removed=4 freed=%d", removed, freed, len("pkg-data")+len("dist-data-1234"))
	}
	if len(lines) != 2 {
		t.Fatalf("expected 1 summary line per cache (2), got %v", lines)
	}
	// Top-level cache dirs, unselected downloads, and symlink targets must survive.
	for _, kept := range []string{binpkgsDir, distDir, dlDir, dlFile, extDir, extFile} {
		if _, err := os.Lstat(kept); err != nil {
			t.Errorf("expected %s preserved: %v", kept, err)
		}
	}
	// Symlinks and nested files/dirs inside cleaned caches must be gone.
	for _, gone := range []string{gpkg, pkgDir, distFile, symFile, symSub} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Errorf("expected %s deleted, err=%v", gone, err)
		}
	}

	// Custom paths via localRepoPath conf/matrixos.conf
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	customBin := filepath.Join(repo, "custom-binpkgs")
	if err := os.MkdirAll(customBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customBin, "a.gpkg.tar"), []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	conf := "[Seeder]\nBinpkgsDir=" + customBin + "\n"
	if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	uRepo := InspectCleanupUsage(cacheDir, outDir, repo)
	if uRepo.BinpkgsPath != customBin || uRepo.BinpkgsCount != 1 || uRepo.BinpkgsBytes != 5 {
		t.Fatalf("unexpected custom repo binpkgs usage: %+v", uRepo)
	}
	if _, _, err := CleanHostTargets(cacheDir, outDir, repo, []string{"host-binpkgs"}, "", nil); err != nil {
		t.Fatalf("CleanHostTargets(custom repo) failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(customBin, "a.gpkg.tar")); !os.IsNotExist(err) {
		t.Fatal("expected custom binpkgs file deleted")
	}

	// Symlinked top-level binpkgs dir is refused without touching target.
	symCache := t.TempDir()
	symBase := filepath.Join(symCache, "seeder")
	if err := os.MkdirAll(symBase, 0o755); err != nil {
		t.Fatal(err)
	}
	extBin := t.TempDir()
	extPkg := filepath.Join(extBin, "keep.gpkg.tar")
	if err := os.WriteFile(extPkg, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extBin, filepath.Join(symBase, "binpkgs")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(symCache, outDir, "", []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for symlinked top-level binpkgs dir")
	}
	if _, err := os.Stat(extPkg); err != nil {
		t.Fatalf("symlinked top-level binpkgs target was deleted: %v", err)
	}

	// Cancelled context stops cleanly before deleting entries.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := cleanHostTargetsWithCtx(ctx, cacheDir, outDir, "", []string{"host-downloads"}, "", nil); err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, err := os.Stat(dlFile); err != nil {
		t.Fatalf("expected %s kept after cancellation: %v", dlFile, err)
	}

	// Permission fallback hook test (without actually spawning unshare).
	origNeeds := cleanNeedsUserNS
	origRun := cleanUserNSRun
	defer func() {
		cleanNeedsUserNS = origNeeds
		cleanUserNSRun = origRun
	}()
	cleanNeedsUserNS = func() bool { return true }
	var called *runner.Cmd
	cleanUserNSRun = func(cmd *runner.Cmd) error {
		called = cmd
		return nil
	}
	if err := removeWithUserNS("/tmp/dummy-dir", "", nil); err != nil {
		t.Fatalf("removeWithUserNS failed: %v", err)
	}
	if called == nil || called.Name != "rm" || len(called.Args) != 4 || called.Args[0] != "-rf" || called.Args[1] != "--one-file-system" || called.Args[2] != "--" || called.Args[3] != "/tmp/dummy-dir" {
		t.Fatalf("unexpected cleanUserNSRun cmd: %+v", called)
	}

	// Same-device excludeInfo runs find -xdev -samefile inside userns before rm -rf --one-file-system.
	wsFile := filepath.Join(cacheDir, "workspace.img")
	if err := os.WriteFile(wsFile, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsInfo, err := os.Lstat(wsFile)
	if err != nil {
		t.Fatal(err)
	}
	called = nil
	if err := removeWithUserNS(cacheDir, wsFile, wsInfo); err != nil {
		t.Fatalf("removeWithUserNS(with exclude) failed: %v", err)
	}
	if called == nil || called.Name != "sh" || len(called.Args) != 5 || called.Args[3] != cacheDir || called.Args[4] != wsFile || !strings.Contains(called.Args[1], "-samefile") || !strings.Contains(called.Args[1], "--one-file-system") {
		t.Fatalf("unexpected safe userns exclude cmd: %+v", called)
	}
	// Missing path returns nil without invoking userns.
	called = nil
	if err := removeWithUserNS(filepath.Join(cacheDir, "does-not-exist"), wsFile, wsInfo); err != nil || called != nil {
		t.Fatalf("expected ENOENT no-op without userns call, got err=%v called=%+v", err, called)
	}
	// Non-ENOENT Lstat error fails closed without invoking userns.
	called = nil
	if err := removeWithUserNS(filepath.Join(cacheDir, "a\x00b"), wsFile, wsInfo); err == nil || called != nil {
		t.Fatalf("expected fail-closed Lstat error without userns call, got err=%v called=%+v", err, called)
	}
	// Empty excludePath with non-nil excludeInfo fails closed without invoking userns.
	called = nil
	if err := removeWithUserNS(cacheDir, "", wsInfo); err == nil || called != nil {
		t.Fatalf("expected fail-closed missing excludePath error, got err=%v called=%+v", err, called)
	}

	// Intermediate symlink <cacheDir>/seeder -> outside must be refused without touching target.
	interCache := t.TempDir()
	extSeeder := t.TempDir()
	extSeederBin := filepath.Join(extSeeder, "binpkgs")
	if err := os.MkdirAll(extSeederBin, 0o755); err != nil {
		t.Fatal(err)
	}
	extSeederPkg := filepath.Join(extSeederBin, "keep.gpkg.tar")
	if err := os.WriteFile(extSeederPkg, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extSeeder, filepath.Join(interCache, "seeder")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(interCache, outDir, "", []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for intermediate symlink seeder/")
	}
	if uInter := InspectCleanupUsage(interCache, outDir, ""); uInter.BinpkgsError == "" || uInter.BinpkgsPath != "" {
		t.Fatalf("expected BinpkgsError and empty BinpkgsPath for intermediate symlink, got %+v", uInter)
	}
	if _, err := os.Stat(extSeederPkg); err != nil {
		t.Fatalf("intermediate symlink target was deleted: %v", err)
	}

	// Symlinked cacheDir must be refused even when resolving inside a checkout.
	autoRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(autoRepo, ".matrixos"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(autoRepo, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(autoRepo, "conf", "matrixos.conf"), []byte("[matrixOS]\nOsName=matrixos\nArtifactsRoot="+filepath.Join(autoRepo, "out")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	autoBin := filepath.Join(autoRepo, "out", "seeder", "binpkgs")
	autoCache := filepath.Join(autoRepo, "out", "appimage", "cache")
	if err := os.MkdirAll(autoBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(autoCache, 0o755); err != nil {
		t.Fatal(err)
	}
	autoPkg := filepath.Join(autoBin, "auto.gpkg.tar")
	if err := os.WriteFile(autoPkg, []byte("auto"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkAutoCache := filepath.Join(t.TempDir(), "cache-link")
	if err := os.Symlink(autoCache, linkAutoCache); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(linkAutoCache, outDir, "", []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for symlinked cacheDir on checkout-resolved host-binpkgs")
	}
	if _, err := os.Stat(autoPkg); err != nil {
		t.Fatalf("symlinked checkout cacheDir deleted %s: %v", autoPkg, err)
	}

	// findCacheRepoRoot auto-discovery (localRepoPath == "") works on non-symlink cacheDir.
	if uAuto := InspectCleanupUsage(autoCache, outDir, ""); uAuto.BinpkgsPath != autoBin || uAuto.BinpkgsCount != 1 {
		t.Fatalf("expected auto-discovered binpkgs=%s count=1, got %+v", autoBin, uAuto)
	}
	if _, _, err := CleanHostTargets(autoCache, outDir, "", []string{"host-binpkgs"}, "", nil); err != nil {
		t.Fatalf("CleanHostTargets(autoCache) failed: %v", err)
	}
	if _, err := os.Stat(autoPkg); !os.IsNotExist(err) {
		t.Fatal("expected auto-discovered binpkgs file deleted")
	}

	// Symlinked cacheDir/outputDir with explicit localRepoPath must be refused.
	if _, _, err := CleanHostTargets(linkAutoCache, outDir, autoRepo, []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for symlinked cacheDir with explicit localRepoPath")
	}
	linkOutDir := filepath.Join(t.TempDir(), "out-link")
	if err := os.Symlink(outDir, linkOutDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(autoCache, linkOutDir, autoRepo, []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for symlinked outputDir with explicit localRepoPath")
	}

	// Seeder.BinpkgsDir overlapping ArtifactsRoot, seeder/, ostree/sub, releases/sub, seeder/{chroots,repos,gpg-keys}, outputDir/sub, cacheDir/logs, or repo conf/ must be refused.
	for _, badBin := range []string{
		filepath.Join(autoRepo, "out"),
		filepath.Join(autoRepo, "out", "seeder"),
		filepath.Join(autoRepo, "out", "seeder", "chroots"),
		filepath.Join(autoRepo, "out", "seeder", "repos"),
		filepath.Join(autoRepo, "out", "seeder", "gpg-keys"),
		filepath.Join(autoRepo, "out", "ostree"),
		filepath.Join(autoRepo, "out", "ostree", "repo"),
		filepath.Join(autoRepo, "out", "releases", "amd64"),
		filepath.Join(autoRepo, "out", "appimage", "cache", "logs"),
		filepath.Join(autoRepo, "out", "images", "sub"),
		filepath.Join(autoRepo, "conf"),
	} {
		if err := os.MkdirAll(badBin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(autoRepo, "conf", "matrixos.conf"), []byte("[matrixOS]\nArtifactsRoot="+filepath.Join(autoRepo, "out")+"\n[Seeder]\nBinpkgsDir="+badBin+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := CleanHostTargets(autoCache, filepath.Join(autoRepo, "out", "images"), autoRepo, []string{"host-binpkgs"}, "", nil); err == nil {
			t.Fatalf("expected error when Seeder.BinpkgsDir=%s", badBin)
		}
	}

	// Symlinked ancestor directory on cacheDir or outputDir must still trigger overlap rejection.
	repoAlias := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(autoRepo, repoAlias); err != nil {
		t.Fatal(err)
	}
	aliasCacheDir := filepath.Join(repoAlias, "out", "appimage", "cache")
	aliasOutDir := filepath.Join(repoAlias, "out", "images")
	if err := os.WriteFile(filepath.Join(autoRepo, "conf", "matrixos.conf"), []byte("[matrixOS]\nArtifactsRoot="+filepath.Join(autoRepo, "out")+"\n[Seeder]\nBinpkgsDir="+filepath.Join(autoRepo, "out", "appimage", "cache", "logs")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(aliasCacheDir, aliasOutDir, autoRepo, []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected overlap rejection through symlinked ancestor cacheDir")
	}
	if err := os.WriteFile(filepath.Join(autoRepo, "conf", "matrixos.conf"), []byte("[matrixOS]\nArtifactsRoot="+filepath.Join(autoRepo, "out")+"\n[Seeder]\nBinpkgsDir="+filepath.Join(autoRepo, "out", "images", "sub")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(autoCache, aliasOutDir, autoRepo, []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected overlap rejection through symlinked ancestor outputDir")
	}

	// Host-owned read-only 0555 dir is cleaned without falling back to userns.
	roCache := t.TempDir()
	roBin := filepath.Join(roCache, "seeder", "binpkgs")
	roSub := filepath.Join(roBin, "readonly-cat")
	if err := os.MkdirAll(roSub, 0o755); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(roSub, "pkg.gpkg.tar")
	if err := os.WriteFile(roFile, []byte("ro"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roSub, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(roSub, 0o700) }()
	cleanNeedsUserNS = func() bool { return false }
	if _, _, err := CleanHostTargets(roCache, outDir, "", []string{"host-binpkgs"}, "", nil); err != nil {
		t.Fatalf("expected 0555 host-owned dir cleaned cleanly, got: %v", err)
	}
	if _, err := os.Stat(roSub); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted", roSub)
	}

	// 0555 directory containing a skipped hardlinked workspace.img removes other files and restores 0555 mode.
	roKeepCache := t.TempDir()
	roKeepWs := filepath.Join(roKeepCache, "workspace.img")
	if err := os.WriteFile(roKeepWs, []byte("ws-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	roKeepSub := filepath.Join(roKeepCache, "seeder", "binpkgs", "ro-keep")
	if err := os.MkdirAll(roKeepSub, 0o755); err != nil {
		t.Fatal(err)
	}
	roKeepOther := filepath.Join(roKeepSub, "drop.gpkg.tar")
	if err := os.WriteFile(roKeepOther, []byte("drop"), 0o644); err != nil {
		t.Fatal(err)
	}
	roKeepLink := filepath.Join(roKeepSub, "ws-hardlink")
	if err := os.Link(roKeepWs, roKeepLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roKeepSub, 0o555); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(roKeepSub, 0o700) }()
	if _, _, err := CleanHostTargets(roKeepCache, outDir, "", []string{"host-binpkgs"}, "", nil); err != nil {
		t.Fatalf("CleanHostTargets(roKeepCache) failed: %v", err)
	}
	if _, err := os.Stat(roKeepOther); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted inside 0555 dir", roKeepOther)
	}
	if _, err := os.Stat(roKeepLink); err != nil {
		t.Fatalf("expected hardlinked workspace.img preserved: %v", err)
	}
	if st, err := os.Lstat(roKeepSub); err != nil || st.Mode().Perm() != 0o555 {
		t.Fatalf("expected original 0555 mode restored on %s, got %v (err=%v)", roKeepSub, st, err)
	}

	// workspace.img hardlinked inside binpkgs is spared by cleanDirContents.
	hlCache := t.TempDir()
	hlWs := filepath.Join(hlCache, "workspace.img")
	if err := os.WriteFile(hlWs, []byte("ws-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	hlBin := filepath.Join(hlCache, "seeder", "binpkgs", "sub")
	if err := os.MkdirAll(hlBin, 0o755); err != nil {
		t.Fatal(err)
	}
	hlLink := filepath.Join(hlBin, "ws-hardlink")
	if err := os.Link(hlWs, hlLink); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CleanHostTargets(hlCache, outDir, "", []string{"host-binpkgs"}, "", nil); err != nil {
		t.Fatalf("CleanHostTargets(hlCache) failed: %v", err)
	}
	if _, err := os.Stat(hlLink); err != nil {
		t.Fatalf("expected hardlinked workspace.img spared: %v", err)
	}

	// Control char rejected even in direct cleanHostTargetsWithCtx call (headless path).
	if _, _, err := CleanHostTargets(cacheDir+"\n", outDir, "", []string{"host-binpkgs"}, "", nil); err == nil {
		t.Fatal("expected error for control char in cacheDir")
	}
}
