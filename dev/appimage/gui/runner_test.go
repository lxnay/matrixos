package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildQemuArgs(t *testing.T) {
	assets := AssetPaths{
		AssetsDir: "/a",
		Kernel:    "/a/vmlinuz",
		Initrd:    "/a/initrd.img",
		Rootfs:    "/a/rootfs.squashfs",
		QemuBin:   "/usr/bin/qemu-system-x86_64",
	}
	args, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		LocalRepoDir:  "/repo",
		PrivateDir:    "/priv",
		BinpkgsDir:    "/cache/binpkgs",
		DistfilesDir:  "/cache/distfiles",
		DownloadsDir:  "/cache/downloads",
		MemoryGiB:     8,
		CPUs:          4,
		UseKVM:        true,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-accel kvm -cpu host",
		"file=/a/rootfs.squashfs,if=virtio,format=raw,readonly=on",
		"file=/cache/workspace.img,if=virtio,format=raw,cache=writeback,discard=unmap",
		"mount_tag=hostcfg",
		"mount_tag=hostout",
		"mount_tag=hostrepo",
		"mount_tag=hostpriv",
		"mount_tag=hostbinpkgs",
		"mount_tag=hostdistfiles",
		"mount_tag=hostdownloads",
		"-serial stdio",
		"-display none",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("QEMU args missing %q:\n%s", want, joined)
		}
	}

	tcgArgs, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		MemoryGiB:     4,
		CPUs:          2,
		UseKVM:        false,
	})
	if err != nil {
		t.Fatalf("TCG BuildQemuArgs failed: %v", err)
	}
	tcgJoined := strings.Join(tcgArgs, " ")
	if !strings.Contains(tcgJoined, "-accel tcg -cpu max") {
		t.Errorf("expected TCG fallback args, got:\n%s", tcgJoined)
	}
	for _, unwanted := range []string{"hostrepo", "hostpriv", "hostbinpkgs", "hostdistfiles", "hostdownloads"} {
		if strings.Contains(tcgJoined, unwanted) {
			t.Errorf("unexpected optional share %q in minimal args:\n%s", unwanted, tcgJoined)
		}
	}
	if !strings.Contains(tcgJoined, "cache=writeback,discard=unmap") {
		t.Errorf("expected default cache=writeback, got:\n%s", tcgJoined)
	}

	unsafeArgs, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		MemoryGiB:     4,
		CPUs:          2,
		DiskCacheMode: "unsafe",
	})
	if err != nil {
		t.Fatalf("unsafe BuildQemuArgs failed: %v", err)
	}
	if !strings.Contains(strings.Join(unsafeArgs, " "), "cache=unsafe,discard=unmap") {
		t.Errorf("expected cache=unsafe, got:\n%s", strings.Join(unsafeArgs, " "))
	}

	if _, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		MemoryGiB:     4,
		CPUs:          2,
		DiskCacheMode: "unsafe,readonly=on",
	}); err == nil {
		t.Fatal("expected error for invalid DiskCacheMode")
	}
}

func TestParseStage0Exit(t *testing.T) {
	if code, ok := ParseStage0Exit("__MATRIXOS_STAGE0_EXIT=0__"); !ok || code != 0 {
		t.Fatalf("got (%d, %v), want (0, true)", code, ok)
	}
	if code, ok := ParseStage0Exit("  __MATRIXOS_STAGE0_EXIT=42__\r"); !ok || code != 42 {
		t.Fatalf("got (%d, %v), want (42, true)", code, ok)
	}
	if _, ok := ParseStage0Exit("__MATRIXOS_STAGE0_EXIT=nope__"); ok {
		t.Fatal("expected false for non-numeric code")
	}
	if _, ok := ParseStage0Exit("normal log line"); ok {
		t.Fatal("expected false for normal line")
	}
}

func TestEnsureWorkspaceDiskIdempotentAndGrowOnly(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspace.img")
	if err := EnsureWorkspaceDisk(ws, 1); err != nil {
		t.Fatalf("EnsureWorkspaceDisk failed: %v", err)
	}
	info, err := os.Stat(ws)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Size() != 1<<30 {
		t.Fatalf("expected 1 GiB sparse disk, got %d", info.Size())
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 mode on workspace.img, got %o", info.Mode().Perm())
	}
	// Overflowing sizeGiB must be rejected.
	if err := EnsureWorkspaceDisk(ws, 1<<35); err == nil {
		t.Fatal("expected EnsureWorkspaceDisk to reject overflowing sizeGiB")
	}
	// Write a marker and verify EnsureWorkspaceDisk grows (never shrinks) while preserving bytes.
	f, err := os.OpenFile(ws, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("keep"), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if err := EnsureWorkspaceDisk(ws, 2); err != nil {
		t.Fatalf("grow EnsureWorkspaceDisk failed: %v", err)
	}
	info, err = os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 2<<30 {
		t.Fatalf("expected grown 2 GiB sparse disk, got %d", info.Size())
	}
	// Requesting a smaller size must never shrink an existing disk.
	if err := EnsureWorkspaceDisk(ws, 1); err != nil {
		t.Fatalf("no-shrink EnsureWorkspaceDisk failed: %v", err)
	}
	info, err = os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != 2<<30 {
		t.Fatalf("disk unexpectedly shrank to %d", info.Size())
	}
	buf := make([]byte, 4)
	f, err = os.Open(ws)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.ReadAt(buf, 0)
	_ = f.Close()
	if err != nil || string(buf) != "keep" {
		t.Fatalf("expected marker preserved, got %q (err=%v)", string(buf), err)
	}
	// Symlinks must be rejected.
	link := filepath.Join(dir, "workspace-link.img")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureWorkspaceDisk(link, 3); err == nil {
		t.Fatal("expected EnsureWorkspaceDisk to reject symlink")
	}
}

func TestPreflightCheckMissingAssets(t *testing.T) {
	pf := PreflightCheck(AssetPaths{AssetsDir: t.TempDir()})
	if pf.AssetsReady {
		t.Fatal("expected AssetsReady=false for empty dir")
	}
	if len(pf.Warnings) == 0 {
		t.Fatal("expected warnings for missing assets/qemu")
	}
}

func TestBuildQemuArgsEscapesCommas(t *testing.T) {
	args, err := BuildQemuArgs(QemuOptions{
		Assets: AssetPaths{
			Kernel: "/a/vmlinuz",
			Initrd: "/a/initrd.img",
			Rootfs: "/a,b/rootfs.squashfs",
		},
		WorkspaceDisk: "/cache,1/workspace.img",
		ConfigShare:   "/tmp/cfg,x",
		OutputShare:   "/out,y",
		LocalRepoDir:  "/repo,z",
		PrivateDir:    "/priv,w",
		BinpkgsDir:    "/cache,b/binpkgs",
		DistfilesDir:  "/cache,d/distfiles",
		DownloadsDir:  "/cache,l/downloads",
		MemoryGiB:     4,
		CPUs:          2,
		UseKVM:        false,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"file=/a,,b/rootfs.squashfs",
		"file=/cache,,1/workspace.img",
		"path=/tmp/cfg,,x,",
		"path=/out,,y,",
		"path=/repo,,z,",
		"path=/priv,,w,",
		"path=/cache,,b/binpkgs,",
		"path=/cache,,d/distfiles,",
		"path=/cache,,l/downloads,",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected escaped comma %q in args:\n%s", want, joined)
		}
	}
}

func TestWipeWorkspaceCacheRejectsEmptyDir(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	if err := r.WipeWorkspaceCache("   "); err == nil {
		t.Fatal("expected error for empty cacheDir")
	}
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspace.img")
	if err := os.WriteFile(ws, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	spaceCache := filepath.Join(dir, workspaceSpaceCacheFile)
	if err := SaveWorkspaceSpaceCache(dir, WorkspaceSpace{TotalBytes: 100, FreeBytes: 50}); err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache("  " + dir + "  "); err != nil {
		t.Fatalf("expected trimmed WipeWorkspaceCache to succeed, got %v", err)
	}
	if _, err := os.Stat(ws); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected workspace.img removed, got err=%v", err)
	}
	if _, err := os.Stat(spaceCache); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s removed, got err=%v", workspaceSpaceCacheFile, err)
	}
	if err := EnsureWorkspaceDisk(dir, 1); err == nil {
		t.Fatal("expected EnsureWorkspaceDisk to reject directory path")
	}
}

func TestParseMeminfoGiB(t *testing.T) {
	total, avail, hasAvail := parseMeminfoGiB("MemTotal:       32852992 kB\nMemFree:         2000000 kB\nMemAvailable:   25165824 kB\n")
	if total != 31 || avail != 24 || !hasAvail {
		t.Fatalf("parseMeminfoGiB = (%d, %d, %t), want (31, 24, true)", total, avail, hasAvail)
	}
	// Sub-1-GiB MemAvailable must preserve hasAvail=true with avail=0.
	total, avail, hasAvail = parseMeminfoGiB("MemTotal:       32852992 kB\nMemAvailable:     900000 kB\n")
	if total != 31 || avail != 0 || !hasAvail {
		t.Fatalf("parseMeminfoGiB <1 GiB = (%d, %d, %t), want (31, 0, true)", total, avail, hasAvail)
	}
	// MemAvailable > MemTotal is clamped to MemTotal.
	total, avail, hasAvail = parseMeminfoGiB("MemTotal:       16777216 kB\nMemAvailable:   33554432 kB\n")
	if total != 16 || avail != 16 || !hasAvail {
		t.Fatalf("parseMeminfoGiB clamped = (%d, %d, %t), want (16, 16, true)", total, avail, hasAvail)
	}
	// Missing MemAvailable reports hasAvail=false.
	total, avail, hasAvail = parseMeminfoGiB("MemTotal:       16777216 kB\n")
	if total != 16 || avail != 0 || hasAvail {
		t.Fatalf("parseMeminfoGiB without MemAvailable = (%d, %d, %t), want (16, 0, false)", total, avail, hasAvail)
	}
	// Malformed lines, wrong unit, or negative values are ignored.
	total, avail, hasAvail = parseMeminfoGiB("MemTotal: bad\nMemAvailable: -5 kB\n")
	if total != 0 || avail != 0 || hasAvail {
		t.Fatalf("parseMeminfoGiB malformed = (%d, %d, %t), want (0, 0, false)", total, avail, hasAvail)
	}
	total, avail, hasAvail = parseMeminfoGiB("MemTotal: 16777216 MB\nMemAvailable: 8388608 MB\n")
	if total != 0 || avail != 0 || hasAvail {
		t.Fatalf("parseMeminfoGiB wrong unit = (%d, %d, %t), want (0, 0, false)", total, avail, hasAvail)
	}
	total, avail, hasAvail = parseMeminfoGiB("MemTotal: 16777216\nMemAvailable: 8388608 kB extra\n")
	if total != 0 || avail != 0 || hasAvail {
		t.Fatalf("parseMeminfoGiB non-3-field = (%d, %d, %t), want (0, 0, false)", total, avail, hasAvail)
	}

	// BuildQemuArgs enforces canonical VM bounds.
	if _, err := BuildQemuArgs(QemuOptions{MemoryGiB: maxVMMemoryGiB + 1, CPUs: 2}); err == nil {
		t.Fatal("expected BuildQemuArgs to reject oversized MemoryGiB")
	}
	if _, err := BuildQemuArgs(QemuOptions{MemoryGiB: 4, CPUs: maxVMCPUs + 1}); err == nil {
		t.Fatal("expected BuildQemuArgs to reject oversized CPUs")
	}
}

func TestGrowWorkspaceDiskHelpers(t *testing.T) {
	dir := t.TempDir()
	// Missing workspace.img fails without creating workspace.img or run/workspace.lock.
	if err := openAndGrowWorkspaceDisk(dir, 24, false); err == nil {
		t.Fatal("expected error for missing workspace.img")
	}
	if err := openAndGrowWorkspaceDisk(dir, 24, true); err == nil {
		t.Fatal("expected grow error for missing workspace.img")
	}
	if _, err := os.Stat(filepath.Join(dir, "workspace.img")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no workspace.img created, got err=%v", err)
	}
	// Symlink workspace.img fails.
	target := filepath.Join(dir, "real.img")
	if err := EnsureWorkspaceDisk(target, 20); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(dir, "workspace.img")
	if err := os.Symlink(target, ws); err != nil {
		t.Fatal(err)
	}
	if err := openAndGrowWorkspaceDisk(dir, 24, false); err == nil {
		t.Fatal("expected error for symlink workspace.img")
	}
	if err := openAndGrowWorkspaceDisk(dir, 24, true); err == nil {
		t.Fatal("expected grow error for symlink workspace.img")
	}
	if err := os.Remove(ws); err != nil {
		t.Fatal(err)
	}
	// Regular 24 GiB sparse image: shrink rejected, equal allowed, larger grows in place.
	if err := EnsureWorkspaceDisk(ws, 24); err != nil {
		t.Fatal(err)
	}
	if err := openAndGrowWorkspaceDisk(dir, 20, false); err == nil || !strings.Contains(err.Error(), "shrink") {
		t.Fatalf("expected shrink error, got %v", err)
	}
	if err := openAndGrowWorkspaceDisk(dir, 20, true); err == nil || !strings.Contains(err.Error(), "shrink") {
		t.Fatalf("expected grow shrink error, got %v", err)
	}
	if err := openAndGrowWorkspaceDisk(dir, 24, true); err != nil {
		t.Fatalf("expected equal size allowed for FS resize, got %v", err)
	}
	if err := openAndGrowWorkspaceDisk(dir, 30, true); err != nil {
		t.Fatalf("expected grow to 30 GiB allowed, got %v", err)
	}
	if st, err := os.Stat(ws); err != nil || st.Size() != 30*bytesPerGiB {
		t.Fatalf("expected workspace.img resized to 30 GiB, got st=%v err=%v", st, err)
	}
	if err := openAndGrowWorkspaceDisk(dir, minDiskSizeGiB-1, false); err == nil {
		t.Fatal("expected error for undersized target")
	}

	// prepareStage0Run must fail before creating OutputDir, run/workspace.lock, or workspace.img.
	missingCache := filepath.Join(t.TempDir(), "missing-cache")
	missingOut := filepath.Join(t.TempDir(), "missing-out")
	fakeBin := filepath.Join(t.TempDir(), "qemu")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	assetsDir := t.TempDir()
	for _, name := range []string{"vmlinuz", "initrd.img", "rootfs.squashfs"} {
		if err := os.WriteFile(filepath.Join(assetsDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := NewStage0Runner(AssetPaths{QemuBin: fakeBin, Kernel: filepath.Join(assetsDir, "vmlinuz"), Initrd: filepath.Join(assetsDir, "initrd.img"), Rootfs: filepath.Join(assetsDir, "rootfs.squashfs")})
	cfg := DefaultConfig()
	cfg.CacheDir = missingCache
	cfg.OutputDir = missingOut
	cfg.DiskSizeGiB = 24
	if _, err := r.prepareStage0Run("grow-workspace", cfg, time.Now()); err == nil {
		t.Fatal("expected prepareStage0Run(grow-workspace) to fail on missing workspace.img")
	}
	if _, err := os.Stat(missingOut); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no OutputDir created on failed grow-workspace, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(missingCache, "run", "workspace.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no workspace.lock created on failed grow-workspace, got err=%v", err)
	}
}

func TestResolveHostSeederCaches(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	confDir := filepath.Join(repo, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	confBody := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=seeder/binpkgs\nDistfilesDir=seeder/distfiles\nDownloadsDir=seeder/downloads\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(confBody), 0o644); err != nil {
		t.Fatal(err)
	}

	b, d, dl, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(local) failed: %v", err)
	}
	if b != filepath.Join(repo, "out", "seeder", "binpkgs") ||
		d != filepath.Join(repo, "out", "seeder", "distfiles") ||
		dl != filepath.Join(repo, "out", "seeder", "downloads") {
		t.Fatalf("unexpected local-repo cache paths: %q, %q, %q", b, d, dl)
	}

	// Unsigned local repo runs must not share host binpkgs (avoid mixing throwaway-key pkgs).
	for _, priv := range []string{"", "   "} {
		ub, ud, udl, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: priv, CacheDir: "/fallback"})
		if err != nil {
			t.Fatalf("resolveHostSeederCaches(unsigned local, priv=%q) failed: %v", priv, err)
		}
		if ub != "" ||
			ud != filepath.Join(repo, "out", "seeder", "distfiles") ||
			udl != filepath.Join(repo, "out", "seeder", "downloads") {
			t.Fatalf("unexpected unsigned local-repo cache paths (priv=%q): %q, %q, %q", priv, ub, ud, udl)
		}
	}

	b2, d2, dl2, err := resolveHostSeederCaches(BuilderConfig{CacheDir: "/standalone"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(standalone unsigned) failed: %v", err)
	}
	if b2 != "" ||
		d2 != "/standalone/seeder/distfiles" ||
		dl2 != "/standalone/seeder/downloads" {
		t.Fatalf("unexpected unsigned standalone cache paths: %q, %q, %q", b2, d2, dl2)
	}

	b2s, d2s, dl2s, err := resolveHostSeederCaches(BuilderConfig{CacheDir: "/standalone", PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(standalone signed) failed: %v", err)
	}
	if b2s != "/standalone/seeder/binpkgs" ||
		d2s != "/standalone/seeder/distfiles" ||
		dl2s != "/standalone/seeder/downloads" {
		t.Fatalf("unexpected signed standalone cache paths: %q, %q, %q", b2s, d2s, dl2s)
	}

	// Config pointing outside LocalRepoPath must be rejected.
	evilConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=/etc\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(evilConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for Seeder.BinpkgsDir escaping LocalRepoPath")
	}

	// Symlink inside repo escaping outside must be rejected.
	escapeLink := filepath.Join(repo, "escape")
	outside := t.TempDir()
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	symlinkConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + escapeLink + "\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(symlinkConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for Seeder.BinpkgsDir symlink escaping LocalRepoPath")
	}

	// Symlink inside repo resolving to repo root itself must be rejected.
	selfLink := filepath.Join(repo, "self")
	if err := os.Symlink(".", selfLink); err != nil {
		t.Fatal(err)
	}
	selfConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + selfLink + "\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(selfConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for Seeder.BinpkgsDir symlink resolving to repo root")
	}

	// Default fallback path symlink escaping outside must also be rejected.
	bareRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(bareRepo, "out", "seeder"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(bareRepo, "out", "seeder", "binpkgs")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: bareRepo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for symlinked default out/seeder/binpkgs escaping LocalRepoPath")
	}

	// Fresh repo with no out/ directory yet must succeed.
	freshRepo := t.TempDir()
	if fb, fd, fdl, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: freshRepo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err != nil {
		t.Fatalf("expected fresh repo fallback to succeed, got: %v", err)
	} else if fb != filepath.Join(freshRepo, "out", "seeder", "binpkgs") ||
		fd != filepath.Join(freshRepo, "out", "seeder", "distfiles") ||
		fdl != filepath.Join(freshRepo, "out", "seeder", "downloads") {
		t.Fatalf("unexpected fresh repo fallback paths: %q, %q, %q", fb, fd, fdl)
	}

	// Parent .matrixos checkout must not leak its conf into a child subdir without .matrixos.
	parentRepo := t.TempDir()
	if err := os.WriteFile(filepath.Join(parentRepo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	parentConfDir := filepath.Join(parentRepo, "conf")
	if err := os.MkdirAll(parentConfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parentConfDir, "matrixos.conf"), []byte(evilConf), 0o644); err != nil {
		t.Fatal(err)
	}
	childDir := filepath.Join(parentRepo, "child")
	if err := os.MkdirAll(childDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if cb, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: childDir, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err != nil {
		t.Fatalf("child without .matrixos should ignore parent conf, got error: %v", err)
	} else if cb != filepath.Join(childDir, "out", "seeder", "binpkgs") {
		t.Fatalf("unexpected child fallback binpkgs path: %q", cb)
	}

	// Non-existent child under a repo-root self symlink must be rejected.
	selfChildConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + filepath.Join(selfLink, "newdir") + "\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(selfChildConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for Seeder.BinpkgsDir under repo-root symlink")
	}

	// Dangling symlink pointing outside must be rejected.
	danglingLink := filepath.Join(repo, "dangling")
	if err := os.Symlink(filepath.Join(outside, "missing"), danglingLink); err != nil {
		t.Fatal(err)
	}
	danglingConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + danglingLink + "\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(danglingConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for dangling Seeder.BinpkgsDir symlink")
	}

	// Sensitive repo dirs (.git, private) and symlinks targeting them must be rejected.
	for _, target := range []string{".git", ".git/hooks", "private", "private/gpg"} {
		sensConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + filepath.Join(repo, target) + "\n"
		if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(sensConf), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
			t.Fatalf("expected error for sensitive Seeder.BinpkgsDir %q", target)
		}
	}
	if err := os.MkdirAll(filepath.Join(repo, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	privLink := filepath.Join(repo, "out", "seeder", "privlink")
	if err := os.MkdirAll(filepath.Dir(privLink), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(repo, "private"), privLink); err != nil {
		t.Fatal(err)
	}
	privLinkConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=" + privLink + "\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(privLinkConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: "/keys", CacheDir: "/fallback"}); err == nil {
		t.Fatal("expected error for Seeder.BinpkgsDir symlink targeting private/")
	}

	// Verify Stage 0 ephemeral drop-in pins cache paths.
	overridden := appendStage0CacheOverrides("# base\n", "/b", "", "/dl")
	for _, want := range []string{
		"BinpkgsDir=/workspace/matrixos/out/seeder/binpkgs",
		"DownloadsDir=/workspace/matrixos/out/seeder/downloads",
	} {
		if !strings.Contains(overridden, want) {
			t.Errorf("missing %q in:\n%s", want, overridden)
		}
	}
	if strings.Contains(overridden, "DistfilesDir=") {
		t.Errorf("unexpected DistfilesDir in:\n%s", overridden)
	}

	unsignedOverridden := appendStage0CacheOverrides("# base\n", "", "/d", "/dl")
	if strings.Contains(unsignedOverridden, "BinpkgsDir=") {
		t.Errorf("unexpected BinpkgsDir in unsigned drop-in:\n%s", unsignedOverridden)
	}
	for _, want := range []string{
		"DistfilesDir=/workspace/matrixos/out/seeder/distfiles",
		"DownloadsDir=/workspace/matrixos/out/seeder/downloads",
	} {
		if !strings.Contains(unsignedOverridden, want) {
			t.Errorf("missing %q in:\n%s", want, unsignedOverridden)
		}
	}
}

func TestResolveHostSeederCachesFromCacheDirRepo(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	confDir := filepath.Join(repo, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	conf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	// CacheDir does not exist yet on disk, nested under a real checkout.
	cacheDir := filepath.Join(repo, "out", "appimage", "cache")
	b, d, dl, err := resolveHostSeederCaches(BuilderConfig{
		CacheDir:       cacheDir,
		PrivateKeysDir: "/keys",
	})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(cacheDir inside repo) failed: %v", err)
	}
	wantBase := filepath.Join(repo, "out", "seeder")
	if b != filepath.Join(wantBase, "binpkgs") || d != filepath.Join(wantBase, "distfiles") || dl != filepath.Join(wantBase, "downloads") {
		t.Fatalf("got (%q, %q, %q), want checkout caches under %q", b, d, dl, wantBase)
	}
	// Without PrivateKeysDir, binpkgs stays empty while distfiles/downloads share checkout cache.
	ub, ud, udl, err := resolveHostSeederCaches(BuilderConfig{CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(unsigned cacheDir inside repo) failed: %v", err)
	}
	if ub != "" || ud != filepath.Join(wantBase, "distfiles") || udl != filepath.Join(wantBase, "downloads") {
		t.Fatalf("unsigned got (%q, %q, %q), want (\"\", distfiles, downloads) under %q", ub, ud, udl, wantBase)
	}
	// Custom conf/matrixos.conf Seeder.*Dir (expanded relative to ArtifactsRoot) is honored too.
	customConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n[Seeder]\nBinpkgsDir=custom-binpkgs\n"
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(customConf), 0o644); err != nil {
		t.Fatal(err)
	}
	cb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: cacheDir, PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(custom cacheDir inside repo) failed: %v", err)
	}
	if cb != filepath.Join(repo, "out", "custom-binpkgs") {
		t.Fatalf("custom binpkgs = %q, want %q", cb, filepath.Join(repo, "out", "custom-binpkgs"))
	}
	// CacheDir inside repo but outside ArtifactsRoot must NOT share checkout caches.
	outsideArt := filepath.Join(repo, "tmp", "cache")
	ob, od, odl, err := resolveHostSeederCaches(BuilderConfig{CacheDir: outsideArt, PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(outside ArtifactsRoot) failed: %v", err)
	}
	if ob != filepath.Join(outsideArt, "seeder", "binpkgs") || od != filepath.Join(outsideArt, "seeder", "distfiles") || odl != filepath.Join(outsideArt, "seeder", "downloads") {
		t.Fatalf("outside ArtifactsRoot got (%q, %q, %q), want fallback under %q", ob, od, odl, outsideArt)
	}
	// Symlink inside repo/out pointing outside must NOT share repo's caches.
	outsideDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	extLink := filepath.Join(repo, "out", "ext-link")
	if err := os.Symlink(outsideDir, extLink); err != nil {
		t.Fatal(err)
	}
	eb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: filepath.Join(extLink, "cache"), PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(ext-link) failed: %v", err)
	}
	if eb != filepath.Join(extLink, "cache", "seeder", "binpkgs") {
		t.Fatalf("ext-link binpkgs = %q, want standalone fallback", eb)
	}
	// Symlink outside pointing into repo/out/appimage/cache DOES share repo's caches.
	inLink := filepath.Join(outsideDir, "in-link")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cacheDir, inLink); err != nil {
		t.Fatal(err)
	}
	ib, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: inLink, PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(in-link) failed: %v", err)
	}
	if ib != filepath.Join(repo, "out", "custom-binpkgs") {
		t.Fatalf("in-link binpkgs = %q, want %q", ib, filepath.Join(repo, "out", "custom-binpkgs"))
	}
	// Dangling symlink inside repo/out must NOT share repo's caches.
	dangling := filepath.Join(repo, "out", "dangling-link")
	if err := os.Symlink(filepath.Join(outsideDir, "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	db, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: dangling, PrivateKeysDir: "/keys"})
	if err != nil {
		t.Fatalf("resolveHostSeederCaches(dangling) failed: %v", err)
	}
	if db != filepath.Join(dangling, "seeder", "binpkgs") {
		t.Fatalf("dangling binpkgs = %q, want standalone fallback", db)
	}
	// Dangling intermediate symlink inside repo/out must NOT share repo's caches.
	danglingSub := filepath.Join(dangling, "sub", "cache")
	if dsb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: danglingSub, PrivateKeysDir: "/keys"}); err != nil || dsb != filepath.Join(danglingSub, "seeder", "binpkgs") {
		t.Fatalf("dangling intermediate = (%q, %v), want standalone fallback", dsb, err)
	}
	// Symlink loop must NOT share repo's caches.
	loopA := filepath.Join(repo, "out", "loop-a")
	loopB := filepath.Join(repo, "out", "loop-b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if lb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: loopA, PrivateKeysDir: "/keys"}); err != nil || lb != filepath.Join(loopA, "seeder", "binpkgs") {
		t.Fatalf("loop = (%q, %v), want standalone fallback", lb, err)
	}
	// CacheDir == ArtifactsRoot itself DOES share repo's caches.
	if ab, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: filepath.Join(repo, "out"), PrivateKeysDir: "/keys"}); err != nil || ab != filepath.Join(repo, "out", "custom-binpkgs") {
		t.Fatalf("CacheDir==ArtifactsRoot = (%q, %v), want custom-binpkgs", ab, err)
	}
	// Explicit LocalRepoPath overrides CacheDir located inside a different checkout.
	otherRepo := t.TempDir()
	if ob, _, _, err := resolveHostSeederCaches(BuilderConfig{LocalRepoPath: otherRepo, CacheDir: cacheDir, PrivateKeysDir: "/keys"}); err != nil || ob != filepath.Join(otherRepo, "out", "seeder", "binpkgs") {
		t.Fatalf("LocalRepoPath override = (%q, %v), want otherRepo binpkgs", ob, err)
	}
	// Escaping ArtifactsRoot (../other, /outside) must NOT share repo's caches.
	for _, badArt := range []string{"../other", outsideDir} {
		escConf := "[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=" + badArt + "\n"
		if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(escConf), 0o644); err != nil {
			t.Fatal(err)
		}
		if eb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: cacheDir, PrivateKeysDir: "/keys"}); err != nil || eb != filepath.Join(cacheDir, "seeder", "binpkgs") {
			t.Fatalf("escaping ArtifactsRoot=%q = (%q, %v), want standalone fallback", badArt, eb, err)
		}
	}
	// Non-regular .matrixos (symlink) must NOT be trusted for auto-sharing.
	symRepo := t.TempDir()
	realMarker := filepath.Join(outsideDir, ".matrixos-real")
	if err := os.WriteFile(realMarker, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMarker, filepath.Join(symRepo, ".matrixos")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(symRepo, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symRepo, "conf", "matrixos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	symCache := filepath.Join(symRepo, "out", "appimage", "cache")
	if sb, _, _, err := resolveHostSeederCaches(BuilderConfig{CacheDir: symCache, PrivateKeysDir: "/keys"}); err != nil || sb != filepath.Join(symCache, "seeder", "binpkgs") {
		t.Fatalf("symlink .matrixos = (%q, %v), want standalone fallback", sb, err)
	}
}

func TestFormatHostSeederCachesLog(t *testing.T) {
	if got := formatHostSeederCachesLog("", "", ""); got != "[host] Host seeder caches: none" {
		t.Fatalf("empty log = %q", got)
	}
	got := formatHostSeederCachesLog("/b", "/d", "")
	want := "[host] Host seeder caches: binpkgs=/b, distfiles=/d"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBuildQemuArgsMappedXattrOnRealDir(t *testing.T) {
	dir := t.TempDir()
	wantXattr := supportsUserXattr(dir)
	args, err := BuildQemuArgs(QemuOptions{
		Assets: AssetPaths{
			Kernel: "/a/vmlinuz",
			Initrd: "/a/initrd.img",
			Rootfs: "/a/rootfs.squashfs",
		},
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		BinpkgsDir:    dir,
		MemoryGiB:     4,
		CPUs:          2,
		UseKVM:        false,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	wantModel := "security_model=none"
	if wantXattr {
		wantModel = "security_model=mapped-xattr,fmode=0644,dmode=0755"
	}
	wantOpt := "id=fs_binpkgs,path=" + dir + "," + wantModel
	if !strings.Contains(joined, wantOpt) {
		t.Fatalf("expected %q in QEMU args:\n%s", wantOpt, joined)
	}
}

func TestPrepareStage0RunCleanIsolatesHostShares(t *testing.T) {
	assetsDir := t.TempDir()
	for _, name := range []string{"vmlinuz", "initrd.img", "rootfs.squashfs"} {
		if err := os.WriteFile(filepath.Join(assetsDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := NewStage0Runner(AssetPaths{
		AssetsDir: assetsDir,
		Kernel:    filepath.Join(assetsDir, "vmlinuz"),
		Initrd:    filepath.Join(assetsDir, "initrd.img"),
		Rootfs:    filepath.Join(assetsDir, "rootfs.squashfs"),
		QemuBin:   "/usr/bin/qemu-system-x86_64",
	})
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()
	cfg.LocalRepoPath = t.TempDir()
	cfg.PrivateKeysDir = t.TempDir()
	cfg.CleanTargets = []string{"chroots"}

	prep, err := r.prepareStage0Run("clean", cfg, time.Now())
	if err != nil {
		t.Fatalf("prepareStage0Run(clean) failed: %v", err)
	}
	defer prep.close()

	for _, arg := range prep.qemuArgs {
		for _, unwanted := range []string{"hostrepo", "hostpriv", "hostbinpkgs", "hostdistfiles", "hostdownloads"} {
			if strings.Contains(arg, "mount_tag="+unwanted) {
				t.Fatalf("unexpected share %q in clean qemuArgs: %v", unwanted, prep.qemuArgs)
			}
		}
	}
}

func TestRunCleanSkipsVMWhenWorkspaceMissingAndWipeGuards(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()

	var lines []string
	res := r.RunClean(context.Background(), cfg, []string{"chroots"}, func(l string) {
		lines = append(lines, l)
	})
	if !res.Success {
		t.Fatalf("RunClean without workspace.img should succeed, got error: %s", res.Error)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "already clean") {
		t.Fatalf("expected skip message, got lines: %v", lines)
	}

	// WipeWorkspaceCache refuses root, symlink cacheDir, and symlink/dir workspace.img.
	if err := r.WipeWorkspaceCache("/"); err == nil {
		t.Fatal("expected WipeWorkspaceCache(/) to fail")
	}
	symCache := filepath.Join(t.TempDir(), "symcache")
	if err := os.Symlink(t.TempDir(), symCache); err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache(symCache); err == nil {
		t.Fatal("expected WipeWorkspaceCache(symlink) to fail")
	}
	badWS := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badWS, "workspace.img"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache(badWS); err == nil {
		t.Fatal("expected WipeWorkspaceCache(dir workspace.img) to fail")
	}
	missingCache := filepath.Join(t.TempDir(), "does-not-exist")
	if err := r.WipeWorkspaceCache(missingCache); err != nil {
		t.Fatalf("expected WipeWorkspaceCache(missing) to return nil, got: %v", err)
	}
	missingCfg := cfg
	missingCfg.CacheDir = missingCache
	if mres := r.RunClean(context.Background(), missingCfg, []string{"chroots"}, nil); !mres.Success {
		t.Fatalf("expected RunClean(missing cacheDir) to succeed, got: %s", mres.Error)
	}
}

func TestBuildQemuArgsInteractiveAndShellSocket(t *testing.T) {
	args, err := BuildQemuArgs(QemuOptions{
		Assets: AssetPaths{
			Kernel: "/a/vmlinuz",
			Initrd: "/a/initrd.img",
			Rootfs: "/a/rootfs.squashfs",
		},
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		MemoryGiB:     4,
		CPUs:          2,
		Interactive:   true,
		ShellSocket:   "/cache/run/stage0-shell.sock",
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-chardev stdio,id=char0,signal=off -serial chardev:char0",
		"socket,id=shell0,path=/cache/run/stage0-shell.sock,server=on,wait=off",
		"virtio-serial-pci",
		"virtconsole,chardev=shell0,name=shell0",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in args:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "-serial stdio") {
		t.Errorf("unexpected plain -serial stdio in interactive mode:\n%s", joined)
	}
}

func TestWipeWorkspaceCacheRespectsLock(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	cacheDir := t.TempDir()
	ws := filepath.Join(cacheDir, "workspace.img")
	if err := os.WriteFile(ws, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireWorkspaceLock(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache(cacheDir); err == nil {
		_ = lock.Close()
		t.Fatal("expected WipeWorkspaceCache to fail while workspace.lock is held")
	}
	_ = lock.Close()
	if err := r.WipeWorkspaceCache(cacheDir); err != nil {
		t.Fatalf("expected WipeWorkspaceCache to succeed after lock release: %v", err)
	}
}

func TestPrepareStage0RunShell(t *testing.T) {
	assetsDir := t.TempDir()
	for _, f := range []string{"vmlinuz", "initrd.img", "rootfs.squashfs"} {
		if err := os.WriteFile(filepath.Join(assetsDir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	assets := AssetPaths{
		AssetsDir: assetsDir,
		Kernel:    filepath.Join(assetsDir, "vmlinuz"),
		Initrd:    filepath.Join(assetsDir, "initrd.img"),
		Rootfs:    filepath.Join(assetsDir, "rootfs.squashfs"),
		QemuBin:   "/bin/true",
	}
	r := NewStage0Runner(assets)
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()
	cfg.DiskSizeGiB = 20
	cfg.VMMemoryGiB = 2
	cfg.VMCPUs = 2
	cfg.UseKVM = false

	// Existing host distfiles should be mounted; non-existent ones skipped.
	distDir := filepath.Join(cfg.CacheDir, "seeder", "distfiles")
	if err := os.MkdirAll(distDir, 0o755); err != nil {
		t.Fatal(err)
	}

	prep, err := r.prepareStage0Run("shell", cfg, time.Now())
	if err != nil {
		t.Fatalf("prepareStage0Run(shell) failed: %v", err)
	}
	defer prep.close()

	if prep.logF != nil || prep.logPath != "" {
		t.Fatalf("expected no log file for interactive shell, got %q", prep.logPath)
	}
	if _, err := os.Stat(filepath.Join(cfg.CacheDir, "workspace.img")); err != nil {
		t.Fatalf("expected workspace.img created for shell action: %v", err)
	}
	runEnv, err := os.ReadFile(filepath.Join(prep.cfgShare, "run.env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(runEnv), "ACTION=shell\n") || strings.Contains(string(runEnv), "ENTER_TARGET=") {
		t.Fatalf("unexpected run.env for shell:\n%s", string(runEnv))
	}
	joined := strings.Join(prep.qemuArgs, " ")
	if !strings.Contains(joined, "-chardev stdio,id=char0,signal=off -serial chardev:char0") {
		t.Fatalf("expected interactive chardev for shell, got:\n%s", joined)
	}
	if !strings.Contains(joined, "mount_tag=hostdistfiles") {
		t.Fatalf("expected existing hostdistfiles mounted for shell, got:\n%s", joined)
	}
}

func TestRunCleanRejectsCleanChrootsOnHostOnlyTarget(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()
	img := filepath.Join(cfg.OutputDir, "keep.img")
	if err := os.WriteFile(img, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.CleanChroots = []string{"bedrock-20261221"}
	res := r.RunClean(context.Background(), cfg, []string{"host-images"}, nil)
	if res.Success || !strings.Contains(res.Error, "chroots") {
		t.Fatalf("expected RunClean(host-images + CleanChroots) to fail, got: %+v", res)
	}
	cfg.CleanChroots = nil
	cfg.CleanImages = []string{"drop.img.xz"}
	res = r.RunClean(context.Background(), cfg, []string{"host-images"}, nil)
	if res.Success || !strings.Contains(res.Error, "images") {
		t.Fatalf("expected RunClean(host-images + CleanImages) to fail, got: %+v", res)
	}
	if _, err := os.Stat(img); err != nil {
		t.Fatalf("expected %s preserved when validation fails: %v", img, err)
	}

	ws := filepath.Join(cfg.CacheDir, "workspace.img")
	imgCache := filepath.Join(cfg.CacheDir, "stage0-images.json")
	if err := os.WriteFile(ws, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgCache, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache(cfg.CacheDir); err != nil {
		t.Fatalf("WipeWorkspaceCache failed: %v", err)
	}
	if _, err := os.Stat(imgCache); !os.IsNotExist(err) {
		t.Fatalf("expected stage0-images.json removed on WipeWorkspaceCache, got err=%v", err)
	}
}

func TestStageCustomProfileAndQemuShare(t *testing.T) {
	// Seeds-only disables custom profile staging and clears CustomDir in drop-in.
	cfgShare := t.TempDir()
	cfg := DefaultConfig()
	cfg.Subcommand = "seeds"
	cfg.CustomDir = "/tmp/unmounted"
	hostDir, guestDir, err := stageCustomProfile(cfgShare, cfg)
	if err != nil || hostDir != "" || guestDir != "" {
		t.Fatalf("seeds stageCustomProfile = (%q, %q, %v)", hostDir, guestDir, err)
	}
	if got := appendStage0ImagerOverrides("[Seeder]\n", guestDir, cfg.CustomDir); !strings.Contains(got, "\n[Imager]\nCustomDir=\n") {
		t.Fatalf("expected CustomDir cleared for seeds:\n%s", got)
	}

	// Dir-only returns /mnt/host-custom.
	profileDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(profileDir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "profile.conf"), []byte("[Profile]\nHostname=base-host\nKargs=quiet\nFlatpakRemoteName=custom\nFlatpakRemoteURL=https://example.com/custom.flatpakrepo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg.Subcommand = "images"
	cfg.CustomDir = profileDir
	hostDir, guestDir, err = stageCustomProfile(cfgShare, cfg)
	if err != nil || hostDir != profileDir || guestDir != "/mnt/host-custom" {
		t.Fatalf("dir-only stageCustomProfile = (%q, %q, %v)", hostDir, guestDir, err)
	}

	// Dir + inline overrides merges and returns /run/matrixos-custom-profile.
	cfg.CustomHostname = "override-host"
	cfg.CustomKargs = "amd_pstate=active"
	cfg.CustomFlatpakMode = "firstboot"
	cfg.CustomFlatpaks = "com.obsproject.Studio"
	hostDir, guestDir, err = stageCustomProfile(cfgShare, cfg)
	if err != nil || hostDir != profileDir || guestDir != "/run/matrixos-custom-profile" {
		t.Fatalf("merged stageCustomProfile = (%q, %q, %v)", hostDir, guestDir, err)
	}
	profBytes, err := os.ReadFile(filepath.Join(cfgShare, "custom-profile", "profile.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Hostname=override-host\n",
		"Kargs=quiet amd_pstate=active\n",
		"FlatpakMode=firstboot\n",
		"FlatpakRemoteName=custom\n",
		"FlatpakRemoteURL=https://example.com/custom.flatpakrepo\n",
	} {
		if !strings.Contains(string(profBytes), want) {
			t.Errorf("merged profile.conf missing %q:\n%s", want, profBytes)
		}
	}
	fpBytes, err := os.ReadFile(filepath.Join(cfgShare, "custom-profile", "flatpaks.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(fpBytes) != "org.mozilla.firefox\ncom.obsproject.Studio\n" {
		t.Errorf("merged flatpaks.txt = %q", string(fpBytes))
	}

	// Inline-only returns empty hostDir and /mnt/host-cfg/custom-profile.
	cfgShare2 := t.TempDir()
	cfgInline := DefaultConfig()
	cfgInline.Subcommand = "images"
	cfgInline.CustomHostname = "solo-host"
	hostDir, guestDir, err = stageCustomProfile(cfgShare2, cfgInline)
	if err != nil || hostDir != "" || guestDir != "/mnt/host-cfg/custom-profile" {
		t.Fatalf("inline-only stageCustomProfile = (%q, %q, %v)", hostDir, guestDir, err)
	}

	// BuildQemuArgs mounts hostcustom read-only when CustomDir is set.
	args, err := BuildQemuArgs(QemuOptions{
		Assets: AssetPaths{
			Kernel:  "/a/vmlinuz",
			Initrd:  "/a/initrd.img",
			Rootfs:  "/a/rootfs.squashfs",
			QemuBin: "/usr/bin/qemu-system-x86_64",
		},
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   cfgShare,
		OutputShare:   "/out",
		CustomDir:     profileDir,
		MemoryGiB:     4,
		CPUs:          2,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs: %v", err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "mount_tag=hostcustom") || !strings.Contains(joined, "readonly=on") {
		t.Errorf("expected readonly hostcustom 9p share in %s", joined)
	}
}

func TestStage0RunnerGracefulStopAndEscalation(t *testing.T) {
	// First Stop during build writes stop-requested without cancelling; second Stop cancels immediately.
	r := NewStage0Runner(AssetPaths{})
	r.graceTimeout = 5 * time.Second
	runCtx, cancel, ok := r.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("tryStart failed")
	}
	share := t.TempDir()
	var lines []string
	r.setActiveShare(share, func(s string) { lines = append(lines, s) })

	if graceful := r.Stop(); !graceful {
		t.Fatal("first Stop() should be graceful")
	}
	if runCtx.Err() != nil {
		t.Fatal("first Stop() must not immediately cancel runCtx")
	}
	if _, err := os.Stat(filepath.Join(share, "stop-requested")); err != nil {
		t.Fatalf("expected stop-requested marker: %v", err)
	}
	if graceful := r.Stop(); graceful {
		t.Fatal("second Stop() must escalate immediately (graceful=false)")
	}
	if runCtx.Err() == nil {
		t.Fatal("second Stop() must cancel runCtx")
	}
	r.finish(cancel)

	// Grace timeout escalates automatically if VM does not exit.
	r2 := NewStage0Runner(AssetPaths{})
	r2.graceTimeout = 30 * time.Millisecond
	ctx2, cancel2, ok := r2.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("tryStart(2) failed")
	}
	r2.setActiveShare(t.TempDir(), nil)
	if !r2.Stop() {
		t.Fatal("expected graceful stop on r2")
	}
	select {
	case <-ctx2.Done():
	case <-time.After(1 * time.Second):
		t.Fatal("grace timer did not cancel ctx2")
	}
	r2.finish(cancel2)

	// Clean exit with code 130 after stopRequested maps to cancelled.
	var res RunResult
	finalizeRunResult(&res, time.Now(), t.TempDir(), true, true, 130, nil)
	if res.Success || res.ExitCode != 130 || res.Error != "operation cancelled" {
		t.Fatalf("unexpected finalizeRunResult for graceful stop: %+v", res)
	}

	// Stale runID guard: starting run #2 must not be affected by run #1's timer firing late.
	r3 := NewStage0Runner(AssetPaths{})
	r3.graceTimeout = 40 * time.Millisecond
	_, cancel3a, ok := r3.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("tryStart(3a) failed")
	}
	r3.setActiveShare(t.TempDir(), nil)
	if !r3.Stop() {
		t.Fatal("expected graceful stop on run 3a")
	}
	r3.clearActiveShare()
	r3.finish(cancel3a)

	ctx3b, cancel3b, ok := r3.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("tryStart(3b) failed")
	}
	var run3bLines []string
	r3.setActiveShare(t.TempDir(), func(s string) { run3bLines = append(run3bLines, s) })
	time.Sleep(80 * time.Millisecond)
	if ctx3b.Err() != nil {
		t.Fatal("stale timer from run 3a cancelled run 3b")
	}
	if len(run3bLines) > 0 {
		t.Fatalf("stale timer from run 3a logged into run 3b: %v", run3bLines)
	}
	r3.clearActiveShare()
	r3.finish(cancel3b)
}
